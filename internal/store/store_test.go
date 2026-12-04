package store

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

func tbl(t *testing.T) *routegen.Table {
	tb, err := routegen.Generate([]routegen.BlockSpec{
		{Start: netip.MustParsePrefix("10.0.0.0/24"), Step: netip.MustParseAddr("0.0.1.0"), Count: 6},
		{Start: netip.MustParsePrefix("2001:db8::/48"), Step: netip.MustParseAddr("0:0:1::"), Count: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestAnalyze(t *testing.T) {
	tb := tbl(t)
	t0 := int64(1_000_000_000)
	ms := func(v float64) int64 { return t0 + int64(v*1e6) }
	// 10 prefixes; 9 reached
	first := []int64{ms(5), ms(15), ms(15.5), ms(25), ms(100), ms(101), 0, ms(30), ms(30), ms(500)}
	a := Analyze(tb, first, t0)
	if a.All.Reached != 9 || a.All.Unreached != 1 || a.All.P100Ms != nil {
		t.Fatalf("%+v", a.All)
	}
	if *a.All.FirstMs != 5 || *a.All.P50Ms != 30 || *a.All.P90Ms != 500 {
		t.Errorf("first=%v p50=%v p90=%v", *a.All.FirstMs, *a.All.P50Ms, *a.All.P90Ms)
	}
	if a.V6.Reached != 3 || a.V6.P100Ms != nil || a.V4.Unreached != 0 || *a.V4.P100Ms != 101 {
		t.Errorf("v4=%+v v6=%+v", a.V4, a.V6)
	}
	pts := a.Curve.Points
	// point at 10ms counts arrivals before 10ms
	if pts[0].Reached != 0 || pts[1].Reached != 1 || pts[2].Reached != 3 || pts[len(pts)-1].Reached != 9 {
		t.Errorf("curve %+v", pts[:4])
	}
	if pts[len(pts)-1].Ms != 510 {
		t.Errorf("last point %+v", pts[len(pts)-1])
	}
}

func TestStoreRoundTrip(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 15, 30, 0, 0, time.Local)
	id, _ := s.NewID(now)
	id2, _ := s.NewID(now)
	if id != "20261204-153000-001" || id2 != "20261204-153000-002" {
		t.Fatalf("ids %s %s", id, id2)
	}
	tb := tbl(t)
	t0 := int64(1e9)
	first := make([]int64, 10)
	last := make([]int64, 10)
	count := make([]uint32, 10)
	first[2], last[2], count[2] = t0+1500, t0+2_000_000_000, 3
	if err := s.SaveArrivals(id, first, last, count, t0); err != nil {
		t.Fatal(err)
	}
	recs, err := s.LoadArrivals(id)
	if err != nil || recs[2].FirstNs != 1500 || recs[0].FirstNs != -1 || recs[2].Count != 3 {
		t.Fatalf("%v %+v", err, recs[:3])
	}
	var buf bytes.Buffer
	WritePrefixCSV(&buf, tb, recs)
	lines := strings.Split(buf.String(), "\n")
	if lines[3] != "2,10.0.2.0/24,10.0.2.1,1.500,2000000.000,3" || lines[1] != "0,10.0.0.0/24,10.0.0.1,,,0" {
		t.Errorf("csv %q %q", lines[1], lines[3])
	}
	a := Analyze(tb, first, t0)
	m := &Meta{ID: id, StartedAt: now, EndReason: EndTimeout, Config: config.DefaultTest(), Metrics: a.All, MetricsV4: &a.V4, MetricsV6: &a.V6}
	if err := s.SaveMeta(m); err != nil {
		t.Fatal(err)
	}
	s.SaveCurve(id, &a.Curve)
	c, err := s.LoadCurve(id, m)
	if err != nil || len(c.Points) != len(a.Curve.Points) || c.TotalV6 != 4 {
		t.Fatalf("curve %v %+v", err, c)
	}
	list, _ := s.List()
	if len(list) != 1 || list[0].ID != id || list[0].V4 != 6 {
		t.Fatalf("list %+v", list)
	}
	if _, err := s.LoadMeta("../etc"); err == nil {
		t.Error("path traversal accepted")
	}
	ul, n := Unreached(tb, recs, 3)
	if n != 9 || len(ul) != 3 {
		t.Errorf("unreached %d %v", n, ul)
	}
	// profiles
	pc := config.DefaultTest()
	if err := s.SaveProfile("MX204 フルルート", &pc); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProfile("../x", &pc); err == nil {
		t.Error("bad profile name accepted")
	}
	names, _ := s.Profiles()
	if len(names) != 1 {
		t.Fatalf("profiles %v", names)
	}
	if _, err := s.LoadProfile(names[0]); err != nil {
		t.Fatal(err)
	}
}
