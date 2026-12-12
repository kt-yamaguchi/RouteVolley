package engine

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/bgp"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// testPeer is a minimal BGP peer that counts announced and withdrawn
// prefixes and remembers the attributes it received.
type testPeer struct {
	mu        sync.Mutex
	announced int
	withdrawn int
	notif     []byte // NOTIFICATION code, subcode
	attrTypes map[byte]bool
	conns     []net.Conn
	closed    chan struct{}
}

func (p *testPeer) counts() (int, int, []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.announced, p.withdrawn, p.notif
}

func nlriCount(b []byte) int {
	n := 0
	for len(b) > 0 {
		b = b[1+(int(b[0])+7)/8:]
		n++
	}
	return n
}

func (p *testPeer) serve(t *testing.T, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		p.conns = append(p.conns, c)
		p.mu.Unlock()
		go p.session(c)
	}
}

func (p *testPeer) session(c net.Conn) {
	defer c.Close()
	read := func() (byte, []byte, error) {
		var h [bgp.HeaderLen]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return 0, nil, err
		}
		body := make([]byte, int(binary.BigEndian.Uint16(h[16:]))-bgp.HeaderLen)
		_, err := io.ReadFull(c, body)
		return h[18], body, err
	}
	if typ, _, err := read(); err != nil || typ != bgp.MsgOpen {
		return
	}
	c.Write(bgp.EncodeOpen(65000, 30, netip.MustParseAddr("192.0.2.2"), []bgp.Family{bgp.IPv4Unicast, bgp.IPv6Unicast}, true))
	c.Write(bgp.EncodeKeepalive())
	for {
		typ, m, err := read()
		if err != nil {
			return
		}
		p.mu.Lock()
		switch typ {
		case bgp.MsgNotification:
			p.notif = m[:2]
			p.mu.Unlock()
			return
		case bgp.MsgUpdate:
			wl := int(binary.BigEndian.Uint16(m))
			p.withdrawn += nlriCount(m[2 : 2+wl])
			m = m[2+wl:]
			al := int(binary.BigEndian.Uint16(m))
			attrs := m[2 : 2+al]
			p.announced += nlriCount(m[2+al:])
			for len(attrs) > 0 {
				fl, typ := attrs[0], attrs[1]
				vl, off := int(attrs[2]), 3
				if fl&0x10 != 0 {
					vl, off = int(binary.BigEndian.Uint16(attrs[2:])), 4
				}
				v := attrs[off : off+vl]
				attrs = attrs[off+vl:]
				p.attrTypes[typ] = true
				switch typ {
				case 14: // MP_REACH_NLRI
					p.announced += nlriCount(v[4+int(v[3])+1:])
				case 15: // MP_UNREACH_NLRI
					p.withdrawn += nlriCount(v[3:])
				}
			}
		}
		p.mu.Unlock()
	}
}

// dropAll closes every connection (the DUT goes away).
func (p *testPeer) dropAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
}

func loopback(t *testing.T) string {
	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			return i.Name
		}
	}
	t.Skip("no loopback interface")
	return ""
}

// injectEnv starts a test peer on 127.0.0.1 and ::1 (the same port) and an
// engine whose port A is the loopback interface.
func injectEnv(t *testing.T) (*Engine, *testPeer, config.InjectConfig) {
	t.Helper()
	ln4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln4.Addr().(*net.TCPAddr).Port
	ln6, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err != nil {
		ln4.Close()
		t.Skip("no IPv6 loopback:", err)
	}
	t.Cleanup(func() { ln4.Close(); ln6.Close() })
	p := &testPeer{attrTypes: map[byte]bool{}}
	go p.serve(t, ln4)
	go p.serve(t, ln6)
	sys := &config.System{}
	sys.Ports.A.Ifname, sys.Ports.B.Ifname = loopback(t), "unused"
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := New(sys, st, "test")
	e.injHooks.peerPort = port
	e.SetPorts(&fakePorts{a: &netcfg.Port{Port: "a", Ifname: sys.Ports.A.Ifname,
		V4: netip.MustParsePrefix("127.0.0.1/8"), V6: netip.MustParsePrefix("::1/128")}})
	c := config.DefaultInject()
	c.BGP.Peer4, c.BGP.Peer6, c.BGP.RouterID = "127.0.0.1", "::1", "192.0.2.1"
	c.IPv4.Count, c.IPv6.Count = 20000, 20000
	return e, p, c
}

// fakePorts gives fixed port settings (loopback addresses cannot be set in
// the real port settings) and counts how often the ports were acquired.
type fakePorts struct {
	a        *netcfg.Port
	err      error // returned by Acquire
	acquired int
}

func (f *fakePorts) Ports() (a, b *netcfg.Port, file *netcfg.File, err error) {
	return f.a, &netcfg.Port{Port: "b", Ifname: "unused"}, &netcfg.File{}, nil
}

func (f *fakePorts) Acquire() (*netcfg.Lease, *netcfg.Port, *netcfg.Port, []i18n.Message, error) {
	f.acquired++
	if f.err != nil {
		return nil, nil, nil, nil, f.err
	}
	a, b, _, _ := f.Ports()
	return nil, a, b, nil, nil
}

func waitState(t *testing.T, e *Engine, want InjectState) InjectStatus {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if s := e.InjectStatus(); s.State == want {
			return s
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state %s, want %s", e.InjectStatus().State, want)
	return InjectStatus{}
}

func waitPeer(t *testing.T, p *testPeer, ann, wd int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a, w, _ := p.counts()
		if a == ann && w == wd {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	a, w, _ := p.counts()
	t.Fatalf("peer: announced %d withdrawn %d, want %d / %d", a, w, ann, wd)
}

func errIs(err error, id string) bool {
	var e *i18n.Error
	return errors.As(err, &e) && e.Msg.ID == id
}

func TestInjectStartStop(t *testing.T) {
	e, p, c := injectEnv(t)
	c.IPv4.Method, c.IPv6.Method = "internet", "internet"
	c.Attrs.Communities = "65001:100 no-export"
	c.Attrs.LargeCommunities = "65001:1:2 65001:3:4"
	c.Attrs.ASPath = "65001 65010"
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	s := waitState(t, e, InjAdvertised)
	if s.Total != 40000 || s.Advertised != 40000 || len(s.Sessions) != 2 || s.UpdateDoneMs == nil || s.ASPath != "65001 65001 65010" {
		t.Errorf("status %+v", s)
	}
	for _, ss := range s.Sessions {
		if ss.State != "established" || ss.Advertised != 20000 {
			t.Errorf("session %+v", ss)
		}
	}
	waitPeer(t, p, 40000, 0)
	for _, typ := range []byte{8, 32} {
		if !p.attrTypes[typ] {
			t.Errorf("attribute %d not received", typ)
		}
	}

	// Port A has one user at a time.
	if _, err := e.Start(config.DefaultTest(), nil); !errors.Is(err, ErrInjectRunning) {
		t.Errorf("test start during injection: %v", err)
	}
	if err := e.InjectStart(c, nil); !errors.Is(err, ErrInjectBusy) {
		t.Errorf("second injection: %v", err)
	}

	if err := e.InjectStop(); err != nil {
		t.Fatal(err)
	}
	e.InjectWait()
	s = e.InjectStatus()
	if s.State != InjStopped || s.Error != "" {
		t.Errorf("after stop: %+v", s)
	}
	waitPeer(t, p, 40000, 40000)
	if _, _, n := p.counts(); len(n) != 2 || n[0] != bgp.ErrCease {
		t.Errorf("notification %x", n)
	}
	if err := e.InjectStop(); !errors.Is(err, ErrInjectNotRunning) {
		t.Errorf("stop when stopped: %v", err)
	}
}

func TestInjectStopClose(t *testing.T) {
	e, p, c := injectEnv(t)
	c.Family, c.Stop = config.FamilyIPv4, config.StopClose
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	waitState(t, e, InjAdvertised)
	e.InjectStop()
	e.InjectWait()
	waitPeer(t, p, 20000, 0)
}

func TestInjectCombined(t *testing.T) {
	e, p, c := injectEnv(t)
	c.BGP.Combined = true
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	s := waitState(t, e, InjAdvertised)
	if len(s.Sessions) != 1 || s.Sessions[0].Routes != 40000 {
		t.Errorf("sessions %+v", s.Sessions)
	}
	waitPeer(t, p, 40000, 0)
	e.InjectStop()
	e.InjectWait()
	waitPeer(t, p, 40000, 40000)
}

// TestInjectSessionDown: when the DUT drops the sessions, the injection
// stops with the reason shown.
func TestInjectSessionDown(t *testing.T) {
	e, p, c := injectEnv(t)
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	waitState(t, e, InjAdvertised)
	p.dropAll()
	e.InjectWait()
	s := e.InjectStatus()
	if s.State != InjStopped || s.ErrorMsg == nil || s.ErrorMsg.ID != "err.inject.session_down" {
		t.Errorf("status %+v", s)
	}
}

func TestInjectRefusedDuringTest(t *testing.T) {
	e, _, c := injectEnv(t)
	e.prog.State = Measuring
	if err := e.InjectStart(c, nil); !errors.Is(err, ErrTestRunning) {
		t.Errorf("err %v", err)
	}
}

func TestInjectSettingsError(t *testing.T) {
	e, _, c := injectEnv(t)
	fp := &fakePorts{a: &netcfg.Port{Port: "a", Ifname: "lo", V4: netip.MustParsePrefix("127.0.0.1/8")}} // no IPv6
	e.SetPorts(fp)
	err := e.InjectStart(c, nil)
	if !errIs(err, "err.config.need_port") || fp.acquired != 1 {
		t.Fatalf("err %v", err)
	}
	if s := e.InjectStatus(); s.State != InjStopped || s.ErrorMsg == nil || s.ErrorMsg.ID != "err.config.need_port" {
		t.Errorf("status %+v", s)
	}
	// ports held by another process
	e.SetPorts(&fakePorts{a: fp.a, err: netcfg.ErrBusy})
	if err := e.InjectStart(c, nil); !errIs(err, "err.ports.busy") {
		t.Errorf("busy: %v", err)
	}
}

func TestInjectEstablishTimeout(t *testing.T) {
	e, _, c := injectEnv(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0") // accepts but never answers OPEN
	defer ln.Close()
	e.injHooks.peerPort = ln.Addr().(*net.TCPAddr).Port
	e.injHooks.establishTimeout = 500 * time.Millisecond
	c.Family = config.FamilyIPv4
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	e.InjectWait()
	if s := e.InjectStatus(); s.ErrorMsg == nil || s.ErrorMsg.ID != "err.engine.establish_timeout" {
		t.Errorf("status %+v", s)
	}
}

func TestInjectStopWhileWaiting(t *testing.T) {
	e, _, c := injectEnv(t)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	e.injHooks.peerPort = ln.Addr().(*net.TCPAddr).Port
	c.Family = config.FamilyIPv4
	if err := e.InjectStart(c, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	e.InjectStop()
	e.InjectWait()
	if s := e.InjectStatus(); s.State != InjStopped || s.Error != "" {
		t.Errorf("status %+v", s)
	}
}
