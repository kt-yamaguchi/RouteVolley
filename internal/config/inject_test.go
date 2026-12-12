package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

func validInject() InjectConfig {
	c := DefaultInject()
	c.BGP.Peer4, c.BGP.Peer6, c.BGP.RouterID = "192.0.2.2", "2001:db8:a::2", "192.0.2.1"
	return c
}

func TestInjectDefaults(t *testing.T) {
	c, err := ParseInject([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Family != FamilyBoth || c.BGP.LocalAS != 65001 || c.BGP.PeerAS != 65000 || c.BGP.HoldTime != 90 ||
		c.BGP.Keepalive != 30 || c.BGP.ExtendedMessage != "auto" || c.BGP.Mode != "active" || c.BGP.Combined ||
		c.IPv4.Count != 100000 || c.IPv4.Start != "1.0.0.0" || c.IPv4.MinLen != 16 || c.IPv4.MaxLen != 24 ||
		c.IPv6.Start != "2400::" || c.IPv6.MinLen != 29 || c.IPv6.MaxLen != 48 || c.Stop != StopWithdraw ||
		c.IPv4.Method != routegen.MethodIncrement || c.Attrs.ASPath != "" {
		t.Errorf("defaults %+v", c)
	}
	if _, err := ParseInject([]byte(`{"unknown":1}`)); err == nil {
		t.Error("unknown key accepted")
	}
	// The router ID is required (no default).
	if _, err := c.Resolve(testPorts); err == nil {
		t.Error("defaults resolved without addresses")
	}
}

func TestInjectResolve(t *testing.T) {
	c := validInject()
	c.Attrs.ASPath = "65001 65001 4200000000"
	c.Attrs.Communities = "65001:100, no-export no-advertise"
	c.Attrs.LargeCommunities = "65001:1:2 4200000000:0:4294967295"
	r, err := c.Resolve(testPorts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Attrs.ASPath, []uint32{65001, 65001, 65001, 4200000000}) {
		t.Errorf("AS_PATH %v", r.Attrs.ASPath)
	}
	if !slices.Equal(r.Attrs.Communities, []uint32{65001<<16 | 100, routegen.CommunityNoExport, routegen.CommunityNoAdvertise}) {
		t.Errorf("communities %x", r.Attrs.Communities)
	}
	if len(r.Attrs.LargeCommunities) != 2 || r.Attrs.LargeCommunities[1] != (routegen.LargeCommunity{Global: 4200000000, Local1: 0, Local2: 4294967295}) {
		t.Errorf("large %v", r.Attrs.LargeCommunities)
	}
	if r.V4 == nil || r.V6 == nil || r.V4.Count != 100000 || r.Attrs.Origin != routegen.OriginIGP {
		t.Errorf("%+v", r)
	}
	c.Family = FamilyIPv4
	c.BGP.Peer6 = ""
	if r, err = c.Resolve(PortAddrs{A4: testPorts.A4}); err != nil || r.V6 != nil {
		t.Errorf("ipv4 only: %v", err)
	}
}

func TestInjectResolveErrors(t *testing.T) {
	many := func(f string, n int) string { return strings.TrimSpace(strings.Repeat(f+" ", n)) }
	for _, c := range []struct {
		mod func(c *InjectConfig)
		id  string
	}{
		{func(c *InjectConfig) { c.Family = "x" }, "err.inject.family"},
		{func(c *InjectConfig) { c.BGP.RouterID = "" }, "err.inject.router_id_required"},
		{func(c *InjectConfig) { c.BGP.RouterID = "2001:db8::1" }, "err.config.router_id_ipv4"},
		{func(c *InjectConfig) { c.BGP.PeerAS = 65001 }, "err.config.ebgp_only"},
		{func(c *InjectConfig) { c.BGP.Peer6 = "" }, "err.config.need"},
		{func(c *InjectConfig) { c.IPv4.Count = 0 }, "err.routegen.inj_count"},
		{func(c *InjectConfig) { c.IPv4.Count, c.IPv6.Count = 1500000, 500001 }, "err.routegen.too_many"},
		{func(c *InjectConfig) { c.IPv6.Start = "1.0.0.0" }, "err.routegen.inj_start_family"},
		{func(c *InjectConfig) { c.IPv4.Method = "random" }, "err.routegen.inj_method"},
		{func(c *InjectConfig) { c.Attrs.ASPath = "65010 0" }, "err.inject.as_path"},
		{func(c *InjectConfig) { c.Attrs.ASPath = "65010 4294967296" }, "err.inject.as_path"},
		{func(c *InjectConfig) { c.Attrs.ASPath = many("65010", 255) }, "err.inject.as_path_len"},
		{func(c *InjectConfig) { c.Attrs.Communities = many("1:1", 33) }, "err.inject.too_many_attrs"},
		{func(c *InjectConfig) { c.Attrs.LargeCommunities = many("1:1:1", 33) }, "err.inject.too_many_attrs"},
		{func(c *InjectConfig) { c.Attrs.Communities = "65536:1" }, "err.routegen.community_invalid"},
		{func(c *InjectConfig) { c.Attrs.LargeCommunities = "1:1" }, "err.routegen.large_community_format"},
		{func(c *InjectConfig) { c.Stop = "x" }, "err.inject.stop"},
	} {
		cfg := validInject()
		c.mod(&cfg)
		_, err := cfg.Resolve(testPorts)
		var e *i18n.Error
		if !errors.As(err, &e) || e.Msg.ID != c.id {
			t.Errorf("%s: got %v", c.id, err)
		}
	}
	// the injected families need port A addresses
	cfg := validInject()
	if _, err := cfg.Resolve(PortAddrs{A4: testPorts.A4}); i18n.ID(err) != "err.config.need_port" {
		t.Errorf("no port A IPv6: %v", err)
	}
	cfg.Family = FamilyIPv4
	if _, err := cfg.Resolve(PortAddrs{A4: testPorts.A4}); err != nil {
		t.Errorf("IPv4 only: %v", err)
	}
	// 254 additional AS numbers and 32 of each community are accepted;
	// combined with only an IPv4 peer is enough for both families.
	cfg = validInject()
	cfg.Attrs.ASPath = many("65010", 254)
	cfg.Attrs.Communities, cfg.Attrs.LargeCommunities = many("1:1", 32), many("1:1:1", 32)
	cfg.BGP.Combined, cfg.BGP.Peer6 = true, ""
	if r, err := cfg.Resolve(testPorts); err != nil || len(r.Attrs.ASPath) != 255 {
		t.Errorf("limits: %v", err)
	}
}
