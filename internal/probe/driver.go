package probe

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// batchSize is the number of frames handled per Send/Poll call.
const batchSize = 64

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
	// VLAN is the 802.1Q VLAN ID that the frames on this port carry: set
	// with AF_XDP on the physical interface of a port with a VLAN; 0 when
	// untagged, including AF_PACKET on a VLAN subinterface (the kernel adds
	// and removes the tag).
	VLAN int `json:"vlan,omitempty"`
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
	// VLAN is the VLAN ID of the port (0 = untagged) and VLANIfname its VLAN
	// subinterface. AF_XDP works on the physical interface (zero-copy is not
	// available on VLAN subinterfaces) and handles the tag itself; AF_PACKET
	// uses the VLAN subinterface.
	VLAN       int
	VLANIfname string
}

// packetIfname returns the interface AF_PACKET uses.
func (o Options) packetIfname(ifname string) string {
	if o.VLAN > 0 && o.VLANIfname != "" {
		return o.VLANIfname
	}
	return ifname
}

// OpenTx opens transmit queues on ifname (the physical interface).
func OpenTx(ifname string, o Options) (TxPort, error) {
	switch o.Driver {
	case "afpacket":
		return openPacketTx(o.packetIfname(ifname), o)
	case "afxdp":
		return openXDPTx(ifname, o)
	case "", "auto":
		p, err := openXDPTx(ifname, o)
		if err == nil {
			return p, nil
		}
		q, err2 := openPacketTx(o.packetIfname(ifname), o)
		if err2 != nil {
			return nil, fmt.Errorf("AF_XDP: %v / AF_PACKET: %v", err, err2)
		}
		return q, nil
	}
	return nil, i18n.New("err.probe.unknown_driver", "driver", o.Driver)
}

// OpenRx opens receive queues on ifname (the physical interface), filtering
// probes by UDP port (and VLAN ID).
func OpenRx(ifname string, o Options) (RxPort, error) {
	switch o.Driver {
	case "afpacket":
		return openPacketRx(o.packetIfname(ifname), o)
	case "afxdp":
		return openXDPRx(ifname, o)
	case "", "auto":
		p, err := openXDPRx(ifname, o)
		if err == nil {
			return p, nil
		}
		q, err2 := openPacketRx(o.packetIfname(ifname), o)
		if err2 != nil {
			return nil, fmt.Errorf("AF_XDP: %v / AF_PACKET: %v", err, err2)
		}
		return q, nil
	}
	return nil, i18n.New("err.probe.unknown_driver", "driver", o.Driver)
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
		return nil, i18n.New("err.probe.no_interface", "name", name, "err", err)
	}
	if ifi.Flags&net.FlagUp == 0 {
		return nil, i18n.New("err.probe.interface_down", "name", name)
	}
	return ifi, nil
}

// InterfaceHasAddr reports whether ifname has address a configured.
func InterfaceHasAddr(ifname string, a netip.Addr) bool {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return false
	}
	addrs, _ := ifi.Addrs()
	for _, x := range addrs {
		if p, err := netip.ParsePrefix(x.String()); err == nil && p.Addr().Unmap() == a.Unmap() {
			return true
		}
	}
	return false
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }
