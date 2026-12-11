package routegen

import (
	"errors"
	"math"
	"net/netip"
	"sort"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

func gen(t testing.TB, s FamilySpec) *FamilyRoutes {
	t.Helper()
	r, err := GenerateFamily(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Prefixes) != s.Count {
		t.Fatalf("generated %d, want %d", len(r.Prefixes), s.Count)
	}
	return r
}

func errID(err error) string {
	var e *i18n.Error
	if errors.As(err, &e) {
		return e.Msg.ID
	}
	return ""
}

// checkRoutes verifies alignment, no overlap, the reserved ranges and the
// IPv6 2000::/3 bound.
func checkRoutes(t *testing.T, ps []Prefix) {
	t.Helper()
	s := append([]Prefix(nil), ps...)
	sort.Slice(s, func(i, j int) bool { return toU128(s[i].A, s[i].V6).less(toU128(s[j].A, s[j].V6)) })
	var prevEnd u128
	for i, p := range s {
		a := toU128(p.A, p.V6)
		if !a.and(hostMask(int(p.Bits), p.V6)).isZero() {
			t.Fatalf("%s not aligned", p)
		}
		end := a.or(hostMask(int(p.Bits), p.V6))
		if i > 0 && !prevEnd.less(a) {
			t.Fatalf("%s overlaps the previous prefix", p)
		}
		prevEnd = end
		inside := false
		for _, iv := range usable(p.V6) {
			if !a.less(iv.lo) && end.less(iv.hi) {
				inside = true
			}
		}
		if !inside {
			t.Fatalf("%s is in a reserved range / outside 2000::/3", p)
		}
	}
}

func TestIncrement(t *testing.T) {
	r := gen(t, FamilySpec{Count: 100000, Method: MethodIncrement, Start: netip.MustParseAddr("1.0.0.0")})
	if r.FormatRange() != "1.0.0.0 – 2.134.159.255" {
		t.Errorf("range %s", r.FormatRange())
	}
	if r.Prefixes[1].String() != "1.0.1.0/24" || r.Lengths[24] != 100000 {
		t.Errorf("%s %v", r.Prefixes[1], r.Lengths)
	}
	checkRoutes(t, r.Prefixes)

	r = gen(t, FamilySpec{V6: true, Count: 100000, Method: MethodIncrement, Start: netip.MustParseAddr("2400::")})
	if r.Prefixes[1].String() != "2400:0:1::/48" || r.Last.String() != "2400:1:869f:ffff:ffff:ffff:ffff:ffff" {
		t.Errorf("%s %s", r.Prefixes[1], r.Last)
	}
	checkRoutes(t, r.Prefixes)
}

func TestIncrementSkipsReserved(t *testing.T) {
	// 126.255.255.0/24 is the last before 127.0.0.0/8; the next is 128.0.0.0/24.
	r := gen(t, FamilySpec{Count: 3, Method: MethodIncrement, Start: netip.MustParseAddr("126.255.254.0")})
	want := []string{"126.255.254.0/24", "126.255.255.0/24", "128.0.0.0/24"}
	for i, p := range r.Prefixes {
		if p.String() != want[i] {
			t.Errorf("%d: %s, want %s", i, p, want[i])
		}
	}
	// A start inside 0.0.0.0/8 moves to 1.0.0.0.
	r = gen(t, FamilySpec{Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("0.0.0.0")})
	if r.Prefixes[0].String() != "1.0.0.0/24" {
		t.Error(r.Prefixes[0])
	}
	// The last usable /24 is 223.255.255.0; one more does not fit.
	r = gen(t, FamilySpec{Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("223.255.255.0")})
	if r.Prefixes[0].String() != "223.255.255.0/24" {
		t.Error(r.Prefixes[0])
	}
	_, err := GenerateFamily(FamilySpec{Count: 2, Method: MethodIncrement, Start: netip.MustParseAddr("223.255.255.0")})
	if errID(err) != "err.routegen.inj_no_space_v4" {
		t.Errorf("err %v", err)
	}
}

func TestIncrementErrors(t *testing.T) {
	for _, c := range []struct {
		s  FamilySpec
		id string
	}{
		{FamilySpec{Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("1.0.0.1")}, "err.routegen.inj_unaligned"},
		{FamilySpec{V6: true, Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("2400::1:0")}, "err.routegen.inj_unaligned"},
		{FamilySpec{V6: true, Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("fd00::")}, "err.routegen.inj_outside_v6"},
		{FamilySpec{V6: true, Count: 2, Method: MethodIncrement, Start: netip.MustParseAddr("3fff:ffff:ffff::")}, "err.routegen.inj_no_space_v6"},
		{FamilySpec{Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("2400::")}, "err.routegen.inj_start_family"},
		{FamilySpec{Count: 0, Method: MethodIncrement, Start: netip.MustParseAddr("1.0.0.0")}, "err.routegen.inj_count"},
		{FamilySpec{Count: 1, Method: MethodIncrement, Start: netip.MustParseAddr("230.0.0.0")}, "err.routegen.inj_start_no_space"},
		{FamilySpec{Count: 1, Method: "x", Start: netip.MustParseAddr("1.0.0.0")}, "err.routegen.inj_method"},
		{FamilySpec{Count: MaxRoutes + 1, Method: MethodIncrement, Start: netip.MustParseAddr("1.0.0.0")}, "err.routegen.inj_count"},
	} {
		if _, err := GenerateFamily(c.s); errID(err) != c.id {
			t.Errorf("%+v: %v, want %s", c.s, err, c.id)
		}
	}
}

// TestDistLengths checks the largest remainder apportionment.
func TestDistLengths(t *testing.T) {
	for _, c := range []struct {
		v6              bool
		count, min, max int
	}{{false, 1000000, 16, 24}, {false, 100000, 8, 32}, {false, 7, 16, 24}, {true, 100000, 29, 48}, {true, 1000000, 16, 64}} {
		got := DistLengths(c.v6, c.count, c.min, c.max)
		dist := DistIPv4
		if c.v6 {
			dist = DistIPv6
		}
		folded := map[int]float64{}
		var total float64
		for l, n := range dist {
			folded[min(max(l, c.min), c.max)] += float64(n)
			total += float64(n)
		}
		sum := 0
		for l, n := range got {
			sum += n
			if l < c.min || l > c.max {
				t.Errorf("%+v: length /%d outside the range", c, l)
			}
			// Each share is within one route of the exact quota.
			if exact := float64(c.count) * folded[l] / total; math.Abs(float64(n)-exact) >= 1 {
				t.Errorf("%+v: /%d %d routes, exact %.2f", c, l, n, exact)
			}
		}
		if sum != c.count {
			t.Errorf("%+v: total %d", c, sum)
		}
	}
	// Folding: with /16–/24, /8–/15 go to /16 and /25 to /24.
	d := DistLengths(false, 1076000, 16, 24)
	if d[16] != 13785+16+14+39+97+299+590+1191+2140 || d[24] != 683279+701 {
		t.Errorf("folded %d %d", d[16], d[24])
	}
}

func TestInternet(t *testing.T) {
	s := FamilySpec{Count: 1000000, Method: MethodInternet, Start: netip.MustParseAddr("1.0.0.0"), MinLen: 16, MaxLen: 24}
	r := gen(t, s)
	checkRoutes(t, r.Prefixes)
	want := DistLengths(false, s.Count, 16, 24)
	for l, n := range want {
		if r.Lengths[l] != n {
			t.Errorf("/%d: %d routes, want %d", l, r.Lengths[l], n)
		}
	}
	// The design's reference: about 55% of the IPv4 space; gap filling keeps
	// the span close to the sum of the prefix sizes.
	if r.SpanPct < 54 || r.SpanPct > 57 {
		t.Errorf("span %.2f%%", r.SpanPct)
	}
	t.Logf("IPv4 1M /16-/24: %s (%.1f%%)", r.FormatRange(), r.SpanPct)
	// The lengths are mixed, not grouped: the first 1000 routes include
	// several lengths.
	seen := map[uint8]bool{}
	for _, p := range r.Prefixes[:1000] {
		seen[p.Bits] = true
	}
	if len(seen) < 5 {
		t.Errorf("only %d lengths in the first 1000 routes", len(seen))
	}
	// Same settings, same routes.
	r2 := gen(t, s)
	for i := range r.Prefixes {
		if r.Prefixes[i] != r2.Prefixes[i] {
			t.Fatalf("route %d differs: %s / %s", i, r.Prefixes[i], r2.Prefixes[i])
		}
	}
}

func TestInternetSkipsReserved(t *testing.T) {
	// From 100.0.0.0, 300000 routes need more than 27 /8s and cross
	// 127.0.0.0/8; checkRoutes verifies none lands there.
	r := gen(t, FamilySpec{Count: 300000, Method: MethodInternet, Start: netip.MustParseAddr("100.0.0.0"), MinLen: 16, MaxLen: 24})
	checkRoutes(t, r.Prefixes)
	if !r.Last.Less(netip.MustParseAddr("224.0.0.0")) || r.Last.Less(netip.MustParseAddr("128.0.0.0")) {
		t.Errorf("last %s", r.Last)
	}
	// An unaligned start: the first prefix starts at or after it.
	r = gen(t, FamilySpec{Count: 1000, Method: MethodInternet, Start: netip.MustParseAddr("1.2.3.0"), MinLen: 16, MaxLen: 24})
	checkRoutes(t, r.Prefixes)
	if r.First.Less(netip.MustParseAddr("1.2.3.0")) {
		t.Errorf("first %s", r.First)
	}
}

func TestInternetIPv6(t *testing.T) {
	r := gen(t, FamilySpec{V6: true, Count: 100000, Method: MethodInternet, Start: netip.MustParseAddr("2400::"), MinLen: 29, MaxLen: 48})
	checkRoutes(t, r.Prefixes)
	if r.First != netip.MustParseAddr("2400::") {
		t.Errorf("first %s", r.First)
	}
	t.Logf("IPv6 100k /29-/48: %s (%.4f%%)", r.FormatRange(), r.SpanPct)
}

func TestInternetNoSpace(t *testing.T) {
	// With /8 as the shortest, 1M routes need about 92% of the IPv4 space,
	// more than the usable 222 /8s.
	_, err := GenerateFamily(FamilySpec{Count: 1000000, Method: MethodInternet, Start: netip.MustParseAddr("1.0.0.0"), MinLen: 8, MaxLen: 24})
	if errID(err) != "err.routegen.inj_no_space_v4" {
		t.Fatalf("err %v", err)
	}
	t.Log(err)
	_, err = GenerateFamily(FamilySpec{V6: true, Count: 1000, Method: MethodInternet, Start: netip.MustParseAddr("3fff:ff00::"), MinLen: 16, MaxLen: 64})
	if errID(err) != "err.routegen.inj_no_space_v6" {
		t.Fatalf("err %v", err)
	}
	for _, c := range [][2]int{{7, 24}, {16, 33}, {24, 16}} {
		_, err = GenerateFamily(FamilySpec{Count: 10, Method: MethodInternet, Start: netip.MustParseAddr("1.0.0.0"), MinLen: c[0], MaxLen: c[1]})
		if errID(err) != "err.routegen.inj_len_range" {
			t.Errorf("%v: %v", c, err)
		}
	}
}

func BenchmarkInternet1M(b *testing.B) {
	for b.Loop() {
		if _, err := GenerateFamily(FamilySpec{Count: 1000000, Method: MethodInternet, Start: netip.MustParseAddr("1.0.0.0"), MinLen: 16, MaxLen: 24}); err != nil {
			b.Fatal(err)
		}
	}
}
