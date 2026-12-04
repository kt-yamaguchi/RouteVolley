package probe

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// TxQueue transmits frames on one NIC queue. It is used by one goroutine.
type TxQueue interface {
	// Send asks fill to build up to n frames (fill writes frame i into buf
	// and returns its length) and submits them. It returns how many were
	// submitted, which can be fewer than n when the ring is full.
	Send(n int, fill func(buf []byte, i int) int) (int, error)
	// Flush makes sure submitted frames are handed to the NIC.
	Flush() error
	Close() error
}

// RxQueue receives frames from one NIC queue. It is used by one goroutine.
type RxQueue interface {
	// Poll calls h for each received frame and returns the number of
	// frames. When nothing arrives it waits briefly (≤ ~100 ms) and returns 0.
	Poll(h func(frame []byte)) (int, error)
	Close() error
}

// PortInfo describes how a port is driven (recorded in the results).
type PortInfo struct {
	Ifname string `json:"ifname"`
	MAC    string `json:"mac"`
	Driver string `json:"driver"` // afxdp / afpacket
	Mode   string `json:"mode"`   // e.g. "zerocopy/native", "copy/generic"
	Queues int    `json:"queues"` // queues in use
	NICQ   int    `json:"nic_queues"`
}

// TxPort is a set of transmit queues on one interface.
type TxPort interface {
	Queues() []TxQueue
	Info() PortInfo
	Close() error
}

// RxPort is a set of receive queues on one interface.
type RxPort interface {
	Queues() []RxQueue
	Info() PortInfo
	// Drops returns packets dropped by the kernel/NIC path for this socket
	// set (AF_XDP rx_dropped + rx_ring_full, or PACKET_STATISTICS drops).
	Drops() uint64
	Close() error
}

// Options selects the packet I/O backend.
type Options struct {
	Driver  string // "auto" (AF_XDP, then AF_PACKET), "afxdp", "afpacket"
	XDPMode string // "auto", "zerocopy", "copy", "generic"
	Queues  int    // 0: all NIC queues
	UDPPort uint16 // probe UDP port (receive filter)
}

// OpenTx opens transmit queues on ifname.
func OpenTx(ifname string, o Options) (TxPort, error) {
	switch o.Driver {
	case "afpacket":
		return openPacketTx(ifname, o)
	case "afxdp":
		return openXDPTx(ifname, o)
	case "", "auto":
		p, err := openXDPTx(ifname, o)
		if err == nil {
			return p, nil
		}
		q, err2 := openPacketTx(ifname, o)
		if err2 != nil {
			return nil, fmt.Errorf("AF_XDP: %v / AF_PACKET: %v", err, err2)
		}
		return q, nil
	}
	return nil, fmt.Errorf("不明なドライバ %q", o.Driver)
}

// OpenRx opens receive queues on ifname, filtering probes by UDP port.
func OpenRx(ifname string, o Options) (RxPort, error) {
	switch o.Driver {
	case "afpacket":
		return openPacketRx(ifname, o)
	case "afxdp":
		return openXDPRx(ifname, o)
	case "", "auto":
		p, err := openXDPRx(ifname, o)
		if err == nil {
			return p, nil
		}
		q, err2 := openPacketRx(ifname, o)
		if err2 != nil {
			return nil, fmt.Errorf("AF_XDP: %v / AF_PACKET: %v", err, err2)
		}
		return q, nil
	}
	return nil, fmt.Errorf("不明なドライバ %q", o.Driver)
}

// NICQueues returns the number of RX and TX queues of an interface.
func NICQueues(ifname string) (rx, tx int) {
	ents, _ := os.ReadDir(filepath.Join("/sys/class/net", ifname, "queues"))
	for _, e := range ents {
		switch {
		case strings.HasPrefix(e.Name(), "rx-"):
			rx++
		case strings.HasPrefix(e.Name(), "tx-"):
			tx++
		}
	}
	return max(rx, 1), max(tx, 1)
}

func iface(name string) (*net.Interface, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return nil, fmt.Errorf("インターフェース %s が見つかりません: %w", name, err)
	}
	if ifi.Flags&net.FlagUp == 0 {
		return nil, fmt.Errorf("インターフェース %s がダウンしています", name)
	}
	return ifi, nil
}

// PinThread locks the calling goroutine to its OS thread and, if cpu >= 0,
// binds that thread to the CPU (design ch.6: dedicated cores for TX/RX).
func PinThread(cpu int) error {
	runtime.LockOSThread()
	if cpu < 0 {
		return nil
	}
	var mask [1024 / 64]uint64
	if cpu >= len(mask)*64 {
		return errors.New("CPU番号が大きすぎます")
	}
	mask[cpu/64] |= 1 << (uint(cpu) % 64)
	_, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0])))
	if e != 0 {
		return fmt.Errorf("CPU %d への割り当てに失敗しました: %v", cpu, e)
	}
	return nil
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }
