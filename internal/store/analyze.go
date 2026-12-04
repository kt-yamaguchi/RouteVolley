package store

import (
	"math"
	"slices"

	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// BucketMs is the curve resolution (design ch.12: 10 ms steps).
const BucketMs = 10

// Metrics are the main indicators of a test (design ch.11).
type Metrics struct {
	Total      int      `json:"total"`
	Reached    int      `json:"reached"`
	Unreached  int      `json:"unreached"`
	ReachRatio float64  `json:"reach_ratio"`
	FirstMs    *float64 `json:"first_ms"`
	P50Ms      *float64 `json:"p50_ms"`
	P90Ms      *float64 `json:"p90_ms"`
	P99Ms      *float64 `json:"p99_ms"`
	P100Ms     *float64 `json:"p100_ms"` // convergence time (all prefixes)
}

// Point is one curve sample.
type Point struct {
	Ms      int64 `json:"ms"`
	Reached int   `json:"reached"`
	V4      int   `json:"v4"`
	V6      int   `json:"v6"`
}

// Curve is the cumulative arrival curve.
type Curve struct {
	BucketMs int     `json:"bucket_ms"`
	Total    int     `json:"total"`
	TotalV4  int     `json:"total_v4"`
	TotalV6  int     `json:"total_v6"`
	Points   []Point `json:"points"`
}

// Analysis is the result of analysing first-arrival times.
type Analysis struct {
	All, V4, V6 Metrics
	Curve       Curve
}

// Analyze computes the metrics and the 10 ms cumulative curve. first holds
// monotonic first-arrival times (0 = not reached); t0 is the test start.
func Analyze(tbl *routegen.Table, first []int64, t0 int64) Analysis {
	var rel, rel4, rel6 []int64
	for id, f := range first {
		if f == 0 {
			continue
		}
		d := max(f-t0, 0)
		rel = append(rel, d)
		if tbl.Prefixes[id].V6 {
			rel6 = append(rel6, d)
		} else {
			rel4 = append(rel4, d)
		}
	}
	slices.Sort(rel)
	slices.Sort(rel4)
	slices.Sort(rel6)
	t4, t6 := tbl.CountFamily()
	a := Analysis{All: metrics(rel, len(first)), V4: metrics(rel4, t4), V6: metrics(rel6, t6)}
	a.Curve = Curve{BucketMs: BucketMs, Total: len(first), TotalV4: t4, TotalV6: t6}
	if len(rel) == 0 {
		a.Curve.Points = []Point{{0, 0, 0, 0}}
		return a
	}
	bucket := int64(BucketMs) * 1e6
	last := rel[len(rel)-1]/bucket + 1
	pts := make([]Point, 0, last+1)
	i, j, k := 0, 0, 0
	for b := int64(0); b <= last; b++ {
		end := b * bucket // count arrivals strictly before the end of [b-1, b)
		for i < len(rel) && rel[i] < end {
			i++
		}
		for j < len(rel4) && rel4[j] < end {
			j++
		}
		for k < len(rel6) && rel6[k] < end {
			k++
		}
		pts = append(pts, Point{Ms: b * BucketMs, Reached: i, V4: j, V6: k})
	}
	a.Curve.Points = pts
	return a
}

func msp(ns int64) *float64 {
	v := math.Round(float64(ns)/1e3) / 1e3 // ms with µs resolution
	return &v
}

func metrics(sorted []int64, total int) Metrics {
	m := Metrics{Total: total, Reached: len(sorted), Unreached: total - len(sorted)}
	if total > 0 {
		m.ReachRatio = float64(len(sorted)) / float64(total)
	}
	if len(sorted) == 0 {
		return m
	}
	m.FirstMs = msp(sorted[0])
	at := func(p float64) *float64 {
		need := int(math.Ceil(p * float64(total)))
		if need < 1 {
			need = 1
		}
		if need > len(sorted) {
			return nil
		}
		return msp(sorted[need-1])
	}
	m.P50Ms, m.P90Ms, m.P99Ms, m.P100Ms = at(0.5), at(0.9), at(0.99), at(1)
	return m
}
