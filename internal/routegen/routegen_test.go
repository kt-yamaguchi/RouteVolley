package routegen

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

func spec(start, step string, n int) BlockSpec {
	return BlockSpec{Start: netip.MustParsePrefix(start), Step: netip.MustParseAddr(step), Count: n}
}

func TestGenerateIPv4(t *testing.T) {
	tb, err := Generate([]BlockSpec{spec("10.100.0.0/24", "0.0.1.0", 300)})
	if err != nil {
		t.Fatal(err)
	}
	if tb.Len() != 300 {
		t.Fatalf("len=%d", tb.Len())
	}
	if got := tb.Prefixes[0].String(); got != "10.100.0.0/24" {
		t.Errorf("first=%s", got)
	}
	if got := tb.Prefixes[256].String(); got != "10.101.0.0/24" {
		t.Errorf("256th=%s", got)
	}
	if got := tb.Prefixes[1].ProbeAddr().String(); got != "10.100.1.1" {
		t.Errorf("probe=%s", got)
	}
	if b := tb.Prefixes[0].NLRIBytes(); len(b) != 3 || b[0] != 10 || b[1] != 100 {
		t.Errorf("nlri=%v", b)
	}
}

func TestGenerateIPv6(t *testing.T) {
	tb, err := Generate([]BlockSpec{spec("2001:db8:100::/48", "0:0:1::", 70000)})
	if err != nil {
		t.Fatal(err)
	}
	if got := tb.Prefixes[1].String(); got != "2001:db8:101::/48" {
		t.Errorf("second=%s", got)
	}
	if got := tb.Prefixes[0x10000].String(); got != "2001:db9:100::/48" {
		t.Errorf("carry=%s", got)
	}
	if got := tb.Prefixes[0].ProbeAddr().String(); got != "2001:db8:100::1" {
		t.Errorf("probe=%s", got)
	}
	v4, v6 := tb.CountFamily()
	if v4 != 0 || v6 != 70000 {
		t.Errorf("count=%d/%d", v4, v6)
	}
}

func TestProbeAddrHostRoutes(t *testing.T) {
	cases := map[string]string{
		"192.0.2.7/32":    "192.0.2.7",
		"192.0.2.6/31":    "192.0.2.6",
		"192.0.2.0/30":    "192.0.2.1",
		"2001:db8::5/128": "2001:db8::5",
		"2001:db8::4/127": "2001:db8::4",
		"2001:db8::/64":   "2001:db8::1",
	}
	for p, want := range cases {
		tb, err := Generate([]BlockSpec{spec(p, map[bool]string{true: "0:0:1::", false: "0.0.1.0"}[strings.Contains(p, ":")], 1)})
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got := tb.Prefixes[0].ProbeAddr().String(); got != want {
			t.Errorf("%s: probe=%s want %s", p, got, want)
		}
	}
}

func TestValidation(t *testing.T) {
	bad := []struct {
		s    []BlockSpec
		want string
	}{
		{[]BlockSpec{spec("10.0.0.0/24", "0.0.0.1", 2)}, "err.routegen.step_bits"},
		{[]BlockSpec{spec("10.0.0.1/24", "0.0.1.0", 2)}, "err.routegen.host_bits"},
		{[]BlockSpec{spec("255.255.255.0/24", "0.0.1.0", 2)}, "err.routegen.overflow"},
		{[]BlockSpec{spec("10.0.0.0/24", "::1", 2)}, "err.routegen.step_family"},
		{[]BlockSpec{spec("10.0.0.0/24", "0.0.1.0", 10), spec("10.0.5.0/24", "0.0.1.0", 1)}, "err.routegen.overlap"},
		{[]BlockSpec{spec("10.0.0.0/16", "0.1.0.0", 1), spec("10.0.200.0/24", "0.0.1.0", 1)}, "err.routegen.overlap"},
		{[]BlockSpec{spec("ffff:ffff:ffff:ffff:ffff:ffff:ffff:ff00/120", "::100", 2)}, "err.routegen.overflow"},
	}
	for i, c := range bad {
		_, err := Generate(c.s)
		// block errors are wrapped as "Route block N: ..."
		if u := errors.Unwrap(err); u != nil && i18n.ID(err) == "err.routegen.block" {
			err = u
		}
		if i18n.ID(err) != c.want {
			t.Errorf("case %d: err=%v (%s), want %s", i, err, i18n.ID(err), c.want)
		}
	}
	// Adjacent blocks and different families are fine.
	if _, err := Generate([]BlockSpec{spec("10.0.0.0/24", "0.0.1.0", 10), spec("10.0.10.0/24", "0.0.1.0", 10), spec("2001:db8::/48", "0:0:1::", 10)}); err != nil {
		t.Errorf("valid blocks: %v", err)
	}
}

func TestBlockOf(t *testing.T) {
	tb, _ := Generate([]BlockSpec{spec("10.0.0.0/24", "0.0.1.0", 10), spec("2001:db8::/48", "0:0:1::", 5)})
	if b := tb.BlockOf(9); b == nil || b.V6 {
		t.Error("id 9 should be v4 block")
	}
	if b := tb.BlockOf(10); b == nil || !b.V6 {
		t.Error("id 10 should be v6 block")
	}
	if b := tb.BlockOf(15); b != nil {
		t.Error("id 15 out of range")
	}
}

func TestCommunity(t *testing.T) {
	c, err := ParseCommunity("65001:100")
	if err != nil || c != 65001<<16|100 || FormatCommunity(c) != "65001:100" {
		t.Fatalf("c=%x err=%v", c, err)
	}
	if _, err := ParseCommunity("70000:1"); err == nil {
		t.Error("want error")
	}
}

func BenchmarkGenerate2M(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, err := Generate([]BlockSpec{spec("10.0.0.0/24", "0.0.1.0", 1_000_000), spec("2001:db8::/48", "0:0:1::", 1_000_000)}); err != nil {
			b.Fatal(err)
		}
	}
}
