package netcfg

import (
	"net/netip"
	"slices"
)

// Addr is an address configured on an interface.
type Addr struct {
	Prefix    netip.Prefix `json:"prefix"`
	Permanent bool         `json:"permanent"` // not learned (SLAAC, DHCP): no lifetime
}

// LinkLocal reports whether the address is an IPv6 link-local address,
// which is never removed.
func (a Addr) LinkLocal() bool { return a.Prefix.Addr().Is6() && a.Prefix.Addr().IsLinkLocalUnicast() }

// Link is one network interface as read from the kernel.
type Link struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"` // "vlan", "bond", "bridge", "veth", ... (empty for physical NICs)
	VLAN     int    `json:"vlan,omitempty"` // VLAN ID of a vlan link
	Parent   int    `json:"-"`              // IFLA_LINK: lower device of a vlan link
	Master   int    `json:"-"`              // IFLA_MASTER: bond / bridge / VRF it belongs to
	Up       bool   `json:"up"`             // administratively up
	Oper     string `json:"oper"`           // operstate (up, down, lowerlayerdown, ...)
	Loopback bool   `json:"-"`
	MAC      string `json:"mac,omitempty"`
	Speed    string `json:"speed,omitempty"` // e.g. 1000Mb/s
	Addrs    []Addr `json:"addrs"`
}

// Route is a default route (only those are read).
type Route struct {
	V6    bool
	OIFs  []int // output interfaces (several for multipath)
	Proto int   // RTPROT_*
	Table int
}

// rtprotRA is the protocol of routes learned from IPv6 router advertisements.
const rtprotRA = 9

// Snapshot is the state of the kernel used to check and plan changes.
type Snapshot struct {
	Links         []Link
	DefaultRoutes []Route
}

// Link returns the link named name, or nil.
func (s *Snapshot) Link(name string) *Link {
	for i := range s.Links {
		if s.Links[i].Name == name {
			return &s.Links[i]
		}
	}
	return nil
}

// LinkByIndex returns the link with the index, or nil.
func (s *Snapshot) LinkByIndex(index int) *Link {
	for i := range s.Links {
		if s.Links[i].Index == index {
			return &s.Links[i]
		}
	}
	return nil
}

// children returns the vlan links whose lower device is parent.
func (s *Snapshot) children(parent *Link) []*Link {
	var out []*Link
	for i := range s.Links {
		if l := &s.Links[i]; l.Kind == "vlan" && l.Parent == parent.Index {
			out = append(out, l)
		}
	}
	return out
}

// HasAddr reports whether the link named name has address p (same address
// and length).
func (s *Snapshot) HasAddr(name string, p netip.Prefix) bool {
	l := s.Link(name)
	return l != nil && slices.ContainsFunc(l.Addrs, func(a Addr) bool { return a.Prefix == p })
}
