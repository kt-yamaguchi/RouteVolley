package probe

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"
)

// ResolveNeighbor returns the MAC address of gw reachable through ifname,
// reading the kernel neighbour table (ARP for IPv4, ND for IPv6). If the entry
// is missing it triggers resolution by sending a UDP datagram to gw through
// the kernel and retries until timeout (design ch.9).
func ResolveNeighbor(ifname string, src, gw netip.Addr, timeout time.Duration) (net.HardwareAddr, error) {
	ifi, err := net.InterfaceByName(ifname)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	var last time.Time
	for {
		if mac, ok := lookupNeighbor(ifi.Index, gw); ok {
			return mac, nil
		}
		if time.Since(last) > time.Second {
			trigger(src, gw, ifname)
			last = time.Now()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s（%s）のMACアドレスを解決できません。DUTのポートB側アドレスと結線を確認してください", gw, ifname)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func trigger(src, gw netip.Addr, ifname string) {
	d := net.Dialer{LocalAddr: &net.UDPAddr{IP: src.AsSlice()}}
	if src.Is6() && gw.IsLinkLocalUnicast() {
		gw = gw.WithZone(ifname)
	}
	c, err := d.Dial("udp", netip.AddrPortFrom(gw, 9).String())
	if err == nil {
		c.Write([]byte{0})
		c.Close()
	}
}

func lookupNeighbor(ifindex int, gw netip.Addr) (net.HardwareAddr, bool) {
	gw = gw.Unmap()
	if gw.Is4() {
		if mac, ok := lookupARPProc(ifindex, gw); ok {
			return mac, true
		}
	}
	return lookupNetlink(ifindex, gw)
}

func lookupARPProc(ifindex int, gw netip.Addr) (net.HardwareAddr, bool) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, false
	}
	defer f.Close()
	ifi, _ := net.InterfaceByIndex(ifindex)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 6 || fs[0] != gw.String() || (ifi != nil && fs[5] != ifi.Name) {
			continue
		}
		if fs[2] == "0x0" { // incomplete
			continue
		}
		mac, err := net.ParseMAC(fs[3])
		if err == nil && mac.String() != "00:00:00:00:00:00" {
			return mac, true
		}
	}
	return nil, false
}

// lookupNetlink dumps the neighbour table with RTM_GETNEIGH.
func lookupNetlink(ifindex int, gw netip.Addr) (net.HardwareAddr, bool) {
	fam := syscall.AF_INET
	if gw.Is6() {
		fam = syscall.AF_INET6
	}
	b, err := syscall.NetlinkRIB(syscall.RTM_GETNEIGH, fam)
	if err != nil {
		return nil, false
	}
	msgs, err := syscall.ParseNetlinkMessage(b)
	if err != nil {
		return nil, false
	}
	want := gw.AsSlice()
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWNEIGH || len(m.Data) < 12 {
			continue
		}
		idx := int(int32(binary.LittleEndian.Uint32(m.Data[4:8])))
		state := binary.LittleEndian.Uint16(m.Data[8:10])
		if idx != ifindex || state&(0x01|0x20) != 0 { // NUD_INCOMPLETE, NUD_FAILED
			continue
		}
		var dst, ll []byte
		attrs := m.Data[12:]
		for len(attrs) >= 4 {
			l := int(binary.LittleEndian.Uint16(attrs[0:2]))
			t := binary.LittleEndian.Uint16(attrs[2:4])
			if l < 4 || l > len(attrs) {
				break
			}
			v := attrs[4:l]
			switch t {
			case 1: // NDA_DST
				dst = v
			case 2: // NDA_LLADDR
				ll = v
			}
			al := min((l+3)&^3, len(attrs))
			attrs = attrs[al:]
		}
		if len(ll) == 6 && string(dst) == string(want) {
			return net.HardwareAddr(append([]byte(nil), ll...)), true
		}
	}
	return nil, false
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
