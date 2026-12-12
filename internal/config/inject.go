package config

import (
	"encoding/json"
	"net/netip"
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// Address family choices of route injection.
const (
	FamilyIPv4 = "ipv4"
	FamilyIPv6 = "ipv6"
	FamilyBoth = "both"
)

// Stop actions of route injection.
const (
	StopWithdraw = "withdraw" // withdraw the routes, then send Cease
	StopClose    = "close"    // send Cease right away
)

// Limits of the route injection attributes (design ch.17).
const (
	MaxExtraASPath      = 254 // additional AS numbers after the local AS
	MaxCommunities      = 32
	MaxLargeCommunities = 32
)

// InjectRoutes is the route settings of one address family.
type InjectRoutes struct {
	Count  int    `json:"count"`
	Method string `json:"method"` // increment / internet
	Start  string `json:"start"`
	MinLen int    `json:"min_len"` // internet distribution only
	MaxLen int    `json:"max_len"` // internet distribution only
}

// InjectConfig is the route injection configuration (F-18, design ch.17),
// kept as the "current injection settings" in the data directory.
type InjectConfig struct {
	Family string `json:"family"` // ipv4 / ipv6 / both
	// PortA holds port addresses of older versions (see LegacyAddrs). The
	// NEXT_HOP is the port A address of the port settings.
	PortA LegacyAddrs  `json:"port_a,omitzero"`
	BGP   BGP          `json:"bgp"`
	IPv4  InjectRoutes `json:"ipv4"`
	IPv6  InjectRoutes `json:"ipv6"`
	Attrs struct {
		Communities      string `json:"communities"`       // "65001:100 no-export"
		LargeCommunities string `json:"large_communities"` // "65001:1:2"
		ASPath           string `json:"as_path"`           // additional AS numbers after the local AS
	} `json:"attrs"`
	Stop string `json:"stop"` // withdraw / close
}

// DefaultInject returns the route injection defaults. The addresses and
// the router ID have no default.
func DefaultInject() InjectConfig {
	var c InjectConfig
	c.BGP.LocalAS, c.BGP.PeerAS = 65001, 65000
	c.IPv4 = InjectRoutes{Count: 100000, Method: routegen.MethodIncrement, Start: "1.0.0.0", MinLen: 16, MaxLen: 24}
	c.IPv6 = InjectRoutes{Count: 100000, Method: routegen.MethodIncrement, Start: "2400::", MinLen: 29, MaxLen: 48}
	c.Defaults()
	return c
}

// Defaults fills unset values.
func (c *InjectConfig) Defaults() {
	if c.Family == "" {
		c.Family = FamilyBoth
	}
	c.BGP.defaults()
	if c.IPv4.Method == "" {
		c.IPv4.Method = routegen.MethodIncrement
	}
	if c.IPv6.Method == "" {
		c.IPv6.Method = routegen.MethodIncrement
	}
	if c.Stop == "" {
		c.Stop = StopWithdraw
	}
}

// ParseInject decodes a JSON route injection configuration. Missing keys
// take the defaults.
func ParseInject(b []byte) (*InjectConfig, error) {
	c := DefaultInject()
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, i18n.New("err.inject.json", "err", err)
	}
	c.PortA = LegacyAddrs{}
	c.Defaults()
	return &c, nil
}

// InjectResolved holds the parsed, validated values of an InjectConfig.
type InjectResolved struct {
	A4, A6       netip.Prefix // port A addresses (port settings)
	Peer4, Peer6 netip.Addr
	RouterID     netip.Addr
	V4, V6       *routegen.FamilySpec // nil: family not injected
	// Attrs are the path attributes of every route; ASPath starts with the
	// local AS. NextHop is left unset (the port A address of the family).
	Attrs routegen.Attrs
	// Warnings are problems that do not prevent starting (a BGP peer outside
	// the subnet of port A).
	Warnings []i18n.Message
}

// ParseASPath parses the additional AS numbers (space or comma separated).
func ParseASPath(s string) ([]uint32, error) {
	var out []uint32
	for _, f := range routegen.SplitList(s) {
		as, err := strconv.ParseUint(f, 10, 32)
		if err != nil || as == 0 {
			return nil, i18n.New("err.inject.as_path", "value", f)
		}
		out = append(out, uint32(as))
	}
	if len(out) > MaxExtraASPath {
		return nil, i18n.New("err.inject.as_path_len", "n", len(out), "max", MaxExtraASPath)
	}
	return out, nil
}

// Resolve validates the configuration with the port A addresses of the port
// settings and returns parsed values. Route generation (and its address
// space check) is left to the caller.
func (c *InjectConfig) Resolve(ports PortAddrs) (*InjectResolved, error) {
	r := &InjectResolved{A4: ports.A4, A6: ports.A6}
	var v4, v6 bool
	switch c.Family {
	case FamilyIPv4:
		v4 = true
	case FamilyIPv6:
		v6 = true
	case FamilyBoth:
		v4, v6 = true, true
	default:
		return nil, i18n.New("err.inject.family", "value", c.Family)
	}
	var err error
	if r.Peer4, err = optAddr(c.BGP.Peer4, "field.peer4"); err != nil {
		return nil, err
	}
	if r.Peer6, err = optAddr(c.BGP.Peer6, "field.peer6"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.BGP.RouterID) == "" {
		return nil, i18n.New("err.inject.router_id_required")
	}
	if r.RouterID, err = optAddr(c.BGP.RouterID, "field.router_id"); err != nil {
		return nil, err
	}
	if !r.RouterID.Is4() {
		return nil, i18n.New("err.config.router_id_ipv4")
	}
	if err := c.BGP.check(); err != nil {
		return nil, err
	}
	if v4 {
		if err := needPort(r.A4, false, "A"); err != nil {
			return nil, err
		}
	}
	if v6 {
		if err := needPort(r.A6, true, "A"); err != nil {
			return nil, err
		}
	}
	type need struct {
		ok     bool
		family string
		what   string
	}
	var checks []need
	if v4 {
		if !c.BGP.Combined || !r.Peer6.IsValid() {
			checks = append(checks, need{r.Peer4.Is4(), "IPv4", "field.peer4"})
		}
	}
	if v6 {
		if !c.BGP.Combined || !r.Peer4.IsValid() {
			checks = append(checks, need{r.Peer6.Is6(), "IPv6", "field.peer6"})
		}
	}
	for _, n := range checks {
		if !n.ok {
			return nil, i18n.New("err.config.need", "family", n.family, "what", i18n.M(n.what))
		}
	}
	spec := func(rt InjectRoutes, isV6 bool) (*routegen.FamilySpec, error) {
		fam := "IPv4"
		if isV6 {
			fam = "IPv6"
		}
		if rt.Count < 1 {
			return nil, i18n.New("err.routegen.inj_count", "family", fam, "max", routegen.MaxRoutes)
		}
		switch rt.Method {
		case routegen.MethodIncrement, routegen.MethodInternet:
		default:
			return nil, i18n.New("err.routegen.inj_method", "value", rt.Method)
		}
		a, err := netip.ParseAddr(strings.TrimSpace(rt.Start))
		if err != nil || a.Is6() != isV6 || a.Is4In6() || a.Zone() != "" {
			return nil, i18n.New("err.routegen.inj_start_family", "family", fam, "start", rt.Start)
		}
		return &routegen.FamilySpec{V6: isV6, Count: rt.Count, Method: rt.Method, Start: a, MinLen: rt.MinLen, MaxLen: rt.MaxLen}, nil
	}
	total := 0
	if v4 {
		if r.V4, err = spec(c.IPv4, false); err != nil {
			return nil, err
		}
		total += r.V4.Count
	}
	if v6 {
		if r.V6, err = spec(c.IPv6, true); err != nil {
			return nil, err
		}
		total += r.V6.Count
	}
	if total > routegen.MaxRoutes {
		return nil, i18n.New("err.routegen.too_many", "total", total, "max", routegen.MaxRoutes)
	}

	extra, err := ParseASPath(c.Attrs.ASPath)
	if err != nil {
		return nil, err
	}
	r.Attrs.Origin = routegen.OriginIGP
	r.Attrs.ASPath = append([]uint32{c.BGP.LocalAS}, extra...)
	for _, f := range routegen.SplitList(c.Attrs.Communities) {
		v, err := routegen.ParseCommunity(f)
		if err != nil {
			return nil, err
		}
		r.Attrs.Communities = append(r.Attrs.Communities, v)
	}
	if n := len(r.Attrs.Communities); n > MaxCommunities {
		return nil, i18n.New("err.inject.too_many_attrs", "what", "COMMUNITY", "n", n, "max", MaxCommunities)
	}
	for _, f := range routegen.SplitList(c.Attrs.LargeCommunities) {
		v, err := routegen.ParseLargeCommunity(f)
		if err != nil {
			return nil, err
		}
		r.Attrs.LargeCommunities = append(r.Attrs.LargeCommunities, v)
	}
	if n := len(r.Attrs.LargeCommunities); n > MaxLargeCommunities {
		return nil, i18n.New("err.inject.too_many_attrs", "what", "LARGE_COMMUNITY", "n", n, "max", MaxLargeCommunities)
	}
	switch c.Stop {
	case StopWithdraw, StopClose:
	default:
		return nil, i18n.New("err.inject.stop", "value", c.Stop)
	}
	r.Warnings = peerWarnings(r.Peer4, r.Peer6, r.A4, r.A6)
	return r, nil
}

// FormatASPath formats an AS_PATH as space separated AS numbers.
func FormatASPath(p []uint32) string {
	s := make([]string, len(p))
	for i, as := range p {
		s[i] = strconv.FormatUint(uint64(as), 10)
	}
	return strings.Join(s, " ")
}
