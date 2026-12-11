//go:build linux

package probe

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// AF_PACKET backend. It is a fallback for NICs or environments without
// AF_XDP (e.g. quick functional checks); it does not reach the design rate.

const (
	ethPAll              = 0x0003
	packetStatistics     = 6
	packetIgnoreOutgoing = 23
	msgWaitForOne        = 0x10000
	frameBuf             = 2048
)

type mmsghdr struct {
	hdr syscall.Msghdr
	n   uint32
	_   [4]byte
}

type pktBatch struct {
	hdrs []mmsghdr
	iovs []syscall.Iovec
	bufs [][]byte
}

func newBatch(n int) *pktBatch {
	b := &pktBatch{hdrs: make([]mmsghdr, n), iovs: make([]syscall.Iovec, n), bufs: make([][]byte, n)}
	mem := make([]byte, n*frameBuf)
	for i := range b.hdrs {
		b.bufs[i] = mem[i*frameBuf : (i+1)*frameBuf]
		b.iovs[i].Base = &b.bufs[i][0]
		b.iovs[i].SetLen(frameBuf)
		b.hdrs[i].hdr.Iov = &b.iovs[i]
		b.hdrs[i].hdr.Iovlen = 1
	}
	return b
}

func packetSocket(ifindex int, proto uint16) (int, error) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(proto)))
	if err != nil {
		return -1, i18n.New("err.probe.afpacket_socket", "err", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(proto), Ifindex: ifindex}); err != nil {
		syscall.Close(fd)
		return -1, i18n.New("err.probe.afpacket_bind", "err", err)
	}
	return fd, nil
}

// ---- TX ----

type packetTxQueue struct {
	fd    int
	batch *pktBatch
}

type packetTxPort struct {
	info PortInfo
	qs   []TxQueue
}

func openPacketTx(ifname string, o Options) (TxPort, error) {
	ifi, err := iface(ifname)
	if err != nil {
		return nil, err
	}
	_, nq := NICQueues(ifname)
	n := o.Queues
	if n <= 0 {
		n = 1
	}
	p := &packetTxPort{info: PortInfo{Ifname: ifname, MAC: ifi.HardwareAddr.String(), Driver: "afpacket", Mode: "copy", Queues: n, NICQ: nq}}
	for i := 0; i < n; i++ {
		fd, err := packetSocket(ifi.Index, 0)
		if err != nil {
			p.Close()
			return nil, err
		}
		_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUFFORCE, 16<<20)
		p.qs = append(p.qs, &packetTxQueue{fd: fd, batch: newBatch(batchSize)})
	}
	return p, nil
}

func (p *packetTxPort) Queues() []TxQueue { return p.qs }
func (p *packetTxPort) Info() PortInfo    { return p.info }
func (p *packetTxPort) Close() error {
	for _, q := range p.qs {
		q.Close()
	}
	return nil
}

func (q *packetTxQueue) Send(n int, fill func([]byte, int) int) (int, error) {
	n = min(n, batchSize)
	for i := 0; i < n; i++ {
		l := fill(q.batch.bufs[i], i)
		q.batch.iovs[i].SetLen(l)
	}
	sent := 0
	for sent < n {
		r, _, e := syscall.Syscall6(sysSendmmsg, uintptr(q.fd), uintptr(unsafe.Pointer(&q.batch.hdrs[sent])), uintptr(n-sent), 0, 0, 0)
		if e != 0 {
			if e == syscall.EAGAIN || e == syscall.ENOBUFS || e == syscall.EINTR {
				time.Sleep(10 * time.Microsecond)
				continue
			}
			return sent, fmt.Errorf("sendmmsg: %v", e)
		}
		sent += int(r)
	}
	return sent, nil
}

func (q *packetTxQueue) Flush() error { return nil }
func (q *packetTxQueue) Close() error { return syscall.Close(q.fd) }

// ---- RX ----

type packetRxQueue struct {
	fd    int
	batch *pktBatch
}

type packetRxPort struct {
	info  PortInfo
	qs    []RxQueue
	fds   []int
	drops uint64
}

// probeFilter is a classic BPF socket filter accepting only UDP frames to
// dport (IPv4 without options, IPv6 without extension headers).
func probeFilter(dport uint16) []syscall.SockFilter {
	return []syscall.SockFilter{
		{Code: 0x28, K: 12},                          // 0 ldh [12]
		{Code: 0x15, Jt: 0, Jf: 4, K: 0x0800},        // 1 jeq ipv4
		{Code: 0x30, K: 23},                          // 2 ldb [23]
		{Code: 0x15, Jt: 0, Jf: 8, K: 17},            // 3 jeq udp
		{Code: 0x28, K: 36},                          // 4 ldh [36]
		{Code: 0x15, Jt: 5, Jf: 6, K: uint32(dport)}, // 5 jeq dport
		{Code: 0x15, Jt: 0, Jf: 5, K: 0x86dd},        // 6 jeq ipv6
		{Code: 0x30, K: 20},                          // 7 ldb [20]
		{Code: 0x15, Jt: 0, Jf: 3, K: 17},            // 8 jeq udp
		{Code: 0x28, K: 56},                          // 9 ldh [56]
		{Code: 0x15, Jt: 0, Jf: 1, K: uint32(dport)}, // 10 jeq dport
		{Code: 0x06, K: 0x40000},                     // 11 accept
		{Code: 0x06, K: 0},                           // 12 drop
	}
}

func openPacketRx(ifname string, o Options) (RxPort, error) {
	ifi, err := iface(ifname)
	if err != nil {
		return nil, err
	}
	nq, _ := NICQueues(ifname)
	n := o.Queues
	if n <= 0 {
		n = 1
	}
	p := &packetRxPort{info: PortInfo{Ifname: ifname, MAC: ifi.HardwareAddr.String(), Driver: "afpacket", Mode: "copy", Queues: n, NICQ: nq}}
	for i := 0; i < n; i++ {
		fd, err := packetSocket(ifi.Index, ethPAll)
		if err != nil {
			p.Close()
			return nil, err
		}
		f := probeFilter(o.UDPPort)
		if err := syscall.AttachLsf(fd, f); err != nil {
			syscall.Close(fd)
			p.Close()
			return nil, i18n.New("err.probe.socket_filter", "err", err)
		}
		_ = syscall.SetsockoptInt(fd, syscall.SOL_PACKET, packetIgnoreOutgoing, 1)
		_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUFFORCE, 64<<20)
		tv := syscall.Timeval{Usec: 100_000}
		_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
		if n > 1 {
			// spread over sockets by CPU (PACKET_FANOUT_CPU), group = ifindex
			_ = syscall.SetsockoptInt(fd, syscall.SOL_PACKET, 18 /* PACKET_FANOUT */, (ifi.Index&0xffff)|2<<16)
		}
		p.fds = append(p.fds, fd)
		p.qs = append(p.qs, &packetRxQueue{fd: fd, batch: newBatch(batchSize)})
	}
	return p, nil
}

func (p *packetRxPort) Queues() []RxQueue { return p.qs }
func (p *packetRxPort) Info() PortInfo    { return p.info }
func (p *packetRxPort) Drops() uint64 {
	for _, fd := range p.fds {
		var st [2]uint32 // tp_packets, tp_drops (reset on read)
		l := uint32(8)
		_, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), syscall.SOL_PACKET, packetStatistics,
			uintptr(unsafe.Pointer(&st[0])), uintptr(unsafe.Pointer(&l)), 0)
		if e == 0 {
			p.drops += uint64(st[1])
		}
	}
	return p.drops
}
func (p *packetRxPort) Close() error {
	for _, q := range p.qs {
		q.Close()
	}
	return nil
}

func (q *packetRxQueue) Poll(h func([]byte)) (int, error) {
	for i := range q.batch.iovs {
		q.batch.iovs[i].SetLen(frameBuf)
	}
	r, _, e := syscall.Syscall6(sysRecvmmsg, uintptr(q.fd), uintptr(unsafe.Pointer(&q.batch.hdrs[0])), batchSize, msgWaitForOne, 0, 0)
	if e != 0 {
		if e == syscall.EAGAIN || e == syscall.EINTR {
			return 0, nil
		}
		return 0, fmt.Errorf("recvmmsg: %v", e)
	}
	for i := 0; i < int(r); i++ {
		h(q.batch.bufs[i][:q.batch.hdrs[i].n])
	}
	return int(r), nil
}

func (q *packetRxQueue) Close() error { return syscall.Close(q.fd) }
