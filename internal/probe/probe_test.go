package probe

import (
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

var (
	macA = net.HardwareAddr{0x02, 0, 0, 0, 0, 0xa}
	macB = net.HardwareAddr{0x02, 0, 0, 0, 0, 0xb}
)

func table(t testing.TB) *routegen.Table {
	tb, err := routegen.Generate([]routegen.BlockSpec{
		{Start: netip.MustParsePrefix("10.100.0.0/24"), Step: netip.MustParseAddr("0.0.1.0"), Count: 1000},
		{Start: netip.MustParsePrefix("2001:db8:100::/48"), Step: netip.MustParseAddr("0:0:1::"), Count: 1000},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func templates(t testing.TB, testID uint32, flags uint8) (*Template, *Template) {
	t4, err := NewTemplate(TemplateConfig{SrcMAC: macB, DstMAC: macA, Src: netip.MustParseAddr("198.51.100.1"), SrcPort: 7747, DstPort: 7747, TestID: testID, Flags: flags})
	if err != nil {
		t.Fatal(err)
	}
	t6, err := NewTemplate(TemplateConfig{SrcMAC: macB, DstMAC: macA, Src: netip.MustParseAddr("2001:db8:b::1"), SrcPort: 7747, DstPort: 7747, TestID: testID, Flags: flags})
	if err != nil {
		t.Fatal(err)
	}
	return t4, t6
}

func fullChecksum(b []byte) uint16 { return ^fold(sum16(b, 0)) }

func TestTemplateIPv4(t *testing.T) {
	t4, _ := templates(t, 7, 0)
	var dst [16]byte
	copy(dst[:], []byte{10, 100, 3, 1})
	buf := make([]byte, 128)
	n := t4.Write(buf, &dst, 3, 9, 123456789)
	if n != FrameLenV4 || n+4 != 74 {
		t.Fatalf("len=%d", n)
	}
	ip := buf[EthLen : EthLen+IPv4HdrLen]
	if fullChecksum(ip) != 0 {
		t.Errorf("IPv4 header checksum invalid: %x", ip)
	}
	var p Parsed
	if err := ParseFrame(buf[:n], 7747, &p); err != nil {
		t.Fatal(err)
	}
	if p.V6 || p.Payload.TestID != 7 || p.Payload.PrefixID != 3 || p.Payload.Seq != 9 || p.Payload.TxTimeNs != 123456789 {
		t.Errorf("%+v", p)
	}
	if binary.BigEndian.Uint16(buf[EthLen+IPv4HdrLen+6:]) != 0 {
		t.Error("IPv4 UDP checksum should be 0")
	}
}

func TestTemplateIPv6Checksum(t *testing.T) {
	_, t6 := templates(t, 7, FlagPrecheck)
	dst := netip.MustParseAddr("2001:db8:100::1").As16()
	buf := make([]byte, 128)
	for _, id := range []uint32{0, 1, 0xffffffff, 123456} {
		n := t6.Write(buf, &dst, id, id*3, int64(id)*1000)
		if n != FrameLenV6 || n+4 != 94 {
			t.Fatalf("len=%d", n)
		}
		ip := buf[EthLen:]
		// verify with a full pseudo-header checksum
		var ph []byte
		ph = append(ph, ip[8:40]...)
		ph = binary.BigEndian.AppendUint32(ph, UDPHdrLen+PayloadLen)
		ph = append(ph, 0, 0, 0, 17)
		ph = append(ph, ip[IPv6HdrLen:IPv6HdrLen+UDPHdrLen+PayloadLen]...)
		if c := fullChecksum(ph); c != 0 {
			t.Errorf("id %d: UDP checksum does not verify (%x)", id, c)
		}
		var p Parsed
		if err := ParseFrame(buf[:n], 7747, &p); err != nil || !p.V6 || p.Payload.Flags != FlagPrecheck || p.Payload.PrefixID != id {
			t.Errorf("parse: %v %+v", err, p)
		}
	}
}

func TestParseRejects(t *testing.T) {
	t4, _ := templates(t, 7, 0)
	var dst [16]byte
	buf := make([]byte, 128)
	n := t4.Write(buf, &dst, 0, 0, 0)
	var p Parsed
	if ParseFrame(buf[:n], 9999, &p) != ErrNotProbe {
		t.Error("wrong port accepted")
	}
	buf[payloadOffV4] ^= 0xff
	if ParseFrame(buf[:n], 7747, &p) != ErrNotProbe {
		t.Error("bad magic accepted")
	}
}

func TestArrivals(t *testing.T) {
	tb := table(t)
	a := NewArrivals(tb, 7747)
	t4, t6 := templates(t, 42, 0)
	buf := make([]byte, 128)
	var c RxCounters
	send := func(id uint32, tpl *Template, now int64) {
		var d [16]byte
		ProbeDst(&tb.Prefixes[id], &d)
		n := tpl.Write(buf, &d, id, 0, 0)
		a.Handle(buf[:n], now, &c)
	}
	send(1, t4, 100) // not armed
	if c.Stale != 1 {
		t.Fatalf("unarmed: %+v", c)
	}
	a.Arm(42, PhaseMeasure)
	send(1, t4, 100)
	send(1, t4, 200)
	send(1500, t6, 300)
	if a.Reached() != 2 || a.First[1] != 100 || a.Last[1] != 200 || a.Count[1] != 2 || c.Duplicate != 1 {
		t.Fatalf("reached=%d first=%d last=%d count=%d %+v", a.Reached(), a.First[1], a.Last[1], a.Count[1], c)
	}
	v4, v6 := a.ReachedFamily()
	if v4 != 1 || v6 != 1 {
		t.Errorf("family %d/%d", v4, v6)
	}
	// wrong address for the prefix ID -> invalid
	var d [16]byte
	ProbeDst(&tb.Prefixes[5], &d)
	n := t4.Write(buf, &d, 6, 0, 0)
	a.Handle(buf[:n], 1, &c)
	if c.Invalid != 1 {
		t.Errorf("mismatch not detected: %+v", c)
	}
	// precheck probes are rejected during measurement
	p4, _ := templates(t, 42, FlagPrecheck)
	send(7, p4, 1)
	if c.Stale != 2 || a.First[7] != 0 {
		t.Errorf("precheck during measure: %+v", c)
	}
	// other test ID
	o4, _ := templates(t, 41, 0)
	send(8, o4, 1)
	if c.Stale != 3 {
		t.Errorf("stale test id: %+v", c)
	}
}

func TestXDPProgramAssembles(t *testing.T) {
	code, err := probeXDPProgram(3, 7747)
	if err != nil {
		t.Fatal(err)
	}
	if len(code)%8 != 0 || len(code)/8 < 30 {
		t.Fatalf("program length %d", len(code))
	}
	// last two instructions: r0 = XDP_PASS; exit
	if code[len(code)-8] != 0x95 || code[len(code)-16] != 0xb7 {
		t.Errorf("tail %x", code[len(code)-16:])
	}
}

func BenchmarkTemplateWriteV6(b *testing.B) {
	_, t6 := templates(b, 1, 0)
	dst := netip.MustParseAddr("2001:db8:100::1").As16()
	buf := make([]byte, 128)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		t6.Write(buf, &dst, uint32(i), 1, int64(i))
	}
}

func BenchmarkArrivalsHandle(b *testing.B) {
	tb := table(b)
	a := NewArrivals(tb, 7747)
	a.Arm(1, PhaseMeasure)
	t4, _ := templates(b, 1, 0)
	frames := make([][]byte, 1000)
	for i := range frames {
		var d [16]byte
		ProbeDst(&tb.Prefixes[i], &d)
		frames[i] = make([]byte, 128)
		frames[i] = frames[i][:t4.Write(frames[i], &d, uint32(i), 0, 0)]
	}
	var c RxCounters
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		a.Handle(frames[i%1000], int64(i+1), &c)
	}
}

// TestLoopback sends probes on "lo" and receives them (root only; enable with
// RV_LO_TEST=afpacket or RV_LO_TEST=afxdp for the receiver driver).
func TestLoopback(t *testing.T) {
	drv := os.Getenv("RV_LO_TEST")
	if drv == "" {
		t.Skip("set RV_LO_TEST=afpacket|afxdp to run (root)")
	}
	tb := table(t)
	zero := net.HardwareAddr{0, 0, 0, 0, 0, 0}
	t4, _ := NewTemplate(TemplateConfig{SrcMAC: zero, DstMAC: zero, Src: netip.MustParseAddr("127.0.0.1"), SrcPort: 7747, DstPort: 7747, TestID: 5})
	t6, _ := NewTemplate(TemplateConfig{SrcMAC: zero, DstMAC: zero, Src: netip.MustParseAddr("::1"), SrcPort: 7747, DstPort: 7747, TestID: 5})
	rx, err := OpenRx("lo", Options{Driver: drv, XDPMode: "generic", UDPPort: 7747})
	if err != nil {
		t.Fatal(err)
	}
	defer rx.Close()
	t.Logf("rx: %+v", rx.Info())
	txDrv := os.Getenv("RV_LO_TX")
	if txDrv == "" {
		txDrv = "afpacket"
	}
	tx, err := OpenTx("lo", Options{Driver: txDrv, XDPMode: "generic"})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	a := NewArrivals(tb, 7747)
	a.Arm(5, PhaseMeasure)
	r := StartReceiver(rx, a, nil)
	s := StartSender(tx.Queues(), SendSpec{Table: tb, T4: t4, T6: t6, Period: 200 * time.Millisecond, Cycles: 3}, clock.Now())
	<-s.Done()
	time.Sleep(200 * time.Millisecond)
	r.Stop()
	c := r.Counters()
	t.Logf("sent=%d counters=%+v drops=%d", s.Sent(), c, rx.Drops())
	if s.Sent() != uint64(3*tb.Len()) {
		t.Errorf("sent %d", s.Sent())
	}
	if a.Reached() != int64(tb.Len()) {
		t.Errorf("reached %d of %d", a.Reached(), tb.Len())
	}
}
