package netcfg

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Safety checks that ports A and B can be managed by RouteVolley. It refuses
// (error) a port that has a default route, holds the Web UI listen address,
// is a loopback interface, belongs to a bond or a bridge, or is the parent of
// a VLAN subinterface that RouteVolley did not create. A missing interface is
// not an error here (applying reports it). Default routes learned from IPv6
// router advertisements are only warned about: they come from the DUT, not
// from the management network.
func Safety(snap *Snapshot, ifA, ifB string, listen []netip.Addr, f *File) (warns []i18n.Message, err error) {
	if ifA == ifB {
		return nil, i18n.New("err.engine.same_port")
	}
	for _, pt := range []struct{ port, ifname string }{{"a", ifA}, {"b", ifB}} {
		l := snap.Link(pt.ifname)
		if l == nil {
			continue
		}
		label := PortLabel(pt.port)
		if l.Loopback {
			return nil, i18n.New("err.ports.unsafe_loopback", "port", label, "ifname", l.Name)
		}
		if l.Master != 0 {
			m := snap.LinkByIndex(l.Master)
			name, kind := "?", "?"
			if m != nil {
				name, kind = m.Name, m.Kind
			}
			return nil, i18n.New("err.ports.unsafe_member", "port", label, "ifname", l.Name, "master", name, "kind", kind)
		}
		links := []*Link{l}
		for _, c := range snap.children(l) {
			if !f.isCreated(c.Name, l.Name) {
				return nil, i18n.New("err.ports.unsafe_foreign_vlan", "port", label, "ifname", l.Name, "vlan", c.Name)
			}
			links = append(links, c)
		}
		for _, r := range snap.DefaultRoutes {
			for _, c := range links {
				if !slices.Contains(r.OIFs, c.Index) {
					continue
				}
				fam := "IPv4"
				if r.V6 {
					fam = "IPv6"
				}
				if r.V6 && r.Proto == rtprotRA {
					warns = append(warns, i18n.M("warn.ports.ra_default", "port", label, "ifname", c.Name))
					continue
				}
				return nil, i18n.New("err.ports.unsafe_default_route", "port", label, "ifname", c.Name, "family", fam)
			}
		}
		for _, c := range links {
			for _, a := range c.Addrs {
				if slices.Contains(listen, a.Prefix.Addr()) {
					return nil, i18n.New("err.ports.unsafe_listen", "port", label, "ifname", c.Name, "addr", a.Prefix.Addr().String())
				}
			}
		}
	}
	return warns, nil
}

// Validate checks the settings of both ports against each other and the
// kernel state: the physical interfaces must exist, the subnets must not
// overlap between A and B or with any other interface, and the VLAN
// subinterface name must not be taken by an interface RouteVolley did not
// create.
func Validate(snap *Snapshot, a, b *Port, f *File) error {
	if err := validatePair(a, b); err != nil {
		return err
	}
	own := map[int]bool{}
	for _, p := range []*Port{a, b} {
		l := snap.Link(p.Ifname)
		if l == nil {
			continue
		}
		own[l.Index] = true
		for _, c := range snap.children(l) {
			own[c.Index] = true
		}
	}
	for _, p := range []*Port{a, b} {
		label := PortLabel(p.Port)
		phys := snap.Link(p.Ifname)
		if phys == nil {
			return i18n.New("err.ports.no_interface", "port", label, "ifname", p.Ifname)
		}
		if p.VLAN > 0 {
			name := p.L3Ifname()
			if l := snap.Link(name); l != nil {
				ours := f.isCreated(name, p.Ifname) && l.Kind == "vlan" && l.Parent == phys.Index && l.VLAN == p.VLAN
				if !ours {
					return i18n.New("err.ports.vlan_name_taken", "port", label, "name", name)
				}
			}
		}
		for _, mine := range []netip.Prefix{p.V4, p.V6} {
			if !mine.IsValid() {
				continue
			}
			for _, l := range snap.Links {
				if own[l.Index] {
					continue
				}
				for _, x := range l.Addrs {
					if x.LinkLocal() || x.Prefix.Addr().IsLoopback() {
						continue
					}
					if subnetsOverlap(mine, x.Prefix) {
						return i18n.New("err.ports.overlap_other", "port", label, "addr", mine.String(), "ifname", l.Name, "other", x.Prefix.String())
					}
				}
			}
		}
	}
	return nil
}

// validatePair checks that the subnets of ports A and B do not overlap.
func validatePair(a, b *Port) error {
	for _, fam := range []bool{false, true} {
		if subnetsOverlap(a.Prefix(fam), b.Prefix(fam)) {
			return i18n.New("err.ports.overlap_ab", "a", a.Prefix(fam).String(), "b", b.Prefix(fam).String())
		}
	}
	return nil
}

// OpKind is the kind of one change to the kernel.
type OpKind int

// Changes, in the order they are applied.
const (
	OpDelVLAN OpKind = iota
	OpAddVLAN
	OpSysctl // IPv6 autoconfiguration off
	OpUp
	OpDelAddr
	OpAddAddr
)

// Op is one change to the kernel.
type Op struct {
	Kind   OpKind
	Ifname string
	Parent string // OpAddVLAN / OpDelVLAN: physical interface
	VLAN   int
	Prefix netip.Prefix
}

// Plan returns the changes that make the kernel match the settings of one
// port: VLAN subinterfaces created by RouteVolley other than the wanted one
// are deleted, the wanted one is created, IPv6 autoconfiguration is turned
// off, the links are set up, and every address except IPv6 link-local ones
// is replaced (the physical interface keeps no address when a VLAN is used).
// It changes nothing when the kernel already matches, except OpSysctl, which
// the executor skips when the value is already set.
func Plan(snap *Snapshot, p *Port, f *File) []Op {
	var ops []Op
	phys := snap.Link(p.Ifname)
	if phys == nil {
		return nil
	}
	target := p.L3Ifname()
	for _, c := range snap.children(phys) {
		if (p.VLAN == 0 || c.Name != target) && f.isCreated(c.Name, phys.Name) {
			ops = append(ops, Op{Kind: OpDelVLAN, Ifname: c.Name, Parent: phys.Name, VLAN: c.VLAN})
		}
	}
	tl := phys
	if p.VLAN > 0 {
		tl = snap.Link(target)
		if tl == nil {
			ops = append(ops, Op{Kind: OpAddVLAN, Ifname: target, Parent: phys.Name, VLAN: p.VLAN})
		}
	}
	ifs := []string{phys.Name}
	if p.VLAN > 0 {
		ifs = append(ifs, target)
	}
	for _, n := range ifs {
		ops = append(ops, Op{Kind: OpSysctl, Ifname: n})
	}
	if !phys.Up {
		ops = append(ops, Op{Kind: OpUp, Ifname: phys.Name})
	}
	if p.VLAN > 0 && (tl == nil || !tl.Up) {
		ops = append(ops, Op{Kind: OpUp, Ifname: target})
	}
	want := []netip.Prefix{}
	for _, x := range []netip.Prefix{p.V4, p.V6} {
		if x.IsValid() {
			want = append(want, x)
		}
	}
	// delete before adding: removing a primary IPv4 address also removes
	// the secondaries of its subnet
	if p.VLAN > 0 {
		for _, a := range phys.Addrs {
			if !a.LinkLocal() {
				ops = append(ops, Op{Kind: OpDelAddr, Ifname: phys.Name, Prefix: a.Prefix})
			}
		}
	}
	var have []Addr
	if tl != nil {
		have = tl.Addrs
	}
	for _, a := range have {
		if !a.LinkLocal() && !slices.Contains(want, a.Prefix) {
			ops = append(ops, Op{Kind: OpDelAddr, Ifname: target, Prefix: a.Prefix})
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(have, func(a Addr) bool { return a.Prefix == w }) {
			ops = append(ops, Op{Kind: OpAddAddr, Ifname: target, Prefix: w})
		}
	}
	return ops
}

// Changes reports whether ops change anything apart from the sysctl
// settings (which are rewritten only when they differ).
func Changes(ops []Op) bool {
	return slices.ContainsFunc(ops, func(o Op) bool { return o.Kind != OpSysctl })
}

// Initial builds the settings of a first start (no ports.json) from the
// addresses the ports have now, so that nothing changes on migration.
// Permanent addresses are preferred over learned ones; when several remain,
// the first is taken and a warning lists the addresses the next apply
// removes. No VLAN is set.
func Initial(snap *Snapshot, ifA, ifB string) (File, []i18n.Message) {
	var f File
	var warns []i18n.Message
	for _, pt := range []struct{ port, ifname string }{{"a", ifA}, {"b", ifB}} {
		l := snap.Link(pt.ifname)
		if l == nil {
			continue
		}
		var s PortSettings
		var dropped []string
		for _, v6 := range []bool{false, true} {
			var cand []Addr
			for _, a := range l.Addrs {
				if a.Prefix.Addr().Is6() != v6 || a.LinkLocal() {
					continue
				}
				if _, err := parseAddr(a.Prefix.String(), v6); err != nil {
					dropped = append(dropped, a.Prefix.String())
					continue
				}
				cand = append(cand, a)
			}
			if len(cand) == 0 {
				continue
			}
			// stable: permanent first, kernel order within each group
			slices.SortStableFunc(cand, func(x, y Addr) int {
				switch {
				case x.Permanent == y.Permanent:
					return 0
				case x.Permanent:
					return -1
				}
				return 1
			})
			if v6 {
				s.IPv6 = cand[0].Prefix.String()
			} else {
				s.IPv4 = cand[0].Prefix.String()
			}
			for _, a := range cand[1:] {
				dropped = append(dropped, a.Prefix.String())
			}
		}
		f.Set(pt.port, s)
		if len(dropped) > 0 {
			warns = append(warns, i18n.M("warn.ports.initial_extra", "port", PortLabel(pt.port), "ifname", l.Name, "addrs", strings.Join(dropped, ", ")))
		}
	}
	return f, warns
}

// Diff lists where the kernel differs from the settings of one port, for
// the Web UI and `routevolley port show`.
func Diff(snap *Snapshot, p *Port, f *File) []i18n.Message {
	var out []i18n.Message
	label := PortLabel(p.Port)
	phys := snap.Link(p.Ifname)
	if phys == nil {
		return []i18n.Message{i18n.M("ui.ports.diff.no_interface", "port", label, "ifname", p.Ifname)}
	}
	for _, op := range Plan(snap, p, f) {
		switch op.Kind {
		case OpDelVLAN:
			out = append(out, i18n.M("ui.ports.diff.extra_vlan", "ifname", op.Ifname))
		case OpAddVLAN:
			out = append(out, i18n.M("ui.ports.diff.no_vlan", "ifname", op.Ifname))
		case OpUp:
			out = append(out, i18n.M("ui.ports.diff.down", "ifname", op.Ifname))
		case OpDelAddr:
			out = append(out, i18n.M("ui.ports.diff.extra_addr", "ifname", op.Ifname, "addr", op.Prefix.String()))
		case OpAddAddr:
			out = append(out, i18n.M("ui.ports.diff.no_addr", "ifname", op.Ifname, "addr", op.Prefix.String()))
		}
	}
	for _, c := range snap.children(phys) {
		if !f.isCreated(c.Name, phys.Name) {
			out = append(out, i18n.M("ui.ports.diff.foreign_vlan", "ifname", c.Name))
		}
	}
	return out
}
