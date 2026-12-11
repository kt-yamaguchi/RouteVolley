package bgp

import (
	"encoding/binary"
	"net/netip"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// Path attribute flags and type codes.
const (
	flagOptional   = 0x80
	flagTransitive = 0x40
	flagExtLen     = 0x10

	attrOrigin      = 1
	attrASPath      = 2
	attrNextHop     = 3
	attrMED         = 4
	attrCommunities = 8
	attrMPReach     = 14
	attrMPUnreach   = 15
	attrAS4Path     = 17
	attrLargeComm   = 32 // RFC 8092

	segASSequence = 2
)

// Group is a set of prefixes sharing the same path attributes. ASPath and
// NextHop must already be resolved (non-empty / valid).
type Group struct {
	V6       bool
	Attrs    routegen.Attrs
	Prefixes []routegen.Prefix
}

// BuildOptions controls UPDATE encoding.
type BuildOptions struct {
	MaxMsgLen   int  // 4096, or 65535 when Extended Message is negotiated
	FourOctetAS bool // AS_PATH with 4-octet AS numbers
}

// Stream is a contiguous byte stream of pre-built BGP messages.
type Stream struct {
	Buf      []byte
	Messages int
	Prefixes int
	// Counts holds the number of prefixes of each message, in order.
	Counts []int32
}

// endMsg finishes the message that starts at start and carries n prefixes.
func (s *Stream) endMsg(start, n int) {
	header(s.Buf[start:], MsgUpdate, len(s.Buf)-start)
	s.Messages++
	s.Counts = append(s.Counts, int32(n))
}

func appendAttr(b []byte, flags, typ byte, val []byte) []byte {
	if len(val) > 255 {
		b = append(b, flags|flagExtLen, typ, byte(len(val)>>8), byte(len(val)))
	} else {
		b = append(b, flags, typ, byte(len(val)))
	}
	return append(b, val...)
}

func encodeASPath(path []uint32, four bool) (asPath, as4Path []byte) {
	var p, p4 []byte
	need4 := false
	for i := 0; i < len(path); i += 255 {
		seg := path[i:min(i+255, len(path))]
		p = append(p, segASSequence, byte(len(seg)))
		p4 = append(p4, segASSequence, byte(len(seg)))
		for _, as := range seg {
			if four {
				p = binary.BigEndian.AppendUint32(p, as)
				continue
			}
			v := uint16(as)
			if as > 0xffff {
				v, need4 = ASTrans, true
			}
			p = binary.BigEndian.AppendUint16(p, v)
			p4 = binary.BigEndian.AppendUint32(p4, as)
		}
	}
	if four || !need4 {
		p4 = nil
	}
	return p, p4
}

// commonAttrs encodes the attributes that precede the NLRI-carrying part.
// For IPv6 the caller appends MP_REACH_NLRI; tail holds attributes whose
// type code is larger than 14 (AS4_PATH, LARGE_COMMUNITY) and goes after
// MP_REACH_NLRI, so that attributes stay in type code order.
func commonAttrs(g Group, opt BuildOptions) (head, tail []byte, err error) {
	a := g.Attrs
	if len(a.ASPath) == 0 {
		return nil, nil, i18n.New("err.bgp.empty_as_path")
	}
	if !a.NextHop.IsValid() || a.NextHop.Is6() != g.V6 {
		return nil, nil, i18n.New("err.bgp.bad_next_hop")
	}
	head = appendAttr(head, flagTransitive, attrOrigin, []byte{a.Origin})
	asp, as4 := encodeASPath(a.ASPath, opt.FourOctetAS)
	head = appendAttr(head, flagTransitive, attrASPath, asp)
	if !g.V6 {
		nh := a.NextHop.As4()
		head = appendAttr(head, flagTransitive, attrNextHop, nh[:])
	}
	if a.MED != nil {
		head = appendAttr(head, flagOptional, attrMED, binary.BigEndian.AppendUint32(nil, *a.MED))
	}
	if len(a.Communities) > 0 {
		var cv []byte
		for _, c := range a.Communities {
			cv = binary.BigEndian.AppendUint32(cv, c)
		}
		head = appendAttr(head, flagOptional|flagTransitive, attrCommunities, cv)
	}
	if as4 != nil {
		tail = appendAttr(tail, flagOptional|flagTransitive, attrAS4Path, as4)
	}
	if len(a.LargeCommunities) > 0 {
		lv := make([]byte, 0, 12*len(a.LargeCommunities))
		for _, c := range a.LargeCommunities {
			lv = binary.BigEndian.AppendUint32(lv, c.Global)
			lv = binary.BigEndian.AppendUint32(lv, c.Local1)
			lv = binary.BigEndian.AppendUint32(lv, c.Local2)
		}
		tail = appendAttr(tail, flagOptional|flagTransitive, attrLargeComm, lv)
	}
	return head, tail, nil
}

func nlriLen(p routegen.Prefix) int { return 1 + (int(p.Bits)+7)/8 }

func appendNLRI(b []byte, p routegen.Prefix) []byte {
	b = append(b, p.Bits)
	return append(b, p.NLRIBytes()...)
}

func estimate(groups []Group, perMsgOverhead int, opt BuildOptions) int {
	n := 0
	for _, g := range groups {
		for _, p := range g.Prefixes {
			n += nlriLen(p)
		}
		msgs := n/(opt.MaxMsgLen-perMsgOverhead) + 1
		n += msgs * perMsgOverhead
	}
	return n + 1024
}

func checkOpt(opt *BuildOptions) error {
	if opt.MaxMsgLen == 0 {
		opt.MaxMsgLen = MaxMsgLen
	}
	if opt.MaxMsgLen < 512 || opt.MaxMsgLen > MaxExtMsgLen {
		return i18n.New("err.bgp.max_msg_len", "length", opt.MaxMsgLen)
	}
	return nil
}

// BuildAnnounce assembles UPDATE messages announcing every prefix of every
// group, packing as many NLRI per message as fit (design ch.7).
func BuildAnnounce(groups []Group, opt BuildOptions) (*Stream, error) {
	if err := checkOpt(&opt); err != nil {
		return nil, err
	}
	s := &Stream{Buf: make([]byte, 0, estimate(groups, 128, opt))}
	for _, g := range groups {
		if len(g.Prefixes) == 0 {
			continue
		}
		head, tail, err := commonAttrs(g, opt)
		if err != nil {
			return nil, err
		}
		if !g.V6 {
			// header | wdLen=0 | attrLen | attrs | NLRI
			fixed := HeaderLen + 2 + 2 + len(head) + len(tail)
			room := opt.MaxMsgLen - fixed
			if room < 17 {
				return nil, i18n.New("err.bgp.attrs_too_large")
			}
			for i := 0; i < len(g.Prefixes); {
				start, first := len(s.Buf), s.Prefixes
				s.Buf = append(s.Buf, make([]byte, HeaderLen)...)
				s.Buf = append(s.Buf, 0, 0, byte((len(head)+len(tail))>>8), byte(len(head)+len(tail)))
				s.Buf = append(s.Buf, head...)
				s.Buf = append(s.Buf, tail...)
				used := 0
				for i < len(g.Prefixes) && used+nlriLen(g.Prefixes[i]) <= room {
					s.Buf = appendNLRI(s.Buf, g.Prefixes[i])
					used += nlriLen(g.Prefixes[i])
					i++
					s.Prefixes++
				}
				s.endMsg(start, s.Prefixes-first)
			}
			continue
		}
		// IPv6: header | wdLen=0 | attrLen | head | MP_REACH(ext len) | tail
		nh := g.Attrs.NextHop.As16()
		mpFixed := 4 + 2 + 1 + 1 + 16 + 1 // attr hdr (ext) + AFI + SAFI + NHlen + NH + reserved
		fixed := HeaderLen + 2 + 2 + len(head) + mpFixed + len(tail)
		room := opt.MaxMsgLen - fixed
		if room < 17 {
			return nil, i18n.New("err.bgp.attrs_too_large")
		}
		for i := 0; i < len(g.Prefixes); {
			start, first := len(s.Buf), s.Prefixes
			s.Buf = append(s.Buf, make([]byte, HeaderLen+4)...)
			s.Buf = append(s.Buf, head...)
			mpStart := len(s.Buf)
			s.Buf = append(s.Buf, flagOptional|flagExtLen, attrMPReach, 0, 0, 0, AFIIPv6, SAFIUnicast, 16)
			s.Buf = append(s.Buf, nh[:]...)
			s.Buf = append(s.Buf, 0)
			used := 0
			for i < len(g.Prefixes) && used+nlriLen(g.Prefixes[i]) <= room {
				s.Buf = appendNLRI(s.Buf, g.Prefixes[i])
				used += nlriLen(g.Prefixes[i])
				i++
				s.Prefixes++
			}
			binary.BigEndian.PutUint16(s.Buf[mpStart+2:], uint16(len(s.Buf)-mpStart-4))
			s.Buf = append(s.Buf, tail...)
			binary.BigEndian.PutUint16(s.Buf[start+HeaderLen+2:], uint16(len(s.Buf)-start-HeaderLen-4))
			s.endMsg(start, s.Prefixes-first)
		}
	}
	return s, nil
}

// BuildWithdraw assembles UPDATE messages withdrawing every prefix
// (withdrawn routes for IPv4, MP_UNREACH_NLRI for IPv6).
func BuildWithdraw(groups []Group, opt BuildOptions) (*Stream, error) {
	if err := checkOpt(&opt); err != nil {
		return nil, err
	}
	s := &Stream{Buf: make([]byte, 0, estimate(groups, 32, opt))}
	for _, g := range groups {
		if !g.V6 {
			room := opt.MaxMsgLen - HeaderLen - 4
			for i := 0; i < len(g.Prefixes); {
				start, first := len(s.Buf), s.Prefixes
				s.Buf = append(s.Buf, make([]byte, HeaderLen+2)...)
				used := 0
				for i < len(g.Prefixes) && used+nlriLen(g.Prefixes[i]) <= room {
					s.Buf = appendNLRI(s.Buf, g.Prefixes[i])
					used += nlriLen(g.Prefixes[i])
					i++
					s.Prefixes++
				}
				binary.BigEndian.PutUint16(s.Buf[start+HeaderLen:], uint16(used))
				s.Buf = append(s.Buf, 0, 0)
				s.endMsg(start, s.Prefixes-first)
			}
			continue
		}
		room := opt.MaxMsgLen - HeaderLen - 4 - 4 - 3
		for i := 0; i < len(g.Prefixes); {
			start, first := len(s.Buf), s.Prefixes
			s.Buf = append(s.Buf, make([]byte, HeaderLen+4)...)
			s.Buf = append(s.Buf, flagOptional|flagExtLen, attrMPUnreach, 0, 0, 0, AFIIPv6, SAFIUnicast)
			used := 0
			for i < len(g.Prefixes) && used+nlriLen(g.Prefixes[i]) <= room {
				s.Buf = appendNLRI(s.Buf, g.Prefixes[i])
				used += nlriLen(g.Prefixes[i])
				i++
				s.Prefixes++
			}
			binary.BigEndian.PutUint16(s.Buf[start+HeaderLen+4+2:], uint16(3+used))
			binary.BigEndian.PutUint16(s.Buf[start+HeaderLen+2:], uint16(7+used))
			s.endMsg(start, s.Prefixes-first)
		}
	}
	return s, nil
}

// GroupsFromTable converts a route table into UPDATE groups, filling the
// default AS_PATH (local AS) and NEXT_HOP (port A address of the family).
func GroupsFromTable(t *routegen.Table, localAS uint32, nh4, nh6 netip.Addr) ([]Group, error) {
	var gs []Group
	for _, b := range t.Blocks {
		a := b.Spec.Attrs
		if len(a.ASPath) == 0 {
			a.ASPath = []uint32{localAS}
		}
		if !a.NextHop.IsValid() {
			if b.V6 {
				a.NextHop = nh6
			} else {
				a.NextHop = nh4
			}
		}
		if !a.NextHop.IsValid() {
			fam := "IPv4"
			if b.V6 {
				fam = "IPv6"
			}
			return nil, i18n.New("err.bgp.no_next_hop", "family", fam)
		}
		gs = append(gs, Group{V6: b.V6, Attrs: a, Prefixes: t.Prefixes[b.FirstID : b.FirstID+b.Count]})
	}
	return gs, nil
}

// FilterGroups returns the groups of one address family.
func FilterGroups(gs []Group, v6 bool) []Group {
	var out []Group
	for _, g := range gs {
		if g.V6 == v6 {
			out = append(out, g)
		}
	}
	return out
}
