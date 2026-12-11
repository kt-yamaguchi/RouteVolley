package bgp

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// TestAnnounceCommunitiesBytes checks well-known COMMUNITY values,
// LARGE_COMMUNITY (type 32) and its position after AS4_PATH, with a
// prepended AS_PATH that contains a 4-octet AS on a 2-octet session.
func TestAnnounceCommunitiesBytes(t *testing.T) {
	tb := mustTable(t, blk("10.100.0.0/24", "0.0.1.0", 1))
	tb.Blocks[0].Spec.Attrs = routegen.Attrs{
		ASPath: []uint32{65001, 65001, 4200000000},
		Communities: []uint32{65001<<16 | 100, routegen.CommunityNoExport,
			routegen.CommunityNoAdvertise, routegen.CommunityNoExportSubconfed},
		LargeCommunities: []routegen.LargeCommunity{largeComm(65001, 1, 2), largeComm(4200000000, 4294967295, 0)},
	}
	gs, err := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: false})
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(`
		ffffffffffffffffffffffffffffffff 0070 02
		0000
		0055
		40 01 01 00
		40 02 08 0203 fde9 fde9 5ba0
		40 03 04 c0000201
		c0 08 10 fde90064 ffffff01 ffffff02 ffffff03
		c0 11 0e 0203 0000fde9 0000fde9 fa56ea00
		c0 20 18 0000fde9 00000001 00000002 fa56ea00 ffffffff 00000000
		18 0a6400`)
	if !bytes.Equal(st.Buf, want) {
		t.Fatalf("UPDATE mismatch\n got %x\nwant %x", st.Buf, want)
	}
}

// TestAnnounceIPv6LargeCommunityBytes checks that AS4_PATH and
// LARGE_COMMUNITY follow MP_REACH_NLRI.
func TestAnnounceIPv6LargeCommunityBytes(t *testing.T) {
	tb := mustTable(t, blk("2001:db8:100::/48", "0:0:1::", 1))
	tb.Blocks[0].Spec.Attrs = routegen.Attrs{
		ASPath:           []uint32{65001, 4200000000},
		LargeCommunities: []routegen.LargeCommunity{largeComm(65001, 100, 200)},
	}
	gs, _ := GroupsFromTable(tb, 65001, netip.Addr{}, netip.MustParseAddr("2001:db8:a::1"))
	st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: false})
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(`
		ffffffffffffffffffffffffffffffff 0060 02
		0000
		0049
		40 01 01 00
		40 02 06 0202 fde9 5ba0
		90 0e 001c 0002 01 10 20010db8000a00000000000000000001 00
		30 20010db80100
		c0 11 0a 0202 0000fde9 fa56ea00
		c0 20 0c 0000fde9 00000064 000000c8`)
	if !bytes.Equal(st.Buf, want) {
		t.Fatalf("UPDATE mismatch\n got %x\nwant %x", st.Buf, want)
	}
}

func largeComm(g, l1, l2 uint32) routegen.LargeCommunity {
	return routegen.LargeCommunity{Global: g, Local1: l1, Local2: l2}
}

func seqPath(n int, first, as uint32) []uint32 {
	p := []uint32{first}
	for len(p) < n {
		p = append(p, as)
	}
	return p
}

// wantSegs builds the expected AS_PATH value: AS_SEQUENCE segments of at
// most 255 ASes, each AS encoded with width bytes.
func wantSegs(path []uint32, width int) []byte {
	var b []byte
	for i := 0; i < len(path); i += 255 {
		seg := path[i:min(i+255, len(path))]
		b = append(b, 2, byte(len(seg)))
		for _, as := range seg {
			if width == 4 {
				b = binary.BigEndian.AppendUint32(b, as)
			} else {
				b = binary.BigEndian.AppendUint16(b, uint16(as))
			}
		}
	}
	return b
}

func TestASPathSegments(t *testing.T) {
	// 255 ASes (the local AS + 254 additional ones): one segment.
	p255 := seqPath(255, 65001, 65010)
	got, p4 := encodeASPath(p255, true)
	if !bytes.Equal(got, wantSegs(p255, 4)) || got[1] != 255 || len(got) != 2+255*4 || p4 != nil {
		t.Errorf("255 ASes: len %d seg %d", len(got), got[1])
	}
	// 256 ASes: two segments (255 + 1).
	p256 := seqPath(256, 65001, 65010)
	got, _ = encodeASPath(p256, true)
	if !bytes.Equal(got, wantSegs(p256, 4)) || got[1] != 255 || got[2+255*4] != 2 || got[2+255*4+1] != 1 {
		t.Errorf("256 ASes: %x", got[:4])
	}
	// 2-octet session, 4-octet AS in a 256-AS path: AS_TRANS in AS_PATH
	// and the real values in AS4_PATH, both in two segments.
	p := seqPath(256, 65001, 4200000000)
	got, p4 = encodeASPath(p, false)
	trans := seqPath(256, 65001, ASTrans)
	if !bytes.Equal(got, wantSegs(trans, 2)) {
		t.Error("2-octet AS_PATH mismatch")
	}
	if !bytes.Equal(p4, wantSegs(p, 4)) {
		t.Error("AS4_PATH mismatch")
	}
}

// TestASPathExtendedLength checks that a 255-AS path is sent with the
// extended-length attribute header in a full UPDATE.
func TestASPathExtendedLength(t *testing.T) {
	tb := mustTable(t, blk("10.100.0.0/24", "0.0.1.0", 1))
	path := seqPath(255, 65001, 4200000001)
	tb.Blocks[0].Spec.Attrs = routegen.Attrs{ASPath: path}
	gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.Addr{})
	st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: true})
	if err != nil {
		t.Fatal(err)
	}
	val := wantSegs(path, 4)
	hdr := []byte{0x50, 2, byte(len(val) >> 8), byte(len(val))}
	off := HeaderLen + 4 + 4 // header, wdLen, attrLen, ORIGIN
	if !bytes.Equal(st.Buf[off:off+4], hdr) || !bytes.Equal(st.Buf[off+4:off+4+len(val)], val) {
		t.Fatalf("AS_PATH attribute %x", st.Buf[off:off+8])
	}
}

func TestParseCommunities(t *testing.T) {
	for in, want := range map[string]uint32{
		"65001:100": 65001<<16 | 100, "no-export": 0xFFFFFF01, "NO-ADVERTISE": 0xFFFFFF02,
		"no-export-subconfed": 0xFFFFFF03, "0:0": 0,
	} {
		c, err := routegen.ParseCommunity(in)
		if err != nil || c != want {
			t.Errorf("%q: %x %v", in, c, err)
		}
	}
	for _, in := range []string{"65536:1", "1", "a:b", "no-peer"} {
		if _, err := routegen.ParseCommunity(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if s := routegen.FormatCommunity(0xFFFFFF03); s != "no-export-subconfed" {
		t.Error(s)
	}
	lc, err := routegen.ParseLargeCommunity("4200000000:4294967295:0")
	if err != nil || lc != (largeComm(4200000000, 4294967295, 0)) || lc.String() != "4200000000:4294967295:0" {
		t.Errorf("%v %v", lc, err)
	}
	for _, in := range []string{"1:2", "1:2:3:4", "4294967296:0:0", "x:1:2"} {
		if _, err := routegen.ParseLargeCommunity(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// TestStreamCounts checks the per-message prefix counts used to report
// progress while sending.
func TestStreamCounts(t *testing.T) {
	tb := mustTable(t, blk("10.0.0.0/24", "0.0.1.0", 30000), blk("2001:db8::/48", "0:0:1::", 30000))
	gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8:a::1"))
	for _, build := range []func([]Group, BuildOptions) (*Stream, error){BuildAnnounce, BuildWithdraw} {
		st, err := build(gs, BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sum := 0
		for _, n := range st.Counts {
			sum += int(n)
		}
		if len(st.Counts) != st.Messages || sum != st.Prefixes || sum != 60000 {
			t.Errorf("counts %d messages %d sum %d prefixes %d", len(st.Counts), st.Messages, sum, st.Prefixes)
		}
	}
}
