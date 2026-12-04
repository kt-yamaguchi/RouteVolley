package bgp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

func mustTable(t testing.TB, specs ...routegen.BlockSpec) *routegen.Table {
	t.Helper()
	tb, err := routegen.Generate(specs)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func blk(start, step string, n int) routegen.BlockSpec {
	return routegen.BlockSpec{Start: netip.MustParsePrefix(start), Step: netip.MustParseAddr(step), Count: n}
}

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		panic(err)
	}
	return b
}

// TestAnnounceIPv4Bytes compares a small UPDATE with a hand-encoded one.
func TestAnnounceIPv4Bytes(t *testing.T) {
	tb := mustTable(t, blk("10.100.0.0/24", "0.0.1.0", 2))
	med := uint32(10)
	tb.Blocks[0].Spec.Attrs = routegen.Attrs{MED: &med, Communities: []uint32{65001<<16 | 100}}
	gs, err := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.Addr{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: true})
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(`
		ffffffffffffffffffffffffffffffff 0041 02
		0000
		0022
		40 01 01 00
		40 02 06 02 01 0000fde9
		40 03 04 c0000201
		80 04 04 0000000a
		c0 08 04 fde90064
		18 0a6400
		18 0a6401`)
	if !bytes.Equal(st.Buf, want) {
		t.Fatalf("UPDATE mismatch\n got %x\nwant %x", st.Buf, want)
	}
	if st.Messages != 1 || st.Prefixes != 2 {
		t.Errorf("messages=%d prefixes=%d", st.Messages, st.Prefixes)
	}
}

// TestAnnounceIPv6Bytes checks MP_REACH_NLRI encoding.
func TestAnnounceIPv6Bytes(t *testing.T) {
	tb := mustTable(t, blk("2001:db8:100::/48", "0:0:1::", 1))
	gs, _ := GroupsFromTable(tb, 65001, netip.Addr{}, netip.MustParseAddr("2001:db8:a::1"))
	st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: true})
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(`
		ffffffffffffffffffffffffffffffff 0044 02
		0000
		002d
		40 01 01 00
		40 02 06 02 01 0000fde9
		90 0e 001c 0002 01 10 20010db8000a00000000000000000001 00
		30 20010db80100`)
	if !bytes.Equal(st.Buf, want) {
		t.Fatalf("UPDATE mismatch\n got %x\nwant %x", st.Buf, want)
	}
}

func TestWithdrawBytes(t *testing.T) {
	tb := mustTable(t, blk("10.100.0.0/24", "0.0.1.0", 1), blk("2001:db8:100::/48", "0:0:1::", 1))
	gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8:a::1"))
	st, err := BuildWithdraw(gs, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(`
		ffffffffffffffffffffffffffffffff 001b 02 0004 180a6400 0000
		ffffffffffffffffffffffffffffffff 0025 02 0000 000e 900f 000a 0002 01 30 20010db80100`)
	if !bytes.Equal(st.Buf, want) {
		t.Fatalf("WITHDRAW mismatch\n got %x\nwant %x", st.Buf, want)
	}
}

func TestTwoOctetASPath(t *testing.T) {
	p, p4 := encodeASPath([]uint32{65001, 4200000000}, false)
	if !bytes.Equal(p, unhex("0202 fde9 5ba0")) {
		t.Errorf("AS_PATH %x", p)
	}
	if !bytes.Equal(p4, unhex("0202 0000fde9 fa56ea00")) {
		t.Errorf("AS4_PATH %x", p4)
	}
	if _, p4 := encodeASPath([]uint32{65001}, false); p4 != nil {
		t.Error("AS4_PATH not needed")
	}
}

// parsed is the result of decoding a message stream.
type parsed struct {
	msgs               int
	announce, withdraw []string
}

func parseStream(t testing.TB, buf []byte, max int) parsed {
	t.Helper()
	var r parsed
	readNLRI := func(b []byte, v6 bool) []string {
		var out []string
		for len(b) > 0 {
			bits := int(b[0])
			n := (bits + 7) / 8
			var a [16]byte
			copy(a[:], b[1:1+n])
			p := routegen.Prefix{A: a, Bits: uint8(bits), V6: v6}
			out = append(out, p.String())
			b = b[1+n:]
		}
		return out
	}
	for len(buf) > 0 {
		l := int(binary.BigEndian.Uint16(buf[16:]))
		if l > max {
			t.Fatalf("message length %d > %d", l, max)
		}
		m := buf[HeaderLen:l]
		buf = buf[l:]
		r.msgs++
		wl := int(binary.BigEndian.Uint16(m))
		r.withdraw = append(r.withdraw, readNLRI(m[2:2+wl], false)...)
		m = m[2+wl:]
		al := int(binary.BigEndian.Uint16(m))
		attrs := m[2 : 2+al]
		r.announce = append(r.announce, readNLRI(m[2+al:], false)...)
		for len(attrs) > 0 {
			fl, typ := attrs[0], attrs[1]
			var vl, off int
			if fl&flagExtLen != 0 {
				vl, off = int(binary.BigEndian.Uint16(attrs[2:])), 4
			} else {
				vl, off = int(attrs[2]), 3
			}
			v := attrs[off : off+vl]
			attrs = attrs[off+vl:]
			switch typ {
			case attrMPReach:
				nhl := int(v[3])
				r.announce = append(r.announce, readNLRI(v[4+nhl+1:], true)...)
			case attrMPUnreach:
				r.withdraw = append(r.withdraw, readNLRI(v[3:], true)...)
			}
		}
	}
	return r
}

func TestLargeStreamRoundTrip(t *testing.T) {
	tb := mustTable(t, blk("10.0.0.0/24", "0.0.1.0", 100000), blk("2001:db8::/48", "0:0:1::", 100000))
	gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8:a::1"))
	for _, max := range []int{MaxMsgLen, MaxExtMsgLen} {
		st, err := BuildAnnounce(gs, BuildOptions{MaxMsgLen: max, FourOctetAS: true})
		if err != nil {
			t.Fatal(err)
		}
		r := parseStream(t, st.Buf, max)
		if len(r.announce) != tb.Len() || st.Prefixes != tb.Len() {
			t.Fatalf("max=%d announced %d of %d", max, len(r.announce), tb.Len())
		}
		for i := 0; i < tb.Len(); i += 9973 {
			if r.announce[i] != tb.Prefixes[i].String() {
				t.Fatalf("prefix %d: %s != %s", i, r.announce[i], tb.Prefixes[i])
			}
		}
		if max == MaxMsgLen && (st.Messages < 250 || st.Messages > 300) {
			t.Errorf("unexpected message count %d", st.Messages)
		}
		wd, err := BuildWithdraw(gs, BuildOptions{MaxMsgLen: max})
		if err != nil {
			t.Fatal(err)
		}
		r = parseStream(t, wd.Buf, max)
		if len(r.withdraw) != tb.Len() {
			t.Fatalf("withdrew %d", len(r.withdraw))
		}
	}
}

func TestOpenRoundTrip(t *testing.T) {
	b := EncodeOpen(4200000000, 90, netip.MustParseAddr("192.0.2.1"), []Family{IPv4Unicast, IPv6Unicast}, true)
	o, err := DecodeOpen(b[HeaderLen:])
	if err != nil {
		t.Fatal(err)
	}
	if o.AS != 4200000000 || !o.FourOctetAS || !o.ExtendedMsg || o.HoldTime != 90 || len(o.Families) != 2 {
		t.Fatalf("%+v", o)
	}
	if binary.BigEndian.Uint16(b[20:]) != ASTrans {
		t.Error("2-octet AS field should be AS_TRANS")
	}
}

// fakePeer is a minimal BGP peer used to test the session code.
func fakePeer(t *testing.T, ln net.Listener, as uint32, ext bool, got chan<- parsed) {
	c, err := ln.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	read := func() (byte, []byte) {
		var h [HeaderLen]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return 0, nil
		}
		body := make([]byte, int(binary.BigEndian.Uint16(h[16:]))-HeaderLen)
		io.ReadFull(c, body)
		return h[18], body
	}
	typ, _ := read()
	if typ != MsgOpen {
		t.Errorf("first message type %d", typ)
		return
	}
	c.Write(EncodeOpen(as, 30, netip.MustParseAddr("192.0.2.2"), []Family{IPv4Unicast, IPv6Unicast}, ext))
	c.Write(EncodeKeepalive())
	var stream []byte
	for {
		var h [HeaderLen]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			break
		}
		body := make([]byte, int(binary.BigEndian.Uint16(h[16:]))-HeaderLen)
		io.ReadFull(c, body)
		if h[18] == MsgUpdate {
			stream = append(stream, h[:]...)
			stream = append(stream, body...)
		}
		if h[18] == MsgNotification {
			break
		}
	}
	max := MaxMsgLen
	if ext {
		max = MaxExtMsgLen
	}
	got <- parseStream(t, stream, max)
}

func TestSessionEndToEnd(t *testing.T) {
	for _, ext := range []bool{false, true} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan parsed, 1)
		go fakePeer(t, ln, 65000, ext, got)
		port := ln.Addr().(*net.TCPAddr).Port
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s, err := Establish(ctx, Config{
			LocalAS: 65001, PeerAS: 65000, RouterID: netip.MustParseAddr("192.0.2.1"),
			PeerAddr: netip.MustParseAddr("127.0.0.1"), PeerPort: port,
			Families: []Family{IPv4Unicast, IPv6Unicast},
		})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if s.ExtendedMsg != ext || s.Hold != 30*time.Second || s.KeepaliveIntv != 10*time.Second {
			t.Errorf("negotiation: ext=%v hold=%s ka=%s", s.ExtendedMsg, s.Hold, s.KeepaliveIntv)
		}
		tb := mustTable(t, blk("10.0.0.0/24", "0.0.1.0", 50000), blk("2001:db8::/48", "0:0:1::", 50000))
		gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8:a::1"))
		st, _ := BuildAnnounce(gs, BuildOptions{MaxMsgLen: s.MaxMsgLen, FourOctetAS: s.FourOctetAS})
		if _, err := s.WriteStream(st); err != nil {
			t.Fatal(err)
		}
		s.Close(true)
		r := <-got
		if len(r.announce) != tb.Len() {
			t.Errorf("peer received %d prefixes", len(r.announce))
		}
		ln.Close()
	}
}

func TestSessionBadPeerAS(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go fakePeer(t, ln, 65099, false, make(chan parsed, 1))
	_, err := Establish(context.Background(), Config{
		LocalAS: 65001, PeerAS: 65000, RouterID: netip.MustParseAddr("192.0.2.1"),
		PeerAddr: netip.MustParseAddr("127.0.0.1"), PeerPort: ln.Addr().(*net.TCPAddr).Port,
		Families: []Family{IPv4Unicast},
	})
	if err == nil || !strings.Contains(err.Error(), "AS65099") {
		t.Fatalf("err=%v", err)
	}
}

func BenchmarkBuildAnnounce2M(b *testing.B) {
	tb := mustTable(b, blk("10.0.0.0/24", "0.0.1.0", 1_000_000), blk("2001:db8::/48", "0:0:1::", 1_000_000))
	gs, _ := GroupsFromTable(tb, 65001, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8:a::1"))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st, err := BuildAnnounce(gs, BuildOptions{FourOctetAS: true})
		if err != nil {
			b.Fatal(err)
		}
		b.SetBytes(int64(len(st.Buf)))
	}
}
