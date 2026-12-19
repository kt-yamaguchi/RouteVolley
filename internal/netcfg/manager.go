package netcfg

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// ErrUnsupported is returned on systems where the ports cannot be configured
// (RouteVolley configures them on Linux only).
var ErrUnsupported = i18n.New("err.ports.unsupported")

// kernel reads and changes the network configuration (rtnetlink on Linux).
type kernel interface {
	snapshot() (*Snapshot, error)
	// exec applies one change and returns what it did (nothing when an
	// OpSysctl value was already set).
	exec(op Op) ([]i18n.Message, error)
	networkd(index int) bool
}

// Manager applies the port settings of one data directory to ports A and B.
type Manager struct {
	store    *Store
	ifA, ifB string
	listen   []netip.Addr
	k        kernel

	mu       sync.Mutex
	warnings []i18n.Message // from the start (apply failures, RA default routes)
}

// NewManager returns the manager of the ports of a system configuration.
// listen is the Web UI listen address (host:port), whose address must not be
// on ports A and B.
func NewManager(dataDir, ifA, ifB, listen string) *Manager {
	return &Manager{store: NewStore(dataDir), ifA: ifA, ifB: ifB, listen: listenAddrs(listen), k: sysKernel}
}

// Store returns the settings store.
func (m *Manager) Store() *Store { return m.store }

// Ifname returns the physical interface of port "a" or "b".
func (m *Manager) Ifname(port string) string {
	if port == "b" {
		return m.ifB
	}
	return m.ifA
}

func listenAddrs(listen string) []netip.Addr {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.IsUnspecified() {
			return nil
		}
		return []netip.Addr{a.Unmap()}
	}
	ips, _ := net.LookupIP(host)
	var out []netip.Addr
	for _, ip := range ips {
		if a, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// Ports returns the parsed settings of both ports from ports.json.
func (m *Manager) Ports() (a, b *Port, f *File, err error) {
	f, _, err = m.store.Load()
	if err != nil {
		return nil, nil, nil, err
	}
	if a, err = f.A.Parse("a", m.ifA); err != nil {
		return nil, nil, nil, err
	}
	if b, err = f.B.Parse("b", m.ifB); err != nil {
		return nil, nil, nil, err
	}
	return a, b, f, nil
}

// Startup runs when serve, run or inject start. Without ports.json it
// records the addresses the ports have now (changing nothing). It fails when
// a port must not be managed (Safety); a failure to apply the settings is
// returned as a warning so that the Web UI stays available to fix it.
// changes lists what was changed.
func (m *Manager) Startup() (changes, warns []i18n.Message, err error) {
	snap, err := m.k.snapshot()
	if errors.Is(err, ErrUnsupported) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	f, exists, err := m.store.Load()
	if err != nil {
		return nil, nil, err
	}
	if warns, err = Safety(snap, m.ifA, m.ifB, m.listen, f); err != nil {
		return nil, nil, err
	}
	if !exists {
		iw, err := m.initFile(snap)
		if err != nil {
			return nil, nil, err
		}
		warns = append(warns, iw...)
	} else {
		lease, err := m.store.lockExclusive()
		if err == nil {
			changes, err = m.applyAll(f)
			lease.Release()
		}
		if err != nil {
			warns = append(warns, i18n.M("warn.ports.startup_apply", "err", i18n.Of(err)))
		}
	}
	for _, n := range []string{m.ifA, m.ifB} {
		if l := snap.Link(n); l != nil && m.k.networkd(l.Index) {
			warns = append(warns, i18n.M("warn.ports.networkd", "ifname", n))
		}
	}
	m.mu.Lock()
	m.warnings = warns
	m.mu.Unlock()
	return changes, warns, nil
}

// Init creates ports.json from the current addresses of the ports when it
// does not exist yet (changing nothing), so that changing one port does not
// clear the other. It is what `routevolley port set` does first. The safety
// checks come first, as in Startup: a management interface named by mistake
// must not leave its addresses in ports.json.
func (m *Manager) Init() ([]i18n.Message, error) {
	f, exists, err := m.store.Load()
	if err != nil || exists {
		return nil, err
	}
	snap, err := m.k.snapshot()
	if errors.Is(err, ErrUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := Safety(snap, m.ifA, m.ifB, m.listen, f); err != nil {
		return nil, err
	}
	return m.initFile(snap)
}

func (m *Manager) initFile(snap *Snapshot) ([]i18n.Message, error) {
	lease, err := m.store.lockExclusive()
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	init, warns := Initial(snap, m.ifA, m.ifB)
	if err := m.store.save(&init); err != nil {
		return nil, err
	}
	return append([]i18n.Message{i18n.M("warn.ports.initial", "path", m.store.Path())}, warns...), nil
}

// check reads the kernel state and validates f for both ports.
func (m *Manager) check(f *File) (snap *Snapshot, a, b *Port, err error) {
	if a, err = f.A.Parse("a", m.ifA); err != nil {
		return nil, nil, nil, err
	}
	if b, err = f.B.Parse("b", m.ifB); err != nil {
		return nil, nil, nil, err
	}
	if snap, err = m.k.snapshot(); err != nil {
		return nil, nil, nil, err
	}
	if _, err = Safety(snap, m.ifA, m.ifB, m.listen, f); err != nil {
		return nil, nil, nil, err
	}
	if err = Validate(snap, a, b, f); err != nil {
		return nil, nil, nil, err
	}
	return snap, a, b, nil
}

// applyAll applies both ports. The caller holds the lock exclusively.
func (m *Manager) applyAll(f *File) ([]i18n.Message, error) {
	_, a, b, err := m.check(f)
	if err != nil {
		return nil, err
	}
	var all []i18n.Message
	for _, p := range []*Port{a, b} {
		ch, err := m.apply(f, p)
		all = append(all, ch...)
		if err != nil {
			return all, err
		}
	}
	return all, nil
}

// apply makes the kernel match the settings of one port, recording created
// VLAN subinterfaces in ports.json before creating them.
func (m *Manager) apply(f *File, p *Port) ([]i18n.Message, error) {
	snap, err := m.k.snapshot()
	if err != nil {
		return nil, err
	}
	var out []i18n.Message
	dirty := false
	defer func() {
		if dirty {
			m.store.save(f)
		}
	}()
	for _, op := range Plan(snap, p, f) {
		if op.Kind == OpAddVLAN {
			f.addCreated(CreatedVLAN{Name: op.Ifname, Parent: op.Parent, VLAN: op.VLAN})
			if err := m.store.save(f); err != nil {
				return out, err
			}
		}
		ch, err := m.k.exec(op)
		out = append(out, ch...)
		if err != nil {
			if op.Kind == OpAddVLAN {
				f.removeCreated(op.Ifname, op.Parent)
				dirty = true
			}
			return out, i18n.New("err.ports.apply", "port", PortLabel(p.Port), "err", i18n.Of(err))
		}
		if op.Kind == OpDelVLAN {
			f.removeCreated(op.Ifname, op.Parent)
			dirty = true
		}
	}
	// forget recorded VLAN subinterfaces of this port that no longer exist
	if snap, err = m.k.snapshot(); err == nil {
		for _, c := range append([]CreatedVLAN(nil), f.Created...) {
			if c.Parent == p.Ifname && snap.Link(c.Name) == nil {
				f.removeCreated(c.Name, c.Parent)
				dirty = true
			}
		}
	}
	return out, nil
}

// Set validates and stores new settings of port "a" or "b" and applies them
// right away. It fails with ErrBusy while a test or route injection uses the
// ports. Settings that pass the validation are stored even when applying
// fails, so that the next apply (or start) retries them.
func (m *Manager) Set(port string, s PortSettings) (changes []i18n.Message, err error) {
	if !ValidPort(port) {
		return nil, i18n.New("err.ports.port", "value", port)
	}
	_, serr := m.k.snapshot()
	unsupported := errors.Is(serr, ErrUnsupported)
	if serr != nil && !unsupported {
		return nil, serr
	}
	lease, err := m.store.lockExclusive()
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	f, _, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	f.Set(port, s)
	if unsupported {
		// store only (UI development on other systems)
		a, err := f.A.Parse("a", m.ifA)
		if err != nil {
			return nil, err
		}
		b, err := f.B.Parse("b", m.ifB)
		if err != nil {
			return nil, err
		}
		if err := validatePair(a, b); err != nil {
			return nil, err
		}
		return nil, m.store.save(f)
	}
	if _, _, _, err := m.check(f); err != nil {
		return nil, err
	}
	if err := m.store.save(f); err != nil {
		return nil, err
	}
	changes, err = m.applyAll(f)
	if err == nil {
		m.mu.Lock()
		m.warnings = nil
		m.mu.Unlock()
	}
	return changes, err
}

// Acquire applies ports.json again (changing only what differs) and holds
// the ports for a test or route injection until Release. It fails with
// ErrBusy when another process holds them.
func (m *Manager) Acquire() (lease *Lease, a, b *Port, changes []i18n.Message, err error) {
	lease, err = m.store.lockExclusive()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	fail := func(err error) (*Lease, *Port, *Port, []i18n.Message, error) {
		lease.Release()
		return nil, nil, nil, changes, err
	}
	f, _, err := m.store.Load()
	if err != nil {
		return fail(err)
	}
	if _, err := m.k.snapshot(); errors.Is(err, ErrUnsupported) {
		// nothing can be applied: use the stored settings as they are
		for _, p := range []string{"a", "b"} {
			if _, err := net.InterfaceByName(m.Ifname(p)); err != nil {
				return fail(i18n.New("err.ports.no_interface", "port", PortLabel(p), "ifname", m.Ifname(p)))
			}
		}
		if a, err = f.A.Parse("a", m.ifA); err != nil {
			return fail(err)
		}
		if b, err = f.B.Parse("b", m.ifB); err != nil {
			return fail(err)
		}
	} else {
		if changes, err = m.applyAll(f); err != nil {
			return fail(err)
		}
		if _, a, b, err = m.check(f); err != nil {
			return fail(err)
		}
	}
	if err := lease.downgrade(); err != nil {
		return fail(err)
	}
	return lease, a, b, changes, nil
}

// PortStatus is the settings and the kernel state of one port.
type PortStatus struct {
	Port          string         `json:"port"` // a / b
	Ifname        string         `json:"ifname"`
	Settings      PortSettings   `json:"settings"`
	L3Ifname      string         `json:"l3_ifname"`
	Physical      *Link          `json:"physical"`            // nil: missing
	VLANLink      *Link          `json:"vlan_link,omitempty"` // the VLAN subinterface, when set and present
	Networkd      bool           `json:"networkd"`            // managed by systemd-networkd
	RxVLANOffload *bool          `json:"rx_vlan_offload,omitempty"`
	Diff          []i18n.Message `json:"diff"`
}

// Status is the reply of GET /api/ports.
type Status struct {
	Supported bool           `json:"supported"`
	Ports     []PortStatus   `json:"ports"`
	Warnings  []i18n.Message `json:"warnings"`
	Error     *i18n.Message  `json:"error,omitempty"`
}

// Status returns the settings and the kernel state of both ports.
func (m *Manager) Status() Status {
	st := Status{Supported: true, Ports: []PortStatus{}, Warnings: []i18n.Message{}}
	m.mu.Lock()
	st.Warnings = append(st.Warnings, m.warnings...)
	m.mu.Unlock()
	f, _, err := m.store.Load()
	if err != nil {
		e := i18n.Of(err)
		st.Error = &e
		f = &File{}
	}
	snap, serr := m.k.snapshot()
	if errors.Is(serr, ErrUnsupported) {
		st.Supported = false
	} else if serr != nil {
		e := i18n.Of(serr)
		st.Error = &e
	}
	for _, port := range []string{"a", "b"} {
		s := f.Get(port)
		ps := PortStatus{Port: port, Ifname: m.Ifname(port), Settings: s, Diff: []i18n.Message{}}
		p, perr := s.Parse(port, ps.Ifname)
		if perr == nil {
			ps.L3Ifname = p.L3Ifname()
		} else {
			ps.L3Ifname = ps.Ifname
			ps.Diff = append(ps.Diff, i18n.Of(perr))
		}
		if snap != nil {
			if l := snap.Link(ps.Ifname); l != nil {
				c := *l
				ps.Physical = &c
				ps.Networkd = m.k.networkd(l.Index)
				if on, err := RxVLANOffload(ps.Ifname); err == nil {
					ps.RxVLANOffload = &on
				}
			}
			if perr == nil {
				if s.VLAN > 0 {
					if l := snap.Link(p.L3Ifname()); l != nil {
						c := *l
						ps.VLANLink = &c
					}
				}
				ps.Diff = append(ps.Diff, Diff(snap, p, f)...)
			}
		}
		st.Ports = append(st.Ports, ps)
	}
	return st
}

// DescribeSettings returns a one-line description of the settings of a port
// for the operation log and the CLI ("VLAN 100, IPv4 192.0.2.1/30, IPv6 -";
// "-" is none).
func DescribeSettings(s PortSettings) string {
	v := "-"
	if s.VLAN > 0 {
		v = strconv.Itoa(s.VLAN)
	}
	or := func(x string) string {
		if x == "" {
			return "-"
		}
		return x
	}
	return "VLAN " + v + ", IPv4 " + or(s.IPv4) + ", IPv6 " + or(s.IPv6)
}
