// Package routegen generates test routes from "route blocks" (design ch.8)
// and assigns each prefix a prefix ID. The prefix ID is the common key used by
// probe destinations, receive-side accounting and result data.
package routegen

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Origin attribute values.
const (
	OriginIGP        uint8 = 0
	OriginEGP        uint8 = 1
	OriginIncomplete uint8 = 2
)

// Attrs holds the path attributes advertised for every prefix of a block.
type Attrs struct {
	ASPath      []uint32   // empty: the local AS alone
	Origin      uint8      // OriginIGP / OriginEGP / OriginIncomplete
	MED         *uint32    // nil: not sent
	Communities []uint32   // RFC 1997 communities (high16=AS, low16=value)
	NextHop     netip.Addr // invalid: port A address of the family
}

// BlockSpec defines one incremental route block (F-02).
type BlockSpec struct {
	Start netip.Prefix // first prefix, e.g. 10.100.0.0/24
	Step  netip.Addr   // increment, e.g. 0.0.1.0
	Count int          // number of prefixes
	Attrs Attrs
}

// Prefix is a compact prefix representation (18 bytes). IPv4 addresses use
// the first 4 bytes of A.
type Prefix struct {
	A    [16]byte
	Bits uint8
	V6   bool
}

// Addr returns the network address.
func (p Prefix) Addr() netip.Addr {
	if p.V6 {
		return netip.AddrFrom16(p.A)
	}
	return netip.AddrFrom4([4]byte(p.A[:4]))
}

// String returns the prefix in CIDR notation.
func (p Prefix) String() string { return netip.PrefixFrom(p.Addr(), int(p.Bits)).String() }

// NLRIBytes returns the significant octets of the prefix (ceil(bits/8)).
func (p Prefix) NLRIBytes() []byte { return p.A[:(int(p.Bits)+7)/8] }

// ProbeAddr returns the probe destination for the prefix (design ch.8):
// network+1, except /32 and /128 (the address itself) and /31 and /127
// (the first address).
func (p Prefix) ProbeAddr() netip.Addr {
	max := 32
	if p.V6 {
		max = 128
	}
	if int(p.Bits) >= max-1 {
		return p.Addr()
	}
	v := toU128(p.A, p.V6).add(u128{lo: 1})
	return v.addr(p.V6)
}

// Block describes a generated block inside a Table.
type Block struct {
	Spec    BlockSpec
	V6      bool
	FirstID uint32
	Count   uint32
}

// Table is the full set of generated prefixes. Prefix ID == index.
type Table struct {
	Prefixes []Prefix
	Blocks   []Block
}

// Len returns the number of prefixes.
func (t *Table) Len() int { return len(t.Prefixes) }

// CountFamily returns the number of IPv4 and IPv6 prefixes.
func (t *Table) CountFamily() (v4, v6 int) {
	for _, b := range t.Blocks {
		if b.V6 {
			v6 += int(b.Count)
		} else {
			v4 += int(b.Count)
		}
	}
	return
}

// BlockOf returns the block that owns prefix id.
func (t *Table) BlockOf(id uint32) *Block {
	i := sort.Search(len(t.Blocks), func(i int) bool { return t.Blocks[i].FirstID+t.Blocks[i].Count > id })
	if i < len(t.Blocks) {
		return &t.Blocks[i]
	}
	return nil
}

// MaxRoutes is the design maximum (N-01).
const MaxRoutes = 2_000_000

// Generate builds the prefix table from the given blocks and validates it.
func Generate(specs []BlockSpec) (*Table, error) {
	if len(specs) == 0 {
		return nil, i18n.New("err.routegen.no_blocks")
	}
	total := 0
	for i, s := range specs {
		if s.Count <= 0 {
			return nil, i18n.New("err.routegen.count", "n", i+1)
		}
		total += s.Count
	}
	if total > MaxRoutes {
		return nil, i18n.New("err.routegen.too_many", "total", total, "max", MaxRoutes)
	}
	t := &Table{Prefixes: make([]Prefix, 0, total)}
	for i, s := range specs {
		b, err := t.appendBlock(s)
		if err != nil {
			return nil, i18n.New("err.routegen.block", "n", i+1, "err", err)
		}
		t.Blocks = append(t.Blocks, b)
	}
	if err := t.checkOverlap(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Table) appendBlock(s BlockSpec) (Block, error) {
	if !s.Start.IsValid() {
		return Block{}, i18n.New("err.routegen.start_invalid")
	}
	start := s.Start
	if start.Addr().Is4In6() {
		return Block{}, i18n.New("err.routegen.v4mapped")
	}
	v6 := start.Addr().Is6()
	if start.Masked() != start {
		return Block{}, i18n.New("err.routegen.host_bits", "start", start, "masked", start.Masked())
	}
	if !s.Step.IsValid() || s.Step.Is6() != v6 {
		return Block{}, i18n.New("err.routegen.step_family")
	}
	step := toU128(addr16(s.Step), v6)
	if step.isZero() {
		return Block{}, i18n.New("err.routegen.step_zero")
	}
	host := hostMask(start.Bits(), v6)
	if !step.and(host).isZero() {
		return Block{}, i18n.New("err.routegen.step_bits", "step", s.Step, "bits", start.Bits())
	}
	if s.Attrs.NextHop.IsValid() && s.Attrs.NextHop.Is6() != v6 {
		return Block{}, i18n.New("err.routegen.next_hop_family")
	}
	b := Block{Spec: s, V6: v6, FirstID: uint32(len(t.Prefixes)), Count: uint32(s.Count)}
	cur := toU128(addr16(start.Addr()), v6)
	plen := uint8(start.Bits())
	for i := 0; i < s.Count; i++ {
		if i > 0 {
			var carry bool
			cur, carry = cur.addCarry(step, v6)
			if carry {
				return Block{}, i18n.New("err.routegen.overflow", "n", i+1)
			}
		}
		t.Prefixes = append(t.Prefixes, Prefix{A: cur.bytes(v6), Bits: plen, V6: v6})
	}
	return b, nil
}

// checkOverlap verifies that no two prefixes overlap. Prefixes inside one
// block never overlap (aligned non-zero step), so only blocks whose address
// ranges intersect need a full check.
func (t *Table) checkOverlap() error {
	type rng struct{ lo, hi u128 }
	ranges := make([]rng, len(t.Blocks))
	for i, b := range t.Blocks {
		first := t.Prefixes[b.FirstID]
		last := t.Prefixes[b.FirstID+b.Count-1]
		ranges[i] = rng{toU128(first.A, b.V6), toU128(last.A, b.V6).or(hostMask(int(last.Bits), b.V6))}
	}
	var suspect []int
	mark := make([]bool, len(t.Blocks))
	for i := range t.Blocks {
		for j := i + 1; j < len(t.Blocks); j++ {
			if t.Blocks[i].V6 != t.Blocks[j].V6 {
				continue
			}
			if !ranges[i].hi.less(ranges[j].lo) && !ranges[j].hi.less(ranges[i].lo) {
				if !mark[i] {
					mark[i] = true
					suspect = append(suspect, i)
				}
				if !mark[j] {
					mark[j] = true
					suspect = append(suspect, j)
				}
			}
		}
	}
	if len(suspect) == 0 {
		return nil
	}
	var ids []uint32
	for _, bi := range suspect {
		b := t.Blocks[bi]
		for k := uint32(0); k < b.Count; k++ {
			ids = append(ids, b.FirstID+k)
		}
	}
	sort.Slice(ids, func(a, b int) bool {
		pa, pb := t.Prefixes[ids[a]], t.Prefixes[ids[b]]
		if pa.V6 != pb.V6 {
			return !pa.V6
		}
		ua, ub := toU128(pa.A, pa.V6), toU128(pb.A, pb.V6)
		if ua != ub {
			return ua.less(ub)
		}
		return pa.Bits < pb.Bits
	})
	for k := 1; k < len(ids); k++ {
		p, q := t.Prefixes[ids[k-1]], t.Prefixes[ids[k]]
		if p.V6 != q.V6 {
			continue
		}
		end := toU128(p.A, p.V6).or(hostMask(int(p.Bits), p.V6))
		if !end.less(toU128(q.A, q.V6)) {
			return i18n.New("err.routegen.overlap", "a", p, "b", q)
		}
	}
	return nil
}

// ParseCommunity parses "AS:VAL" into a 32-bit community.
func ParseCommunity(s string) (uint32, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return 0, i18n.New("err.routegen.community_format", "value", s)
	}
	x, err1 := strconv.ParseUint(a, 10, 16)
	y, err2 := strconv.ParseUint(b, 10, 16)
	if err1 != nil || err2 != nil {
		return 0, i18n.New("err.routegen.community_invalid", "value", s)
	}
	return uint32(x)<<16 | uint32(y), nil
}

// FormatCommunity formats a 32-bit community as "AS:VAL".
func FormatCommunity(c uint32) string { return fmt.Sprintf("%d:%d", c>>16, c&0xffff) }

// ---- 128-bit helpers ------------------------------------------------------

type u128 struct{ hi, lo uint64 }

func addr16(a netip.Addr) [16]byte {
	if a.Is4() {
		var b [16]byte
		v := a.As4()
		copy(b[:], v[:])
		return b
	}
	return a.As16()
}

func toU128(a [16]byte, v6 bool) u128 {
	if !v6 {
		return u128{lo: uint64(binary.BigEndian.Uint32(a[:4]))}
	}
	return u128{hi: binary.BigEndian.Uint64(a[:8]), lo: binary.BigEndian.Uint64(a[8:])}
}

func (u u128) bytes(v6 bool) [16]byte {
	var b [16]byte
	if !v6 {
		binary.BigEndian.PutUint32(b[:4], uint32(u.lo))
		return b
	}
	binary.BigEndian.PutUint64(b[:8], u.hi)
	binary.BigEndian.PutUint64(b[8:], u.lo)
	return b
}

func (u u128) addr(v6 bool) netip.Addr {
	b := u.bytes(v6)
	if v6 {
		return netip.AddrFrom16(b)
	}
	return netip.AddrFrom4([4]byte(b[:4]))
}

func (u u128) add(v u128) u128 {
	lo := u.lo + v.lo
	hi := u.hi + v.hi
	if lo < u.lo {
		hi++
	}
	return u128{hi, lo}
}

// addCarry adds v and reports overflow of the 32-bit (IPv4) or 128-bit space.
func (u u128) addCarry(v u128, v6 bool) (u128, bool) {
	if !v6 {
		s := u.lo + v.lo
		return u128{lo: s & 0xffffffff}, s > 0xffffffff
	}
	lo, c := bits.Add64(u.lo, v.lo, 0)
	hi, c2 := bits.Add64(u.hi, v.hi, c)
	return u128{hi, lo}, c2 != 0
}

func (u u128) and(v u128) u128  { return u128{u.hi & v.hi, u.lo & v.lo} }
func (u u128) or(v u128) u128   { return u128{u.hi | v.hi, u.lo | v.lo} }
func (u u128) isZero() bool     { return u.hi == 0 && u.lo == 0 }
func (u u128) less(v u128) bool { return u.hi < v.hi || (u.hi == v.hi && u.lo < v.lo) }

// hostMask returns the host-part mask for a prefix length.
func hostMask(bits int, v6 bool) u128 {
	if !v6 {
		if bits >= 32 {
			return u128{}
		}
		return u128{lo: (uint64(1) << (32 - bits)) - 1}
	}
	switch {
	case bits >= 128:
		return u128{}
	case bits >= 64:
		return u128{lo: (uint64(1) << (128 - bits)) - 1}
	case bits == 0:
		return u128{^uint64(0), ^uint64(0)}
	default:
		return u128{hi: (uint64(1) << (64 - bits)) - 1, lo: ^uint64(0)}
	}
}
