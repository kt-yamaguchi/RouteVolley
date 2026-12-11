package routegen

import (
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Well-known communities (RFC 1997).
const (
	CommunityNoExport          uint32 = 0xFFFFFF01
	CommunityNoAdvertise       uint32 = 0xFFFFFF02
	CommunityNoExportSubconfed uint32 = 0xFFFFFF03
)

var wellKnown = []struct {
	name string
	val  uint32
}{
	{"no-export", CommunityNoExport},
	{"no-advertise", CommunityNoAdvertise},
	{"no-export-subconfed", CommunityNoExportSubconfed},
}

// ParseCommunity parses "AS:VAL" (16 bits each) or a well-known name
// (no-export, no-advertise, no-export-subconfed) into a 32-bit community.
func ParseCommunity(s string) (uint32, error) {
	s = strings.TrimSpace(s)
	for _, w := range wellKnown {
		if strings.EqualFold(s, w.name) {
			return w.val, nil
		}
	}
	a, b, ok := strings.Cut(s, ":")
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

// FormatCommunity formats a 32-bit community as "AS:VAL", or by name for a
// well-known community.
func FormatCommunity(c uint32) string {
	for _, w := range wellKnown {
		if c == w.val {
			return w.name
		}
	}
	return strconv.FormatUint(uint64(c>>16), 10) + ":" + strconv.FormatUint(uint64(c&0xffff), 10)
}

// LargeCommunity is an RFC 8092 large community.
type LargeCommunity struct {
	Global, Local1, Local2 uint32
}

// String formats the large community as "global:local1:local2".
func (c LargeCommunity) String() string {
	return strconv.FormatUint(uint64(c.Global), 10) + ":" + strconv.FormatUint(uint64(c.Local1), 10) + ":" + strconv.FormatUint(uint64(c.Local2), 10)
}

// ParseLargeCommunity parses "global:local1:local2" (32 bits each).
func ParseLargeCommunity(s string) (LargeCommunity, error) {
	s = strings.TrimSpace(s)
	f := strings.Split(s, ":")
	if len(f) != 3 {
		return LargeCommunity{}, i18n.New("err.routegen.large_community_format", "value", s)
	}
	var v [3]uint32
	for i, x := range f {
		n, err := strconv.ParseUint(x, 10, 32)
		if err != nil {
			return LargeCommunity{}, i18n.New("err.routegen.large_community_invalid", "value", s)
		}
		v[i] = uint32(n)
	}
	return LargeCommunity{v[0], v[1], v[2]}, nil
}

// SplitList splits a list written with spaces and/or commas.
func SplitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
}
