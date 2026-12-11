//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"log"
	"net/netip"
	"sort"
	"strings"
)

// attrLog logs the path attributes a session receives (-show-attrs): the
// AS_PATH, AS4_PATH, COMMUNITY and LARGE_COMMUNITY whenever they change, and
// the number of announced prefixes per length when the session ends.
type attrLog struct {
	four bool // 4-octet AS numbers in AS_PATH
	last string
	lens map[string]int // "IPv4 /24" -> count
}

func (a *attrLog) count(p netip.Prefix) {
	if !*showAttr {
		return
	}
	if a.lens == nil {
		a.lens = map[string]int{}
	}
	fam := "IPv4"
	if p.Addr().Is6() {
		fam = "IPv6"
	}
	a.lens[fmt.Sprintf("%s /%d", fam, p.Bits())]++
}

func asPath(v []byte, four bool) string {
	var segs []string
	for len(v) >= 2 {
		typ, n := v[0], int(v[1])
		v = v[2:]
		w := 2
		if four {
			w = 4
		}
		var as []string
		for i := 0; i < n && len(v) >= w; i++ {
			if four {
				as = append(as, fmt.Sprint(binary.BigEndian.Uint32(v)))
			} else {
				as = append(as, fmt.Sprint(binary.BigEndian.Uint16(v)))
			}
			v = v[w:]
		}
		seg := strings.Join(as, " ")
		if typ == 1 { // AS_SET
			seg = "{" + seg + "}"
		}
		segs = append(segs, fmt.Sprintf("[%d] %s", n, seg))
	}
	return strings.Join(segs, " | ")
}

var wellKnown = map[uint32]string{0xFFFFFF01: "no-export", 0xFFFFFF02: "no-advertise", 0xFFFFFF03: "no-export-subconfed"}

// update parses the path attributes of an UPDATE and logs them when they
// differ from the previous ones. A withdraw-only UPDATE has none.
func (a *attrLog) update(pa []byte) {
	var out []string
	for len(pa) > 3 {
		fl, t := pa[0], pa[1]
		vl, off := int(pa[2]), 3
		if fl&0x10 != 0 {
			vl, off = int(binary.BigEndian.Uint16(pa[2:])), 4
		}
		v := pa[off : off+vl]
		pa = pa[off+vl:]
		switch t {
		case 2:
			out = append(out, "AS_PATH "+asPath(v, a.four))
		case 17:
			out = append(out, "AS4_PATH "+asPath(v, true))
		case 8:
			var cs []string
			for ; len(v) >= 4; v = v[4:] {
				c := binary.BigEndian.Uint32(v)
				if n, ok := wellKnown[c]; ok {
					cs = append(cs, n)
				} else {
					cs = append(cs, fmt.Sprintf("%d:%d", c>>16, c&0xffff))
				}
			}
			out = append(out, fmt.Sprintf("COMMUNITY(%d) %s", len(cs), strings.Join(cs, " ")))
		case 32:
			var cs []string
			for ; len(v) >= 12; v = v[12:] {
				cs = append(cs, fmt.Sprintf("%d:%d:%d", binary.BigEndian.Uint32(v), binary.BigEndian.Uint32(v[4:]), binary.BigEndian.Uint32(v[8:])))
			}
			out = append(out, fmt.Sprintf("LARGE_COMMUNITY(%d) %s", len(cs), strings.Join(cs, " ")))
		}
	}
	if len(out) == 0 {
		return
	}
	s := strings.Join(out, "; ")
	if s != a.last {
		a.last = s
		log.Printf("Attributes: %s", s)
	}
}

// lengths logs the number of announced prefixes per length.
func (a *attrLog) lengths() {
	if !*showAttr || len(a.lens) == 0 {
		return
	}
	keys := make([]string, 0, len(a.lens))
	for k := range a.lens {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		var fi, fj string
		var li, lj int
		fmt.Sscanf(keys[i], "%s /%d", &fi, &li)
		fmt.Sscanf(keys[j], "%s /%d", &fj, &lj)
		if fi != fj {
			return fi < fj
		}
		return li < lj
	})
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, a.lens[k]))
	}
	log.Printf("Announced prefixes per length: %s", strings.Join(parts, " "))
}
