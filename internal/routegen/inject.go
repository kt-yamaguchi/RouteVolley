package routegen

import (
	"container/heap"
	"math"
	"math/bits"
	"net/netip"
	"sort"
	"strconv"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Route generation methods for route injection (design ch.17).
const (
	MethodIncrement = "increment" // fixed-length prefixes laid out back to back
	MethodInternet  = "internet"  // prefix lengths in the ratio of the Internet table
)

// Fixed prefix lengths of the increment method.
const (
	IncrementLenV4 = 24
	IncrementLenV6 = 48
)

// Prefix length limits of the internet distribution method.
const (
	MinLenV4, MaxLenV4 = 8, 32
	MinLenV6, MaxLenV6 = 16, 64
)

// distSeed seeds the shuffle of prefix lengths, so that the same settings
// always produce the same routes. Changing it changes every generated set.
const distSeed = 0x5256_494e_4a45_4354 // "RVINJECT"

// FamilySpec describes the routes of one address family to inject.
type FamilySpec struct {
	V6     bool
	Count  int
	Method string     // MethodIncrement / MethodInternet
	Start  netip.Addr // first address to use
	MinLen int        // internet distribution only
	MaxLen int        // internet distribution only
}

// FamilyRoutes is the result of GenerateFamily.
type FamilyRoutes struct {
	Prefixes []Prefix
	// First and Last bound the addresses used (the first address of the
	// lowest prefix and the last address of the highest one).
	First, Last netip.Addr
	// SpanPct is the share (%) of the family's space (IPv4: the whole
	// 32-bit space, IPv6: 2000::/3) that First–Last covers.
	SpanPct float64
	// Lengths is the number of prefixes per prefix length.
	Lengths map[int]int
}

func famName(v6 bool) string {
	if v6 {
		return "IPv6"
	}
	return "IPv4"
}

func width(v6 bool) int {
	if v6 {
		return 128
	}
	return 32
}

// pow2 returns 2^n (n < 128).
func pow2(n int) u128 {
	if n >= 64 {
		return u128{hi: 1 << (n - 64)}
	}
	return u128{lo: 1 << n}
}

func (u u128) sub(v u128) u128 {
	lo, b := bits.Sub64(u.lo, v.lo, 0)
	hi, _ := bits.Sub64(u.hi, v.hi, b)
	return u128{hi, lo}
}

func (u u128) float() float64 { return float64(u.hi)*math.Exp2(64) + float64(u.lo) }

// trailingZeros returns the alignment of u in bits (w for zero).
func (u u128) trailingZeros(w int) int {
	if u.isZero() {
		return w
	}
	if u.lo != 0 {
		return min(bits.TrailingZeros64(u.lo), w)
	}
	return 64 + bits.TrailingZeros64(u.hi)
}

// bitLen returns the number of bits needed to hold u.
func (u u128) bitLen() int {
	if u.hi != 0 {
		return 64 + bits.Len64(u.hi)
	}
	return bits.Len64(u.lo)
}

// interval is a half-open address range [lo, hi).
type interval struct{ lo, hi u128 }

// usable returns the address ranges routes may use, in ascending order:
// IPv4 without 0.0.0.0/8, 127.0.0.0/8 and 224.0.0.0/3 (multicast and
// class E), IPv6 2000::/3.
func usable(v6 bool) []interval {
	if v6 {
		return []interval{{u128{hi: 0x2000 << 48}, u128{hi: 0x4000 << 48}}}
	}
	return []interval{{u128{lo: 1 << 24}, u128{lo: 127 << 24}}, {u128{lo: 128 << 24}, u128{lo: 224 << 24}}}
}

// spaceFrom returns the usable ranges at or after start.
func spaceFrom(v6 bool, start u128) []interval {
	var out []interval
	for _, iv := range usable(v6) {
		if !start.less(iv.hi) {
			continue
		}
		if iv.lo.less(start) {
			iv.lo = start
		}
		out = append(out, iv)
	}
	return out
}

func sizeOf(ivs []interval) u128 {
	var s u128
	for _, iv := range ivs {
		s = s.add(iv.hi.sub(iv.lo))
	}
	return s
}

// noSpace builds the error for routes that do not fit: fit routes of
// count fit, and the routes need needPct % of the space after start.
func noSpace(s FamilySpec, fit int, need float64, avail u128) error {
	pct := 100 * need / avail.float()
	id := "err.routegen.inj_no_space_v4"
	if s.V6 {
		id = "err.routegen.inj_no_space_v6"
	}
	return i18n.New(id, "start", s.Start, "fit", fit, "count", s.Count, "pct", pct)
}

// GenerateFamily generates the routes of one address family for route
// injection. Routes never overlap, are aligned to their prefix length and
// skip the reserved IPv4 ranges; IPv6 routes stay inside 2000::/3.
func GenerateFamily(s FamilySpec) (*FamilyRoutes, error) {
	fam := famName(s.V6)
	if !s.Start.IsValid() || s.Start.Is4In6() || s.Start.Is6() != s.V6 {
		return nil, i18n.New("err.routegen.inj_start_family", "family", fam, "start", s.Start)
	}
	if s.Count < 1 || s.Count > MaxRoutes {
		return nil, i18n.New("err.routegen.inj_count", "family", fam, "max", MaxRoutes)
	}
	start := toU128(addr16(s.Start), s.V6)
	if s.V6 {
		if iv := usable(true)[0]; start.less(iv.lo) || !start.less(iv.hi) {
			return nil, i18n.New("err.routegen.inj_outside_v6", "start", s.Start)
		}
	}
	if len(spaceFrom(s.V6, start)) == 0 {
		return nil, i18n.New("err.routegen.inj_start_no_space", "start", s.Start)
	}
	var r *FamilyRoutes
	var err error
	switch s.Method {
	case MethodIncrement:
		r, err = increment(s, start)
	case MethodInternet:
		r, err = internet(s, start)
	default:
		return nil, i18n.New("err.routegen.inj_method", "value", s.Method)
	}
	if err != nil {
		return nil, err
	}
	r.Lengths = map[int]int{}
	lo, hi := toU128(r.Prefixes[0].A, s.V6), u128{}
	for _, p := range r.Prefixes {
		r.Lengths[int(p.Bits)]++
		a := toU128(p.A, s.V6)
		if a.less(lo) {
			lo = a
		}
		if e := a.or(hostMask(int(p.Bits), s.V6)); hi.less(e) {
			hi = e
		}
	}
	r.First, r.Last = lo.addr(s.V6), hi.addr(s.V6)
	space := pow2(32)
	if s.V6 {
		space = pow2(125)
	}
	r.SpanPct = 100 * hi.sub(lo).add(u128{lo: 1}).float() / space.float()
	return r, nil
}

// increment lays /24 (IPv4) or /48 (IPv6) prefixes out back to back.
func increment(s FamilySpec, start u128) (*FamilyRoutes, error) {
	plen := IncrementLenV4
	if s.V6 {
		plen = IncrementLenV6
	}
	w := width(s.V6)
	if !start.and(hostMask(plen, s.V6)).isZero() {
		masked := netip.PrefixFrom(s.Start, plen).Masked()
		return nil, i18n.New("err.routegen.inj_unaligned", "start", s.Start, "bits", plen, "aligned", masked.Addr())
	}
	size := pow2(w - plen)
	space := spaceFrom(s.V6, start)
	r := &FamilyRoutes{Prefixes: make([]Prefix, 0, s.Count)}
	cur, k := start, 0
	if len(space) > 0 && cur.less(space[0].lo) {
		cur = space[0].lo
	}
	for len(r.Prefixes) < s.Count {
		// The reserved ranges are /8 aligned, so a /24 never straddles one.
		if k >= len(space) {
			need := size.float() * float64(s.Count)
			return nil, noSpace(s, len(r.Prefixes), need, sizeOf(spaceFrom(s.V6, start)))
		}
		if space[k].hi.less(cur.add(size)) {
			k++
			if k < len(space) {
				cur = space[k].lo
			}
			continue
		}
		r.Prefixes = append(r.Prefixes, Prefix{A: cur.bytes(s.V6), Bits: uint8(plen), V6: s.V6})
		cur = cur.add(size)
	}
	return r, nil
}

// DistLengths returns the number of routes per prefix length for count
// routes of the built-in distribution, folding lengths shorter than minLen
// into minLen and longer than maxLen into maxLen and apportioning by the
// largest remainder method.
func DistLengths(v6 bool, count, minLen, maxLen int) map[int]int {
	dist := DistIPv4
	if v6 {
		dist = DistIPv6
	}
	folded := map[int]int64{}
	var total int64
	for l, c := range dist {
		folded[min(max(l, minLen), maxLen)] += int64(c)
		total += int64(c)
	}
	lens := make([]int, 0, len(folded))
	for l := range folded {
		lens = append(lens, l)
	}
	sort.Ints(lens)
	out := map[int]int{}
	rem := make(map[int]int64, len(lens))
	left := count
	for _, l := range lens {
		q := int64(count) * folded[l]
		out[l] = int(q / total)
		rem[l] = q % total
		left -= out[l]
	}
	// Largest remainders first; ties go to the shorter prefix length.
	sort.SliceStable(lens, func(i, j int) bool { return rem[lens[i]] > rem[lens[j]] })
	for i := 0; i < left; i++ {
		out[lens[i]]++
	}
	for l, n := range out {
		if n == 0 {
			delete(out, l)
		}
	}
	return out
}

// splitmix64 is a small, fixed pseudo-random generator: its output must not
// change between Go versions, or the same settings would give other routes.
type splitmix64 uint64

func (x *splitmix64) next() uint64 {
	*x += 0x9e3779b97f4a7c15
	z := uint64(*x)
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// addrHeap is a min-heap of addresses (free blocks of one prefix length).
type addrHeap []u128

func (h addrHeap) Len() int           { return len(h) }
func (h addrHeap) Less(i, j int) bool { return h[i].less(h[j]) }
func (h addrHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *addrHeap) Push(x any)        { *h = append(*h, x.(u128)) }
func (h *addrHeap) Pop() any {
	old := *h
	v := old[len(old)-1]
	*h = old[:len(old)-1]
	return v
}

// internet lays out prefixes whose lengths follow the built-in
// distribution. The lengths are shuffled with a fixed seed; each prefix
// then takes the lowest free block of its size at or after the start
// address (a buddy allocator), so the gaps that alignment leaves are filled
// by later, longer prefixes and the routes use about as much space as
// their sizes add up to.
func internet(s FamilySpec, start u128) (*FamilyRoutes, error) {
	w := width(s.V6)
	lo, hi := MinLenV4, MaxLenV4
	if s.V6 {
		lo, hi = MinLenV6, MaxLenV6
	}
	if s.MinLen < lo || s.MaxLen > hi || s.MinLen > s.MaxLen {
		return nil, i18n.New("err.routegen.inj_len_range", "family", famName(s.V6), "lo", lo, "hi", hi)
	}
	counts := DistLengths(s.V6, s.Count, s.MinLen, s.MaxLen)
	seq := make([]uint8, 0, s.Count)
	lens := make([]int, 0, len(counts))
	for l := range counts {
		lens = append(lens, l)
	}
	sort.Ints(lens)
	var need float64
	for _, l := range lens {
		for range counts[l] {
			seq = append(seq, uint8(l))
		}
		need += float64(counts[l]) * pow2(w-l).float()
	}
	rng := splitmix64(distSeed)
	for i := len(seq) - 1; i > 0; i-- {
		j := int(rng.next() % uint64(i+1))
		seq[i], seq[j] = seq[j], seq[i]
	}

	// Free blocks per prefix length, seeded with the usable space after
	// the start address cut into maximal aligned blocks.
	free := make([]addrHeap, w+1)
	space := spaceFrom(s.V6, start)
	for _, iv := range space {
		for a := iv.lo; a.less(iv.hi); {
			k := min(a.trailingZeros(w), iv.hi.sub(a).bitLen()-1)
			free[w-k] = append(free[w-k], a)
			a = a.add(pow2(k))
		}
	}
	for i := range free {
		heap.Init(&free[i])
	}
	r := &FamilyRoutes{Prefixes: make([]Prefix, 0, s.Count)}
	for _, l := range seq {
		best := -1
		for k := 0; k <= int(l); k++ {
			if len(free[k]) > 0 && (best < 0 || free[k][0].less(free[best][0])) {
				best = k
			}
		}
		if best < 0 {
			return nil, noSpace(s, len(r.Prefixes), need, sizeOf(space))
		}
		a := heap.Pop(&free[best]).(u128)
		for k := best + 1; k <= int(l); k++ {
			heap.Push(&free[k], a.add(pow2(w-k)))
		}
		r.Prefixes = append(r.Prefixes, Prefix{A: a.bytes(s.V6), Bits: l, V6: s.V6})
	}
	return r, nil
}

// FormatRange formats the address range of generated routes.
func (r *FamilyRoutes) FormatRange() string {
	return r.First.String() + " – " + r.Last.String()
}

// LengthSummary formats the prefix length counts as "/16:13 /17:8 ...".
func (r *FamilyRoutes) LengthSummary() string {
	lens := make([]int, 0, len(r.Lengths))
	for l := range r.Lengths {
		lens = append(lens, l)
	}
	sort.Ints(lens)
	b := []byte{}
	for i, l := range lens {
		if i > 0 {
			b = append(b, ' ')
		}
		b = append(b, '/')
		b = strconv.AppendInt(b, int64(l), 10)
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(r.Lengths[l]), 10)
	}
	return string(b)
}
