package netcfg

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

func pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

func addr(s string, perm bool) Addr { return Addr{Prefix: pfx(s), Permanent: perm} }

// baseSnap: eno1 (management, default route), eno2 (Web UI network),
// rvA / rvB (ports), lo.
func baseSnap() *Snapshot {
	return &Snapshot{
		Links: []Link{
			{Index: 1, Name: "lo", Up: true, Loopback: true, Addrs: []Addr{addr("127.0.0.1/8", true), addr("::1/128", true)}},
			{Index: 2, Name: "eno1", Up: true, Addrs: []Addr{addr("192.168.10.7/24", true), addr("fe80::1/64", true)}},
			{Index: 3, Name: "eno2", Up: true, Addrs: []Addr{addr("10.51.4.17/24", true)}},
			{Index: 4, Name: "rvA", Up: true, Addrs: []Addr{addr("fe80::a/64", true)}},
			{Index: 5, Name: "rvB", Up: true, Addrs: []Addr{addr("fe80::b/64", true)}},
		},
		DefaultRoutes: []Route{{OIFs: []int{2}, Proto: 4, Table: 254}},
	}
}

func TestParse(t *testing.T) {
	ok := []PortSettings{
		{},
		{VLAN: 100, IPv4: "192.0.2.1/30", IPv6: "2001:db8:a::1/64"},
		{IPv4: "192.0.2.0/31"}, // /31: both addresses usable
		{IPv4: "192.0.2.1/32"},
		{VLAN: 4094},
	}
	for _, s := range ok {
		if _, err := s.Parse("a", "rvA"); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := map[string]PortSettings{
		"err.ports.vlan_range":     {VLAN: 4095},
		"err.ports.addr_format":    {IPv4: "192.0.2.1"},
		"err.ports.addr_family":    {IPv4: "2001:db8::1/64"},
		"err.ports.addr_len":       {IPv4: "192.0.2.1/0"},
		"err.ports.addr_kind":      {IPv4: "127.0.0.2/8"},
		"err.ports.addr_network":   {IPv4: "192.0.2.0/30"},
		"err.ports.addr_broadcast": {IPv4: "192.0.2.3/30"},
	}
	for id, s := range bad {
		if _, err := s.Parse("a", "rvA"); i18n.ID(err) != id {
			t.Errorf("%+v: got %v, want %s", s, err, id)
		}
	}
	for _, s := range []string{"224.0.0.1/24", "169.254.1.1/16", "0.0.0.0/8"} {
		if _, err := (PortSettings{IPv4: s}).Parse("a", "rvA"); i18n.ID(err) != "err.ports.addr_kind" {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"fe80::1/64", "ff02::1/64", "::1/128", "::/64"} {
		if _, err := (PortSettings{IPv6: s}).Parse("a", "rvA"); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
	if _, err := (PortSettings{IPv6: "2001:db8:a::/64"}).Parse("a", "rvA"); i18n.ID(err) != "err.ports.addr_network" {
		t.Errorf("subnet-router anycast: %v", err)
	}
	if _, err := (PortSettings{VLAN: 100}).Parse("a", "enp59s0f0abcdef"); i18n.ID(err) != "err.ports.vlan_name_long" {
		t.Errorf("long VLAN name: %v", err)
	}
}

func TestSafety(t *testing.T) {
	f := &File{}
	if _, err := Safety(baseSnap(), "rvA", "rvB", []netip.Addr{netip.MustParseAddr("10.51.4.17")}, f); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		id     string
		a, b   string
		modify func(s *Snapshot)
	}{
		{"err.engine.same_port", "rvA", "rvA", nil},
		{"err.ports.unsafe_default_route", "eno1", "rvB", nil},
		{"err.ports.unsafe_listen", "eno2", "rvB", nil},
		{"err.ports.unsafe_loopback", "lo", "rvB", nil},
		{"err.ports.unsafe_member", "rvA", "rvB", func(s *Snapshot) {
			s.Links = append(s.Links, Link{Index: 9, Name: "br0", Kind: "bridge"})
			s.Link("rvA").Master = 9
		}},
		{"err.ports.unsafe_foreign_vlan", "rvA", "rvB", func(s *Snapshot) {
			s.Links = append(s.Links, Link{Index: 9, Name: "rvA.7", Kind: "vlan", VLAN: 7, Parent: 4})
		}},
		{"err.ports.unsafe_default_route", "rvA", "rvB", func(s *Snapshot) { // multipath
			s.DefaultRoutes = append(s.DefaultRoutes, Route{OIFs: []int{2, 5}, Proto: 3})
		}},
	}
	for _, c := range cases {
		s := baseSnap()
		if c.modify != nil {
			c.modify(s)
		}
		_, err := Safety(s, c.a, c.b, []netip.Addr{netip.MustParseAddr("10.51.4.17")}, f)
		if i18n.ID(err) != c.id {
			t.Errorf("%s/%s: got %v, want %s", c.a, c.b, err, c.id)
		}
	}
	// a VLAN created by RouteVolley is fine; an RA default route only warns
	s := baseSnap()
	s.Links = append(s.Links, Link{Index: 9, Name: "rvA.7", Kind: "vlan", VLAN: 7, Parent: 4})
	s.DefaultRoutes = append(s.DefaultRoutes, Route{V6: true, OIFs: []int{9}, Proto: rtprotRA})
	f.Created = []CreatedVLAN{{Name: "rvA.7", Parent: "rvA", VLAN: 7}}
	w, err := Safety(s, "rvA", "rvB", nil, f)
	if err != nil || len(w) != 1 || w[0].ID != "warn.ports.ra_default" {
		t.Errorf("RA default: %v %v", w, err)
	}
	// a missing interface is left to applying
	if _, err := Safety(baseSnap(), "nope", "rvB", nil, &File{}); err != nil {
		t.Error(err)
	}
}

func mustPort(t *testing.T, port, ifname string, s PortSettings) *Port {
	t.Helper()
	p, err := s.Parse(port, ifname)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidate(t *testing.T) {
	f := &File{}
	a := mustPort(t, "a", "rvA", PortSettings{IPv4: "192.0.2.1/30", IPv6: "2001:db8:a::1/64"})
	b := mustPort(t, "b", "rvB", PortSettings{VLAN: 20, IPv4: "198.51.100.1/30", IPv6: "2001:db8:b::1/64"})
	if err := Validate(baseSnap(), a, b, f); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		id     string
		a, b   PortSettings
		modify func(s *Snapshot)
	}{
		{"err.ports.overlap_ab", PortSettings{IPv4: "192.0.2.1/24"}, PortSettings{IPv4: "192.0.2.9/30"}, nil},
		{"err.ports.overlap_ab", PortSettings{IPv6: "2001:db8::1/32"}, PortSettings{IPv6: "2001:db8:b::1/64"}, nil},
		{"err.ports.overlap_other", PortSettings{IPv4: "10.51.4.100/24"}, PortSettings{}, nil},
		{"err.ports.overlap_other", PortSettings{IPv4: "10.0.0.1/8"}, PortSettings{}, nil}, // contains eno2's subnet
		{"err.ports.no_interface", PortSettings{}, PortSettings{}, func(s *Snapshot) { s.Links = s.Links[:4] }},
		{"err.ports.vlan_name_taken", PortSettings{VLAN: 7}, PortSettings{}, func(s *Snapshot) {
			s.Links = append(s.Links, Link{Index: 9, Name: "rvA.7", Kind: "dummy"})
		}},
	}
	for i, c := range cases {
		s := baseSnap()
		if c.modify != nil {
			c.modify(s)
		}
		err := Validate(s, mustPort(t, "a", "rvA", c.a), mustPort(t, "b", "rvB", c.b), f)
		if i18n.ID(err) != c.id {
			t.Errorf("case %d: got %v, want %s", i, err, c.id)
		}
	}
	// the addresses the ports have now do not count as other interfaces
	s := baseSnap()
	s.Link("rvA").Addrs = append(s.Link("rvA").Addrs, addr("192.0.2.1/30", true))
	if err := Validate(s, a, b, f); err != nil {
		t.Error(err)
	}
}

func kinds(ops []Op) []OpKind {
	var k []OpKind
	for _, o := range ops {
		k = append(k, o.Kind)
	}
	return k
}

func TestPlan(t *testing.T) {
	s := baseSnap()
	rvA := s.Link("rvA")
	rvA.Addrs = append(rvA.Addrs, addr("192.0.2.1/30", true), addr("2001:db8:a::1/64", true), addr("2001:db8:a:0:1:2:3:4/64", false))
	f := &File{}
	p := mustPort(t, "a", "rvA", PortSettings{IPv4: "192.0.2.1/30", IPv6: "2001:db8:a::1/64"})
	ops := Plan(s, p, f)
	// the SLAAC address goes; link-local and wanted addresses stay
	if !slices.Equal(kinds(ops), []OpKind{OpSysctl, OpDelAddr}) || ops[1].Prefix != pfx("2001:db8:a:0:1:2:3:4/64") {
		t.Fatalf("%+v", ops)
	}
	// already matching: nothing but sysctl
	rvA.Addrs = rvA.Addrs[:3]
	if Changes(Plan(s, p, f)) {
		t.Error("changes on a matching port")
	}
	// move to VLAN 100: create it, clear the physical interface, address the VLAN
	p = mustPort(t, "a", "rvA", PortSettings{VLAN: 100, IPv4: "192.0.2.5/30"})
	ops = Plan(s, p, f)
	want := []Op{
		{Kind: OpAddVLAN, Ifname: "rvA.100", Parent: "rvA", VLAN: 100},
		{Kind: OpSysctl, Ifname: "rvA"},
		{Kind: OpSysctl, Ifname: "rvA.100"},
		{Kind: OpUp, Ifname: "rvA.100"},
		{Kind: OpDelAddr, Ifname: "rvA", Prefix: pfx("192.0.2.1/30")},
		{Kind: OpDelAddr, Ifname: "rvA", Prefix: pfx("2001:db8:a::1/64")},
		{Kind: OpAddAddr, Ifname: "rvA.100", Prefix: pfx("192.0.2.5/30")},
	}
	if !slices.Equal(ops, want) {
		t.Fatalf("got %+v\nwant %+v", ops, want)
	}
	// VLAN 100 -> 200 removes only the VLAN RouteVolley created
	s = baseSnap()
	s.Links = append(s.Links,
		Link{Index: 10, Name: "rvA.100", Kind: "vlan", VLAN: 100, Parent: 4, Up: true, Addrs: []Addr{addr("192.0.2.5/30", true)}},
	)
	f = &File{Created: []CreatedVLAN{{Name: "rvA.100", Parent: "rvA", VLAN: 100}}}
	p = mustPort(t, "a", "rvA", PortSettings{VLAN: 200, IPv4: "192.0.2.5/30"})
	ops = Plan(s, p, f)
	if ops[0] != (Op{Kind: OpDelVLAN, Ifname: "rvA.100", Parent: "rvA", VLAN: 100}) || ops[1].Kind != OpAddVLAN || ops[1].Ifname != "rvA.200" {
		t.Fatalf("%+v", ops)
	}
	// back to untagged
	p = mustPort(t, "a", "rvA", PortSettings{IPv4: "192.0.2.5/30"})
	ops = Plan(s, p, f)
	if ops[0].Kind != OpDelVLAN || ops[len(ops)-1] != (Op{Kind: OpAddAddr, Ifname: "rvA", Prefix: pfx("192.0.2.5/30")}) {
		t.Fatalf("%+v", ops)
	}
	// a down physical interface is set up
	s.Link("rvA").Up = false
	if !slices.Contains(kinds(Plan(s, p, f)), OpUp) {
		t.Error("no OpUp")
	}
}

func TestInitial(t *testing.T) {
	s := baseSnap()
	s.Link("rvA").Addrs = append(s.Link("rvA").Addrs,
		addr("2001:db8:a:0:aa:bb:cc:dd/64", false), // SLAAC, listed first
		addr("192.0.2.1/30", true),
		addr("2001:db8:a::1/64", true),
	)
	s.Link("rvB").Addrs = append(s.Link("rvB").Addrs, addr("198.51.100.1/30", true), addr("198.51.100.5/30", true))
	f, w := Initial(s, "rvA", "rvB")
	if f.A != (PortSettings{IPv4: "192.0.2.1/30", IPv6: "2001:db8:a::1/64"}) || f.B != (PortSettings{IPv4: "198.51.100.1/30"}) {
		t.Fatalf("%+v", f)
	}
	if len(w) != 2 || w[0].Args["addrs"] != "2001:db8:a:0:aa:bb:cc:dd/64" || w[1].Args["addrs"] != "198.51.100.5/30" {
		t.Errorf("%+v", w)
	}
	// nothing configured, nothing warned
	if f, w := Initial(baseSnap(), "rvA", "rvB"); f.A != (PortSettings{}) || len(w) != 0 {
		t.Errorf("%+v %v", f, w)
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	st := NewStore(dir)
	if _, exists, err := st.Load(); exists || err != nil {
		t.Fatal(exists, err)
	}
	l, err := st.lockExclusive()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.lockExclusive(); !errors.Is(err, ErrBusy) {
		t.Errorf("second lock: %v", err)
	}
	f := &File{A: PortSettings{VLAN: 10, IPv4: "192.0.2.1/30"}, Created: []CreatedVLAN{{Name: "rvA.10", Parent: "rvA", VLAN: 10}}}
	if err := st.save(f); err != nil {
		t.Fatal(err)
	}
	l.Release()
	fi, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	g, exists, err := st.Load()
	if err != nil || !exists || g.A != f.A || !slices.Equal(g.Created, f.Created) {
		t.Fatalf("%+v %v", g, err)
	}
	os.WriteFile(filepath.Join(dir, FileName), []byte(`{"a":{"vlan":1},"x":1}`), 0o600)
	if _, _, err := st.Load(); i18n.ID(err) != "err.ports.read" {
		t.Errorf("unknown key: %v", err)
	}
}

// fakeKernel applies operations to a snapshot.
type fakeKernel struct {
	s    *Snapshot
	ops  []Op
	fail OpKind
}

func (k *fakeKernel) snapshot() (*Snapshot, error) {
	c := &Snapshot{DefaultRoutes: k.s.DefaultRoutes}
	for _, l := range k.s.Links {
		l.Addrs = slices.Clone(l.Addrs)
		c.Links = append(c.Links, l)
	}
	return c, nil
}

func (k *fakeKernel) networkd(int) bool { return false }

func (k *fakeKernel) exec(op Op) ([]i18n.Message, error) {
	if op.Kind == OpSysctl {
		return nil, nil
	}
	if op.Kind == k.fail {
		return nil, errors.New("injected failure")
	}
	k.ops = append(k.ops, op)
	switch op.Kind {
	case OpAddVLAN:
		k.s.Links = append(k.s.Links, Link{Index: 100 + len(k.s.Links), Name: op.Ifname, Kind: "vlan", VLAN: op.VLAN, Parent: k.s.Link(op.Parent).Index})
	case OpDelVLAN:
		k.s.Links = slices.DeleteFunc(k.s.Links, func(l Link) bool { return l.Name == op.Ifname })
	case OpUp:
		k.s.Link(op.Ifname).Up = true
	case OpAddAddr:
		l := k.s.Link(op.Ifname)
		l.Addrs = append(l.Addrs, Addr{Prefix: op.Prefix, Permanent: true})
	case OpDelAddr:
		l := k.s.Link(op.Ifname)
		l.Addrs = slices.DeleteFunc(l.Addrs, func(a Addr) bool { return a.Prefix == op.Prefix })
	}
	return []i18n.Message{i18n.M("ev.ports.link_up", "ifname", op.Ifname)}, nil
}

func newManager(t *testing.T) (*Manager, *fakeKernel) {
	k := &fakeKernel{s: baseSnap(), fail: -1}
	m := NewManager(t.TempDir(), "rvA", "rvB", "10.51.4.17:8443")
	m.k = k
	return m, k
}

func TestManager(t *testing.T) {
	m, k := newManager(t)
	k.s.Link("rvA").Addrs = append(k.s.Link("rvA").Addrs, addr("192.0.2.1/30", true))
	// first start: the current address becomes the setting, nothing changes
	ch, w, err := m.Startup()
	if err != nil || len(ch) != 0 || len(k.ops) != 0 || len(w) != 1 || w[0].ID != "warn.ports.initial" {
		t.Fatalf("%v %v %v %v", ch, w, err, k.ops)
	}
	a, _, _, err := m.Ports()
	if err != nil || a.V4 != pfx("192.0.2.1/30") {
		t.Fatalf("%+v %v", a, err)
	}
	// set VLAN 100 on port A
	if _, err := m.Set("a", PortSettings{VLAN: 100, IPv4: "192.0.2.1/30", IPv6: "2001:db8:a::1/64"}); err != nil {
		t.Fatal(err)
	}
	if !k.s.HasAddr("rvA.100", pfx("192.0.2.1/30")) || k.s.HasAddr("rvA", pfx("192.0.2.1/30")) {
		t.Fatalf("%+v", k.s.Links)
	}
	_, _, f, _ := m.Ports()
	if len(f.Created) != 1 || f.Created[0].Name != "rvA.100" {
		t.Fatalf("%+v", f.Created)
	}
	// rejected settings are not stored
	if _, err := m.Set("b", PortSettings{IPv4: "192.0.2.2/30"}); i18n.ID(err) != "err.ports.overlap_ab" {
		t.Fatal(err)
	}
	if _, err := m.Set("c", PortSettings{}); i18n.ID(err) != "err.ports.port" {
		t.Fatal(err)
	}
	if _, _, f, _ := m.Ports(); f.B != (PortSettings{}) {
		t.Fatalf("%+v", f.B)
	}
	// a test holds the ports: no change until released
	lease, a, _, ch, err := m.Acquire()
	if err != nil || len(ch) != 0 || a.L3Ifname() != "rvA.100" {
		t.Fatal(err, ch, a)
	}
	if _, err := m.Set("b", PortSettings{IPv4: "198.51.100.1/30"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("set while held: %v", err)
	}
	lease.Release()
	// untagged again: the VLAN goes and is forgotten
	k.ops = nil
	if _, err := m.Set("a", PortSettings{IPv4: "192.0.2.1/30"}); err != nil {
		t.Fatal(err)
	}
	if k.s.Link("rvA.100") != nil || !k.s.HasAddr("rvA", pfx("192.0.2.1/30")) {
		t.Fatalf("%+v", k.s.Links)
	}
	if _, _, f, _ := m.Ports(); len(f.Created) != 0 {
		t.Fatalf("%+v", f.Created)
	}
	// a manual change is undone by the next acquire (re-apply)
	k.s.Link("rvA").Addrs = append(k.s.Link("rvA").Addrs, addr("192.0.2.9/29", true))
	lease, _, _, ch, err = m.Acquire()
	if err != nil || len(ch) != 1 || k.s.HasAddr("rvA", pfx("192.0.2.9/29")) {
		t.Fatal(err, ch)
	}
	lease.Release()
	// a failed VLAN creation is not recorded; the settings stay stored
	k.fail = OpAddVLAN
	if _, err := m.Set("b", PortSettings{VLAN: 30, IPv4: "198.51.100.1/30"}); i18n.ID(err) != "err.ports.apply" {
		t.Fatal(err)
	}
	if _, _, f, _ := m.Ports(); len(f.Created) != 0 || f.B.VLAN != 30 {
		t.Fatalf("%+v", f)
	}
	st := m.Status()
	if len(st.Ports) != 2 || len(st.Ports[1].Diff) == 0 || st.Ports[1].Diff[0].ID != "ui.ports.diff.no_vlan" {
		t.Fatalf("%+v", st)
	}
	// start-up apply failure is a warning, not an error
	_, w, err = m.Startup()
	if err != nil || !slices.ContainsFunc(w, func(m i18n.Message) bool { return m.ID == "warn.ports.startup_apply" }) {
		t.Fatal(w, err)
	}
	// a port with a default route stops the start
	k.s.DefaultRoutes = append(k.s.DefaultRoutes, Route{OIFs: []int{5}})
	if _, _, err := m.Startup(); i18n.ID(err) != "err.ports.unsafe_default_route" {
		t.Fatal(err)
	}
}

// A refused port must not leave its addresses in ports.json: they would be
// taken for the settings of the right interface after the configuration is
// corrected.
func TestInitSafety(t *testing.T) {
	m, k := newManager(t)
	k.s.Link("rvA").Addrs = append(k.s.Link("rvA").Addrs, addr("192.0.2.1/30", true))
	routes := k.s.DefaultRoutes
	k.s.DefaultRoutes = append(slices.Clone(routes), Route{OIFs: []int{k.s.Link("rvA").Index}})
	if _, err := m.Init(); i18n.ID(err) != "err.ports.unsafe_default_route" {
		t.Fatal(err)
	}
	if _, exists, err := m.store.Load(); exists || err != nil {
		t.Fatalf("ports.json after a refusal: exists=%v err=%v", exists, err)
	}
	// without the default route the current address becomes the setting
	k.s.DefaultRoutes = routes
	w, err := m.Init()
	if err != nil || len(w) != 1 || w[0].ID != "warn.ports.initial" {
		t.Fatal(w, err)
	}
	f, exists, err := m.store.Load()
	if err != nil || !exists || f.A.IPv4 != "192.0.2.1/30" || len(k.ops) != 0 {
		t.Fatalf("%+v %v %v %v", f, exists, err, k.ops)
	}
}
