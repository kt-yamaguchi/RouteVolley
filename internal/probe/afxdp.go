package probe

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// AF_XDP backend implemented directly on the kernel ABI (linux/if_xdp.h).

const (
	afXDP  = 44
	solXDP = 283

	xdpMmapOffsets   = 1
	xdpRxRing        = 2
	xdpTxRing        = 3
	xdpUmemReg       = 4
	xdpUmemFillRing  = 5
	xdpUmemCompRing  = 6
	xdpStatistics    = 7
	xdpCopy          = 1 << 1
	xdpZeroCopy      = 1 << 2
	xdpUseNeedWakeup = 1 << 3

	pgoffRxRing   = 0
	pgoffTxRing   = 0x80000000
	pgoffFillRing = 0x100000000
	pgoffCompRing = 0x180000000

	ringNeedWakeup = 1

	xskFrameSize = 2048
)

type ringOffset struct{ producer, consumer, desc, flags uint64 }

type mmapOffsets struct{ rx, tx, fr, cr ringOffset }

type ring struct {
	mem   []byte
	prod  *uint32
	cons  *uint32
	flags *uint32
	desc  unsafe.Pointer
	size  uint32
	mask  uint32
}

func mapRing(fd int, off ringOffset, pgoff int64, size uint32, descSize uintptr) (ring, error) {
	l := int(off.desc + uint64(size)*uint64(descSize))
	mem, err := syscall.Mmap(fd, pgoff, l, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_POPULATE)
	if err != nil {
		return ring{}, fmt.Errorf("リングのmmapに失敗しました: %w", err)
	}
	base := unsafe.Pointer(&mem[0])
	return ring{
		mem:   mem,
		prod:  (*uint32)(unsafe.Add(base, off.producer)),
		cons:  (*uint32)(unsafe.Add(base, off.consumer)),
		flags: (*uint32)(unsafe.Add(base, off.flags)),
		desc:  unsafe.Add(base, off.desc),
		size:  size,
		mask:  size - 1,
	}, nil
}

func (r *ring) addr(i uint32) *uint64 { return (*uint64)(unsafe.Add(r.desc, uintptr(i&r.mask)*8)) }

type xdpDesc struct {
	addr    uint64
	len     uint32
	options uint32
}

func (r *ring) xdesc(i uint32) *xdpDesc {
	return (*xdpDesc)(unsafe.Add(r.desc, uintptr(i&r.mask)*16))
}

func (r *ring) needWakeup() bool { return atomic.LoadUint32(r.flags)&ringNeedWakeup != 0 }

type xsk struct {
	fd       int
	umem     []byte
	frames   uint32
	fill     ring
	comp     ring
	rx       ring
	tx       ring
	zerocopy bool
}

func setsockoptPtr(fd, opt int, p unsafe.Pointer, l uintptr) error {
	_, _, e := syscall.Syscall6(syscall.SYS_SETSOCKOPT, uintptr(fd), solXDP, uintptr(opt), uintptr(p), l, 0)
	if e != 0 {
		return e
	}
	return nil
}

// newXSK creates an AF_XDP socket with its own UMEM bound to ifindex/queue.
// bindMode: "auto" tries zero-copy first, then copy.
func newXSK(ifindex, queue int, rx, tx bool, frames uint32, bindMode string) (*xsk, error) {
	fd, err := syscall.Socket(afXDP, syscall.SOCK_RAW, 0)
	if err != nil {
		return nil, fmt.Errorf("AF_XDPソケットを作れません: %w", err)
	}
	s := &xsk{fd: fd, frames: frames}
	fail := func(e error) (*xsk, error) { s.close(); return nil, e }
	s.umem, err = syscall.Mmap(-1, 0, int(frames)*xskFrameSize, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS|syscall.MAP_POPULATE)
	if err != nil {
		return fail(fmt.Errorf("UMEMの確保に失敗しました: %w", err))
	}
	var reg [32]byte
	binary.LittleEndian.PutUint64(reg[0:], uint64(uintptr(unsafe.Pointer(&s.umem[0]))))
	binary.LittleEndian.PutUint64(reg[8:], uint64(len(s.umem)))
	binary.LittleEndian.PutUint32(reg[16:], xskFrameSize)
	if err := setsockoptPtr(fd, xdpUmemReg, unsafe.Pointer(&reg[0]), 32); err != nil {
		return fail(fmt.Errorf("UMEMの登録に失敗しました: %w", err))
	}
	fillN, compN, rxN, txN := uint32(64), uint32(64), uint32(0), uint32(0)
	if rx {
		fillN, rxN = frames, frames/2
	}
	if tx {
		compN, txN = frames, frames/2
	}
	for _, o := range []struct {
		opt int
		n   uint32
	}{{xdpUmemFillRing, fillN}, {xdpUmemCompRing, compN}, {xdpRxRing, rxN}, {xdpTxRing, txN}} {
		if o.n == 0 {
			continue
		}
		n := o.n
		if err := setsockoptPtr(fd, o.opt, unsafe.Pointer(&n), 4); err != nil {
			return fail(fmt.Errorf("リングサイズの設定に失敗しました: %w", err))
		}
	}
	var off mmapOffsets
	ol := uint32(unsafe.Sizeof(off))
	if _, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), solXDP, xdpMmapOffsets,
		uintptr(unsafe.Pointer(&off)), uintptr(unsafe.Pointer(&ol)), 0); e != 0 {
		return fail(fmt.Errorf("XDP_MMAP_OFFSETSの取得に失敗しました: %v", e))
	}
	if s.fill, err = mapRing(fd, off.fr, pgoffFillRing, fillN, 8); err != nil {
		return fail(err)
	}
	if s.comp, err = mapRing(fd, off.cr, pgoffCompRing, compN, 8); err != nil {
		return fail(err)
	}
	if rx {
		if s.rx, err = mapRing(fd, off.rx, pgoffRxRing, rxN, 16); err != nil {
			return fail(err)
		}
	}
	if tx {
		if s.tx, err = mapRing(fd, off.tx, pgoffTxRing, txN, 16); err != nil {
			return fail(err)
		}
	}
	modes := []uint16{xdpZeroCopy, xdpCopy}
	switch bindMode {
	case "zerocopy":
		modes = modes[:1]
	case "copy", "generic":
		modes = modes[1:]
	}
	var berr error
	for _, m := range modes {
		var sa [16]byte
		binary.LittleEndian.PutUint16(sa[0:], afXDP)
		binary.LittleEndian.PutUint16(sa[2:], m|xdpUseNeedWakeup)
		binary.LittleEndian.PutUint32(sa[4:], uint32(ifindex))
		binary.LittleEndian.PutUint32(sa[8:], uint32(queue))
		_, _, e := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&sa[0])), 16)
		if e == 0 {
			s.zerocopy = m == xdpZeroCopy
			berr = nil
			break
		}
		berr = e
	}
	if berr != nil {
		return fail(fmt.Errorf("AF_XDPソケットのbind（キュー%d）に失敗しました: %w", queue, berr))
	}
	if rx {
		// hand every frame to the kernel through the fill ring
		for i := uint32(0); i < fillN; i++ {
			*s.fill.addr(i) = uint64(i) * xskFrameSize
		}
		atomic.StoreUint32(s.fill.prod, fillN)
	}
	return s, nil
}

func (s *xsk) close() {
	for _, r := range []*ring{&s.fill, &s.comp, &s.rx, &s.tx} {
		if r.mem != nil {
			syscall.Munmap(r.mem)
			r.mem = nil
		}
	}
	if s.fd >= 0 {
		syscall.Close(s.fd)
		s.fd = -1
	}
	if s.umem != nil {
		syscall.Munmap(s.umem)
		s.umem = nil
	}
}

func (s *xsk) kick() {
	_, _, _ = syscall.Syscall6(syscall.SYS_SENDTO, uintptr(s.fd), 0, 0, syscall.MSG_DONTWAIT, 0, 0)
}

type xdpStats struct {
	RxDropped, RxInvalid, TxInvalid, RxRingFull, RxFillEmpty, TxRingEmpty uint64
}

func (s *xsk) stats() xdpStats {
	var st xdpStats
	l := uint32(unsafe.Sizeof(st))
	syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(s.fd), solXDP, xdpStatistics,
		uintptr(unsafe.Pointer(&st)), uintptr(unsafe.Pointer(&l)), 0)
	return st
}

func modeName(zc bool, generic bool) string {
	m := "copy"
	if zc {
		m = "zerocopy"
	}
	if generic {
		return m + "/generic"
	}
	return m + "/native"
}

// ---- TX ----

type xdpTxQueue struct {
	s        *xsk
	next     uint32 // frames produced
	done     uint32 // frames completed
	cachedTx uint32
}

type xdpTxPort struct {
	info PortInfo
	qs   []TxQueue
	xs   []*xsk
}

func openXDPTx(ifname string, o Options) (TxPort, error) {
	ifi, err := iface(ifname)
	if err != nil {
		return nil, err
	}
	_, nq := NICQueues(ifname)
	n := o.Queues
	if n <= 0 || n > nq {
		n = min(max(n, 1), nq)
	}
	p := &xdpTxPort{info: PortInfo{Ifname: ifname, MAC: ifi.HardwareAddr.String(), Driver: "afxdp", Queues: n, NICQ: nq}}
	for q := 0; q < n; q++ {
		s, err := newXSK(ifi.Index, q, false, true, 4096, o.XDPMode)
		if err != nil {
			p.Close()
			return nil, err
		}
		p.xs = append(p.xs, s)
		p.qs = append(p.qs, &xdpTxQueue{s: s})
		p.info.Mode = modeName(s.zerocopy, false)
	}
	if o.XDPMode == "generic" {
		p.info.Mode = modeName(false, true)
	}
	return p, nil
}

func (p *xdpTxPort) Queues() []TxQueue { return p.qs }
func (p *xdpTxPort) Info() PortInfo    { return p.info }
func (p *xdpTxPort) Close() error {
	for _, s := range p.xs {
		s.close()
	}
	return nil
}

func (q *xdpTxQueue) reclaim() {
	c := &q.s.comp
	prod := atomic.LoadUint32(c.prod)
	cons := atomic.LoadUint32(c.cons)
	if n := prod - cons; n > 0 {
		q.done += n
		atomic.StoreUint32(c.cons, prod)
	}
}

func (q *xdpTxQueue) Send(n int, fill func([]byte, int) int) (int, error) {
	q.reclaim()
	s := q.s
	inflight := q.next - q.done
	free := s.frames - inflight
	t := &s.tx
	prod := atomic.LoadUint32(t.prod)
	if t.size-(prod-q.cachedTx) < uint32(n) {
		q.cachedTx = atomic.LoadUint32(t.cons)
	}
	ringFree := t.size - (prod - q.cachedTx)
	k := min(uint32(n), free, ringFree)
	for i := uint32(0); i < k; i++ {
		addr := uint64(q.next%s.frames) * xskFrameSize
		l := fill(s.umem[addr:addr+xskFrameSize], int(i))
		d := t.xdesc(prod + i)
		d.addr, d.len, d.options = addr, uint32(l), 0
		q.next++
	}
	if k > 0 {
		atomic.StoreUint32(t.prod, prod+k)
	}
	if k > 0 || inflight > 0 {
		if t.needWakeup() {
			s.kick()
		}
	}
	return int(k), nil
}

func (q *xdpTxQueue) Flush() error {
	deadline := time.Now().Add(time.Second)
	for {
		q.reclaim()
		if q.next == q.done {
			return nil
		}
		if q.s.tx.needWakeup() {
			q.s.kick()
		}
		if time.Now().After(deadline) {
			return errors.New("送信完了待ちがタイムアウトしました")
		}
		time.Sleep(50 * time.Microsecond)
	}
}

func (q *xdpTxQueue) Close() error { return nil }

// ---- RX ----

type xdpRxQueue struct {
	s    *xsk
	idle int
	pfd  [1]pollFd
}

type pollFd struct {
	fd      int32
	events  int16
	revents int16
}

type xdpRxPort struct {
	info   PortInfo
	qs     []RxQueue
	xs     []*xsk
	mapFD  int
	progFD int
	linkFD int
}

func openXDPRx(ifname string, o Options) (RxPort, error) {
	ifi, err := iface(ifname)
	if err != nil {
		return nil, err
	}
	nq, _ := NICQueues(ifname)
	p := &xdpRxPort{mapFD: -1, progFD: -1, linkFD: -1,
		info: PortInfo{Ifname: ifname, MAC: ifi.HardwareAddr.String(), Driver: "afxdp", NICQ: nq}}
	// Sockets on every NIC queue so that probes spread by RSS are not
	// lost (design ch.9). Queues option can only reduce it on purpose.
	n := nq
	if o.Queues > 0 && o.Queues < nq {
		n = o.Queues
	}
	p.info.Queues = n
	if p.mapFD, err = createXSKMap(nq); err != nil {
		return nil, err
	}
	code, err := probeXDPProgram(p.mapFD, o.UDPPort)
	if err != nil {
		p.Close()
		return nil, err
	}
	if p.progFD, err = loadXDP(code); err != nil {
		p.Close()
		return nil, err
	}
	// Attach: native mode first unless generic is requested.
	generic := false
	switch o.XDPMode {
	case "generic":
		p.linkFD, err = attachXDP(p.progFD, ifi.Index, xdpFlagsSKBMode)
		generic = true
	case "zerocopy", "copy":
		p.linkFD, err = attachXDP(p.progFD, ifi.Index, xdpFlagsDrvMode)
	default:
		p.linkFD, err = attachXDP(p.progFD, ifi.Index, xdpFlagsDrvMode)
		if err != nil {
			p.linkFD, err = attachXDP(p.progFD, ifi.Index, xdpFlagsSKBMode)
			generic = true
		}
	}
	if err != nil {
		p.Close()
		if err == syscall.EBUSY || err == syscall.EEXIST {
			return nil, fmt.Errorf("%s には既に別のXDPプログラムが装着されています（ip link set dev %s xdp off で外してください）", ifname, ifname)
		}
		return nil, fmt.Errorf("XDPプログラムの装着に失敗しました: %w", err)
	}
	bindMode := o.XDPMode
	if generic {
		bindMode = "copy"
	}
	for q := 0; q < n; q++ {
		s, err := newXSK(ifi.Index, q, true, false, 8192, bindMode)
		if err != nil {
			p.Close()
			return nil, err
		}
		p.xs = append(p.xs, s)
		if err := mapUpdateU32(p.mapFD, uint32(q), uint32(s.fd)); err != nil {
			p.Close()
			return nil, fmt.Errorf("XSKMAPの更新に失敗しました: %w", err)
		}
		rq := &xdpRxQueue{s: s}
		rq.pfd[0] = pollFd{fd: int32(s.fd), events: 1 /* POLLIN */}
		p.qs = append(p.qs, rq)
		p.info.Mode = modeName(s.zerocopy, generic)
	}
	return p, nil
}

func (p *xdpRxPort) Queues() []RxQueue { return p.qs }
func (p *xdpRxPort) Info() PortInfo    { return p.info }
func (p *xdpRxPort) Drops() uint64 {
	var d uint64
	for _, s := range p.xs {
		st := s.stats()
		d += st.RxDropped + st.RxRingFull
	}
	return d
}
func (p *xdpRxPort) Close() error {
	for _, fd := range []*int{&p.linkFD, &p.progFD, &p.mapFD} {
		if *fd >= 0 {
			syscall.Close(*fd)
			*fd = -1
		}
	}
	for _, s := range p.xs {
		s.close()
	}
	p.xs = nil
	return nil
}

const rxBatch = 64

func (q *xdpRxQueue) Poll(h func([]byte)) (int, error) {
	s := q.s
	r := &s.rx
	prod := atomic.LoadUint32(r.prod)
	cons := atomic.LoadUint32(r.cons)
	n := min(prod-cons, rxBatch)
	if n == 0 {
		if s.fill.needWakeup() {
			syscall.Syscall6(syscall.SYS_RECVFROM, uintptr(s.fd), 0, 0, syscall.MSG_DONTWAIT, 0, 0)
		}
		q.idle++
		if q.idle > 2000 {
			// nothing for a while: block in ppoll (100 ms) instead of spinning
			ts := syscall.Timespec{Nsec: 100_000_000}
			syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&q.pfd[0])), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
			q.idle = 0
		}
		return 0, nil
	}
	q.idle = 0
	f := &s.fill
	fprod := atomic.LoadUint32(f.prod)
	for i := uint32(0); i < n; i++ {
		d := r.xdesc(cons + i)
		h(s.umem[d.addr : d.addr+uint64(d.len)])
		*f.addr(fprod + i) = d.addr &^ (xskFrameSize - 1)
	}
	atomic.StoreUint32(r.cons, cons+n)
	atomic.StoreUint32(f.prod, fprod+n)
	return int(n), nil
}

func (q *xdpRxQueue) Close() error { return nil }
