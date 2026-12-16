// Package netcfg manages the addresses and the VLAN of tester ports A and B
// (F-20 "port settings", design ch.19). The settings are kept in
// <data_dir>/ports.json and applied to the kernel with rtnetlink: addresses
// are added and removed, VLAN subinterfaces created and deleted, links set
// up and IPv6 autoconfiguration turned off. The routing table is never
// changed.
//
// Only ports A and B (the interfaces of the system configuration) can be
// changed, and only VLAN subinterfaces named <physical>.<VLAN ID> that this
// package created and recorded in ports.json are ever deleted.
package netcfg

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// MaxVLAN is the largest VLAN ID (802.1Q; 0 and 4095 are reserved).
const MaxVLAN = 4094

// ifNameMax is the longest interface name (IFNAMSIZ - 1).
const ifNameMax = 15

// PortSettings are the settings of one port as stored in ports.json and
// exchanged with the API.
type PortSettings struct {
	VLAN int    `json:"vlan"` // 0 = untagged, 1..4094
	IPv4 string `json:"ipv4"` // address/length, empty = IPv4 not used
	IPv6 string `json:"ipv6"` // global address/length, empty = IPv6 not used
}

// CreatedVLAN is a VLAN subinterface created by RouteVolley. Only these are
// ever deleted.
type CreatedVLAN struct {
	Name   string `json:"name"`
	Parent string `json:"parent"`
	VLAN   int    `json:"vlan"`
}

// File is the content of ports.json.
type File struct {
	A       PortSettings  `json:"a"`
	B       PortSettings  `json:"b"`
	Created []CreatedVLAN `json:"created_vlans"`
}

// Get returns the settings of port "a" or "b".
func (f *File) Get(port string) PortSettings {
	if port == "b" {
		return f.B
	}
	return f.A
}

// Set replaces the settings of port "a" or "b".
func (f *File) Set(port string, s PortSettings) {
	if port == "b" {
		f.B = s
	} else {
		f.A = s
	}
}

// isCreated reports whether name is a VLAN subinterface created by
// RouteVolley on parent.
func (f *File) isCreated(name, parent string) bool {
	for _, c := range f.Created {
		if c.Name == name && c.Parent == parent {
			return true
		}
	}
	return false
}

func (f *File) addCreated(c CreatedVLAN) {
	if !f.isCreated(c.Name, c.Parent) {
		f.Created = append(f.Created, c)
	}
}

func (f *File) removeCreated(name, parent string) {
	out := f.Created[:0]
	for _, c := range f.Created {
		if c.Name != name || c.Parent != parent {
			out = append(out, c)
		}
	}
	f.Created = out
}

// ValidPort reports whether port names port A or B ("a" or "b").
func ValidPort(port string) bool { return port == "a" || port == "b" }

// PortLabel returns "A" or "B".
func PortLabel(port string) string {
	if port == "b" {
		return "B"
	}
	return "A"
}

// VLANName returns the name of the VLAN subinterface of parent.
func VLANName(parent string, vlan int) string {
	return parent + "." + strconv.Itoa(vlan)
}

// Port is the parsed settings of one port together with its interface.
type Port struct {
	Port   string // "a" / "b"
	Ifname string // physical interface (system configuration)
	VLAN   int
	V4, V6 netip.Prefix // zero when the family is not used
}

// L3Ifname returns the interface that carries the addresses, BGP, ARP and
// ND: the VLAN subinterface, or the physical interface without VLAN.
func (p *Port) L3Ifname() string {
	if p.VLAN > 0 {
		return VLANName(p.Ifname, p.VLAN)
	}
	return p.Ifname
}

// Prefix returns the address of the family (v6 = IPv6).
func (p *Port) Prefix(v6 bool) netip.Prefix {
	if v6 {
		return p.V6
	}
	return p.V4
}

// Settings returns p as stored settings.
func (p *Port) Settings() PortSettings {
	s := PortSettings{VLAN: p.VLAN}
	if p.V4.IsValid() {
		s.IPv4 = p.V4.String()
	}
	if p.V6.IsValid() {
		s.IPv6 = p.V6.String()
	}
	return s
}

// Parse checks the settings of one port by themselves (format, VLAN range,
// address kind) and returns the parsed port.
func (s PortSettings) Parse(port, ifname string) (*Port, error) {
	p := &Port{Port: port, Ifname: ifname, VLAN: s.VLAN}
	if s.VLAN < 0 || s.VLAN > MaxVLAN {
		return nil, i18n.New("err.ports.vlan_range", "value", strconv.Itoa(s.VLAN))
	}
	if s.VLAN > 0 && len(p.L3Ifname()) > ifNameMax {
		return nil, i18n.New("err.ports.vlan_name_long", "name", p.L3Ifname())
	}
	var err error
	if p.V4, err = parseAddr(s.IPv4, false); err != nil {
		return nil, err
	}
	if p.V6, err = parseAddr(s.IPv6, true); err != nil {
		return nil, err
	}
	return p, nil
}

// parseAddr parses address/length and rejects addresses that cannot be a
// port address: loopback, multicast, link-local, unspecified, the network
// address of the subnet and (IPv4) the broadcast address.
func parseAddr(s string, v6 bool) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Prefix{}, nil
	}
	fam := "IPv4"
	if v6 {
		fam = "IPv6"
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || p.Addr().Zone() != "" {
		return p, i18n.New("err.ports.addr_format", "family", fam, "value", s)
	}
	a := p.Addr()
	if a.Is4In6() || a.Is6() != v6 {
		return p, i18n.New("err.ports.addr_family", "family", fam, "value", s)
	}
	if p.Bits() == 0 {
		return p, i18n.New("err.ports.addr_len", "value", s)
	}
	switch {
	case a.IsUnspecified():
		return p, i18n.New("err.ports.addr_kind", "value", s, "kind", i18n.M("ui.ports.kind.unspecified"))
	case a.IsLoopback():
		return p, i18n.New("err.ports.addr_kind", "value", s, "kind", i18n.M("ui.ports.kind.loopback"))
	case a.IsMulticast() || (!v6 && a == netip.AddrFrom4([4]byte{255, 255, 255, 255})):
		return p, i18n.New("err.ports.addr_kind", "value", s, "kind", i18n.M("ui.ports.kind.multicast"))
	case a.IsLinkLocalUnicast():
		return p, i18n.New("err.ports.addr_kind", "value", s, "kind", i18n.M("ui.ports.kind.link_local"))
	}
	max := a.BitLen()
	if p.Bits() <= max-2 {
		if a == p.Masked().Addr() {
			return p, i18n.New("err.ports.addr_network", "value", s)
		}
		if !v6 && a == lastAddr(p) {
			return p, i18n.New("err.ports.addr_broadcast", "value", s)
		}
	}
	return p, nil
}

// lastAddr returns the last address of the subnet of p.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// subnetsOverlap reports whether the subnets of a and b overlap.
func subnetsOverlap(a, b netip.Prefix) bool {
	return a.IsValid() && b.IsValid() && a.Masked().Overlaps(b.Masked())
}
