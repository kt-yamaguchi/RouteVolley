package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/bgp"
	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
	"github.com/kt-yamaguchi/routevolley/internal/probe"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// session plan and runtime state
type sess struct {
	idx      int
	cfg      bgp.Config
	groups   []bgp.Group
	s        *bgp.Session
	announce *bgp.Stream
	withdraw *bgp.Stream
	doneNs   int64
}

type runState struct {
	e      *Engine
	cfg    config.TestConfig
	res    *config.Resolved
	meta   *store.Meta
	tbl    *routegen.Table
	rxPort probe.RxPort
	txPort probe.TxPort
	arr    *probe.Arrivals
	rcv    *probe.Receiver
	snd    *probe.Sender
	sess   []*sess
	t0     int64
	// port settings in use, held (lease) until the test ends
	lease  *netcfg.Lease
	pa, pb *netcfg.Port
}

// endErr carries an end reason with its detail.
type endErr struct {
	reason string
	err    error
}

func (x *endErr) Error() string { return x.err.Error() }

func (x *endErr) Unwrap() error { return x.err }

// fail ends the test with reason; id and kv describe the detail.
func fail(reason string, id string, kv ...any) error {
	return &endErr{reason, i18n.New(id, kv...)}
}

// failErr ends the test with reason and err as the detail.
func failErr(reason string, err error) error {
	return &endErr{reason, err}
}

func (e *Engine) run(ctx context.Context, id string, cfg config.TestConfig, by *store.Actor) *store.Meta {
	r := &runState{e: e, cfg: cfg}
	r.meta = &store.Meta{ID: id, TestID: newTestID(), Version: e.version, StartedAt: time.Now(), Config: cfg, StartedBy: by}
	e.event("ev.test_start", "id", id, "test_id", strconv.FormatUint(uint64(r.meta.TestID), 10))
	r.settle(ctx, r.execute(ctx))
	if r.meta.EndDetailMsg != nil {
		d := *r.meta.EndDetailMsg
		e.event("ev.end_reason", "reason", i18n.M("end."+r.meta.EndReason), "detail", d)
		e.update(func(p *Progress) {
			if r.meta.EndReason != store.EndAborted {
				p.Error, p.ErrorMsg = d.String(), &d
			}
		})
	}
	r.finish(ctx)
	r.lease.Release()
	r.meta.EndedAt = time.Now()
	if r.meta.EndReason == store.EndAborted {
		e.mu.Lock()
		r.meta.StoppedBy = e.stoppedBy
		e.mu.Unlock()
	}
	if err := e.st.SaveMeta(r.meta); err != nil {
		e.event("ev.save_failed", "err", err)
	}
	evs := e.Events()
	e.st.SaveEvents(id, EventLines(evs))
	store.SaveEventsJSON(e.st, id, evs)
	return r.meta
}

// setDetail sets the end detail of the result (English text and message).
func (r *runState) setDetail(m i18n.Message) {
	r.meta.EndDetail, r.meta.EndDetailMsg = m.String(), msgPtr(m)
}

// settle sets the end reason and detail from the error execute returned.
// An abort keeps "aborted" as the detail: measure already recorded it and
// returns ctx.Err(), whose text ("context canceled") must not replace it.
func (r *runState) settle(ctx context.Context, err error) {
	switch {
	case err == nil:
	case ctx.Err() != nil && (r.meta.EndReason == "" || r.meta.EndReason == store.EndAborted):
		r.meta.EndReason = store.EndAborted
		r.setDetail(i18n.M("msg.aborted"))
	default:
		var ee *endErr
		if errors.As(err, &ee) {
			r.meta.EndReason = ee.reason
		} else if r.meta.EndReason == "" {
			r.meta.EndReason = store.EndError
		}
		r.setDetail(i18n.Of(err))
	}
}

func (r *runState) execute(ctx context.Context) error {
	e := r.e
	// ---- preparing ---------------------------------------------------
	e.setState(Preparing, "msg.preparing")
	// apply the port settings again (only what differs) and keep them
	// unchanged until the test ends
	lease, pa, pb, changes, err := e.ports.Acquire()
	for _, c := range changes {
		e.event("ev.ports_applied", "change", c)
	}
	if err != nil {
		return failErr(store.EndError, err)
	}
	r.lease, r.pa, r.pb = lease, pa, pb
	r.meta.Ports = &store.PortsRecord{A: portRecord(pa), B: portRecord(pb)}
	if r.res, err = r.cfg.Resolve(portAddrs(pa, pb)); err != nil {
		return failErr(store.EndError, err)
	}
	for _, w := range r.res.Warnings {
		r.warnMsg(w)
	}
	if r.tbl, err = routegen.Generate(r.res.Specs); err != nil {
		return failErr(store.EndError, err)
	}
	v4, v6 := r.tbl.CountFamily()
	e.update(func(p *Progress) { p.Total, p.TotalV4, p.TotalV6 = r.tbl.Len(), v4, v6 })
	e.event("ev.routes_generated", "v4", v4, "v6", v6)
	if err := r.checkHost(); err != nil {
		return failErr(store.EndError, err)
	}
	sys := e.sys
	if err := r.rxVLANOffload(); err != nil {
		return failErr(store.EndError, err)
	}
	if r.rxPort, err = probe.OpenRx(sys.Ports.A.Ifname, probe.Options{Driver: sys.Ports.A.Driver, XDPMode: sys.Ports.A.XDPMode, Queues: sys.Ports.A.Queues, UDPPort: r.cfg.Probe.DstPort,
		VLAN: pa.VLAN, VLANIfname: pa.L3Ifname()}); err != nil {
		return fail(store.EndError, "err.engine.rx_open", "ifname", sys.Ports.A.Ifname, "err", err)
	}
	r.meta.PortA = r.rxPort.Info()
	e.event("ev.port_a", "info", fmt.Sprintf("%+v", r.meta.PortA))
	if r.txPort, err = probe.OpenTx(sys.Ports.B.Ifname, probe.Options{Driver: sys.Ports.B.Driver, XDPMode: sys.Ports.B.XDPMode, Queues: sys.TxWorkers(),
		VLAN: pb.VLAN, VLANIfname: pb.L3Ifname()}); err != nil {
		return fail(store.EndError, "err.engine.tx_open", "ifname", sys.Ports.B.Ifname, "err", err)
	}
	r.meta.PortB = r.txPort.Info()
	e.event("ev.port_b", "info", fmt.Sprintf("%+v", r.meta.PortB))
	if r.meta.PortA.Driver != "afxdp" || r.meta.PortB.Driver != "afxdp" {
		r.warn("warn.afpacket")
	}
	tpl, err := r.templates()
	if err != nil {
		return failErr(store.EndError, err)
	}
	r.arr = probe.NewArrivals(r.tbl, r.cfg.Probe.DstPort, r.rxPort.Info().VLAN)
	r.rcv = probe.StartReceiver(r.rxPort, r.arr, sys.CPU.RxCores)
	groups, err := bgp.GroupsFromTable(r.tbl, r.cfg.BGP.LocalAS, addrOf(r.res.A4), addrOf(r.res.A6))
	if err != nil {
		return failErr(store.EndError, err)
	}
	r.planSessions(groups)

	// ---- bgp_wait ------------------------------------------------------
	e.setState(BGPWait, "msg.bgp_wait")
	if err := r.establish(ctx); err != nil {
		return err
	}
	for _, s := range r.sess {
		opt := bgp.BuildOptions{MaxMsgLen: s.s.MaxMsgLen, FourOctetAS: s.s.FourOctetAS}
		if s.announce, err = bgp.BuildAnnounce(s.groups, opt); err != nil {
			return fail(store.EndError, "err.engine.update_build", "err", err)
		}
		if s.withdraw, err = bgp.BuildWithdraw(s.groups, opt); err != nil {
			return fail(store.EndError, "err.engine.update_build", "err", err)
		}
		e.event("ev.update_built", "peer", s.cfg.PeerAddr, "prefixes", s.announce.Prefixes, "messages", s.announce.Messages, "bytes", len(s.announce.Buf))
	}

	// ---- precheck --------------------------------------------------------
	if r.cfg.Test.Precheck {
		e.setState(Precheck, "msg.precheck")
		if err := r.precheck(ctx, tpl); err != nil {
			return err
		}
	} else {
		r.warn("warn.precheck_skipped")
	}

	// ---- measuring -------------------------------------------------------
	return r.measure(ctx, tpl)
}

func addrOf(p netip.Prefix) netip.Addr {
	if p.IsValid() {
		return p.Addr()
	}
	return netip.Addr{}
}

func (r *runState) warn(id string, kv ...any) { r.warnMsg(i18n.M(id, kv...)) }

func (r *runState) warnMsg(m i18n.Message) {
	r.meta.Warnings = append(r.meta.Warnings, m.String())
	r.meta.WarningsMsg = append(r.meta.WarningsMsg, m)
	r.e.event("ev.warning", "message", m)
}

// portRecord describes the port settings used by a test (meta.json).
func portRecord(p *netcfg.Port) store.PortRecord {
	s := p.Settings()
	pr := store.PortRecord{Ifname: p.Ifname, VLAN: s.VLAN, IPv4: s.IPv4, IPv6: s.IPv6}
	if p.VLAN > 0 {
		pr.L3Ifname = p.L3Ifname()
	}
	return pr
}

// rxVLANOffload turns rx-vlan-offload off on port A when it uses a VLAN with
// AF_XDP: the NIC would strip the tag before XDP sees it. It is left off
// after the test (the kernel removes tags in software for BGP, ARP and ND).
func (r *runState) rxVLANOffload() error {
	if r.pa.VLAN == 0 || r.e.sys.Ports.A.Driver == "afpacket" {
		return nil
	}
	ifname := r.pa.Ifname
	changed, err := netcfg.DisableRxVLANOffload(ifname)
	if err != nil {
		return i18n.New("err.engine.rxvlan", "ifname", ifname, "err", err)
	}
	if changed {
		r.meta.Ports.A.RxVLANOffload = store.RxVLANTurnedOff
		r.e.event("ev.rxvlan_off", "ifname", ifname)
	} else {
		r.meta.Ports.A.RxVLANOffload = store.RxVLANAlreadyOff
		r.e.event("ev.rxvlan_already_off", "ifname", ifname)
	}
	return nil
}

// checkHost applies kernel settings (design ch.9: IP forwarding off on port
// A, relaxed rp_filter), also on the VLAN subinterfaces. The interfaces and
// their addresses were checked and applied by the port settings.
func (r *runState) checkHost() error {
	a, b := r.pa.L3Ifname(), r.pb.L3Ifname()
	set := func(path, val string) {
		old, err := os.ReadFile(path)
		if err != nil {
			return
		}
		if string(old) != val+"\n" {
			if err := os.WriteFile(path, []byte(val), 0o644); err != nil {
				r.warn("warn.sysctl_failed", "path", path, "value", val, "err", err)
			} else {
				r.e.event("ev.sysctl", "path", path, "old", string(old[:len(old)-1]), "new", val)
			}
		}
	}
	portA := []string{a}
	ifs := []string{a, b}
	if r.pa.VLAN > 0 {
		portA = append(portA, r.pa.Ifname)
		ifs = append(ifs, r.pa.Ifname)
	}
	if r.pb.VLAN > 0 {
		ifs = append(ifs, r.pb.Ifname)
	}
	for _, ifn := range portA {
		set(filepath.Join("/proc/sys/net/ipv4/conf", ifn, "forwarding"), "0")
		set(filepath.Join("/proc/sys/net/ipv6/conf", ifn, "forwarding"), "0")
	}
	for _, ifn := range ifs {
		set(filepath.Join("/proc/sys/net/ipv4/conf", ifn, "rp_filter"), "0")
	}
	if v, err := os.ReadFile("/proc/sys/net/ipv4/conf/all/rp_filter"); err == nil && len(v) > 0 && v[0] == '1' {
		r.warn("warn.rp_filter")
	}
	return nil
}

type templates struct{ m4, m6, p4, p6 *probe.Template }

func (r *runState) templates() (*templates, error) {
	ifi, err := net.InterfaceByName(r.e.sys.Ports.B.Ifname)
	if err != nil {
		return nil, err
	}
	t := &templates{}
	mk := func(src netip.Prefix, gw netip.Addr) (m, p *probe.Template, err error) {
		// the neighbour table of the interface that has the address (the
		// VLAN subinterface); the source MAC is the physical interface's
		mac, err := probe.ResolveNeighbor(r.pb.L3Ifname(), src.Addr(), gw, 5*time.Second)
		if err != nil {
			return nil, nil, err
		}
		r.e.event("ev.gateway_mac", "gw", gw, "mac", mac)
		c := probe.TemplateConfig{SrcMAC: ifi.HardwareAddr, DstMAC: mac, Src: src.Addr(),
			SrcPort: r.cfg.Probe.SrcPort, DstPort: r.cfg.Probe.DstPort, TestID: r.meta.TestID, VLAN: r.txPort.Info().VLAN}
		if m, err = probe.NewTemplate(c); err != nil {
			return
		}
		c.Flags = probe.FlagPrecheck
		p, err = probe.NewTemplate(c)
		return
	}
	if r.res.HasV4 {
		if t.m4, t.p4, err = mk(r.res.B4, r.res.GW4); err != nil {
			return nil, err
		}
	}
	if r.res.HasV6 {
		if t.m6, t.p6, err = mk(r.res.B6, r.res.GW6); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (r *runState) planSessions(groups []bgp.Group) {
	c := r.cfg.BGP
	base := bgp.Config{
		LocalAS: c.LocalAS, PeerAS: c.PeerAS, RouterID: r.res.RouterID, Passive: c.Mode == "passive",
		HoldTime: time.Duration(c.HoldTime) * time.Second, Keepalive: time.Duration(c.Keepalive) * time.Second,
		ExtendedMessage: c.ExtendedMessage,
	}
	add := func(peer netip.Addr, local netip.Prefix, fams []bgp.Family, gs []bgp.Group) {
		s := &sess{idx: len(r.sess), cfg: base, groups: gs}
		s.cfg.PeerAddr, s.cfg.LocalAddr, s.cfg.Families = peer, addrOf(local), fams
		idx := s.idx
		s.cfg.Event = func(m i18n.Message) {
			r.e.event("ev.bgp", "peer", peer, "message", m)
			_ = idx
		}
		r.sess = append(r.sess, s)
	}
	if c.Combined {
		var fams []bgp.Family
		if r.res.HasV4 {
			fams = append(fams, bgp.IPv4Unicast)
		}
		if r.res.HasV6 {
			fams = append(fams, bgp.IPv6Unicast)
		}
		if r.res.Peer4.IsValid() {
			add(r.res.Peer4, r.res.A4, fams, groups)
		} else {
			add(r.res.Peer6, r.res.A6, fams, groups)
		}
	} else {
		if r.res.HasV4 {
			add(r.res.Peer4, r.res.A4, []bgp.Family{bgp.IPv4Unicast}, bgp.FilterGroups(groups, false))
		}
		if r.res.HasV6 {
			add(r.res.Peer6, r.res.A6, []bgp.Family{bgp.IPv6Unicast}, bgp.FilterGroups(groups, true))
		}
	}
	r.e.update(func(p *Progress) {
		p.Sessions = nil
		for _, s := range r.sess {
			var fs []string
			for _, f := range s.cfg.Families {
				fs = append(fs, f.String())
			}
			p.Sessions = append(p.Sessions, SessionStatus{Peer: s.cfg.PeerAddr.String(), Families: fs, State: "connecting"})
		}
	})
}

func (r *runState) setSess(i int, f func(s *SessionStatus)) {
	r.e.update(func(p *Progress) {
		if i < len(p.Sessions) {
			f(&p.Sessions[i])
		}
	})
}

const establishTimeout = 3 * time.Minute

func (r *runState) establish(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, establishTimeout)
	defer cancel()
	var wg sync.WaitGroup
	errs := make([]error, len(r.sess))
	for i, s := range r.sess {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bs, err := bgp.Establish(ctx, s.cfg)
			if err != nil {
				errs[i] = err
				r.setSess(i, func(st *SessionStatus) { st.State, st.Detail, st.DetailMsg = "down", err.Error(), msgPtr(i18n.Of(err)) })
				cancel()
				return
			}
			s.s = bs
			r.setSess(i, func(st *SessionStatus) {
				st.State = "established"
				st.Detail = fmt.Sprintf("AS%d hold %s", bs.Peer.AS, bs.Hold)
			})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return fail(store.EndError, "err.engine.establish_timeout", "peer", r.sess[i].cfg.PeerAddr, "timeout", establishTimeout, "err", err)
			}
			if errors.Is(err, context.Canceled) {
				continue
			}
			return fail(store.EndError, "err.engine.establish", "peer", r.sess[i].cfg.PeerAddr, "err", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func (r *runState) precheck(ctx context.Context, t *templates) error {
	period := time.Duration(r.cfg.Probe.PeriodMs) * time.Millisecond
	r.arr.Arm(r.meta.TestID, probe.PhasePrecheck)
	snd := probe.StartSender(r.txPort.Queues(), probe.SendSpec{Table: r.tbl, T4: t.p4, T6: t.p6, Period: period, Cycles: 1, Cores: r.e.sys.CPU.TxCores}, clock.Now())
	select {
	case <-snd.Done():
	case <-ctx.Done():
		snd.Stop()
		return ctx.Err()
	}
	if err := snd.Err(); err != nil {
		return fail(store.EndError, "err.engine.probe_tx", "err", err)
	}
	select {
	case <-time.After(500 * time.Millisecond): // in-flight probes
	case <-ctx.Done():
		return ctx.Err()
	}
	r.arr.Disarm()
	pc := &store.Precheck{Sent: snd.Sent(), Hits: r.arr.Reached()}
	for id, f := range r.arr.First {
		if f != 0 {
			pc.Samples = append(pc.Samples, r.tbl.Prefixes[id].String())
			if len(pc.Samples) >= 10 {
				break
			}
		}
	}
	r.meta.Precheck = pc
	r.e.update(func(p *Progress) { p.Precheck = pc })
	r.e.event("ev.precheck_result", "sent", pc.Sent, "hits", pc.Hits)
	if pc.Hits > 0 {
		return fail(store.EndPrecheckFailed, "err.engine.precheck_hits", "hits", pc.Hits, "samples", pc.Samples)
	}
	return nil
}

func (r *runState) measure(ctx context.Context, t *templates) error {
	e := r.e
	period := time.Duration(r.cfg.Probe.PeriodMs) * time.Millisecond
	e.setState(Measuring, "msg.measuring")
	r.arr.Arm(r.meta.TestID, probe.PhaseMeasure)
	// T0: both start together, neither waits for the other (design ch.10)
	r.t0 = clock.Now()
	e.mu.Lock()
	e.t0 = r.t0
	e.mu.Unlock()
	t0wall := clock.Wall(r.t0)
	r.meta.T0At = &t0wall
	r.snd = probe.StartSender(r.txPort.Queues(), probe.SendSpec{Table: r.tbl, T4: t.m4, T6: t.m6, Period: period, Cores: e.sys.CPU.TxCores}, r.t0)
	writeErr := make(chan error, len(r.sess))
	for i, s := range r.sess {
		go func() {
			done, err := s.s.WriteStream(s.announce)
			if err != nil {
				writeErr <- i18n.New("err.engine.update_write", "peer", s.cfg.PeerAddr, "err", err)
				return
			}
			s.doneNs = done
			ms := round3(float64(done-r.t0) / 1e6)
			r.setSess(i, func(st *SessionStatus) { st.UpdateDoneMs = &ms })
			e.event("ev.update_done", "peer", s.cfg.PeerAddr, "ms", ms)
		}()
	}
	e.event("ev.t0")
	timeout := time.Duration(r.cfg.Test.TimeoutSec) * time.Second
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	total := int64(r.tbl.Len())
	var endReason string
	var detail i18n.Message
	sample := func() {
		el := clock.Now() - r.t0
		reached := r.arr.Reached()
		v4, v6 := r.arr.ReachedFamily()
		c := r.rcv.Counters()
		late, _ := r.snd.Late()
		lp := LivePoint{Ms: el / 1e6, Reached: reached, V4: v4, V6: v6}
		e.mu.Lock()
		e.live = append(e.live, lp)
		e.mu.Unlock()
		e.update(func(p *Progress) {
			p.ElapsedMs = el / 1e6
			p.Reached, p.ReachedV4, p.ReachedV6 = reached, v4, v6
			p.TxProbes, p.RxProbes = r.snd.Sent(), c.Received
			p.Discarded = c.Stale + c.Invalid
			p.Drops = r.rxPort.Drops()
			p.LatePeriods = late
			for i, s := range r.sess {
				if i < len(p.Sessions) && s.s != nil {
					p.Sessions[i].RxUpdates = s.s.RxUpdates()
				}
			}
		})
	}
	// fast path: watch for "all reached" more often than once a second
	fast := time.NewTicker(10 * time.Millisecond)
	defer fast.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			endReason, detail = store.EndAborted, i18n.M("msg.aborted")
			break loop
		case err := <-writeErr:
			endReason, detail = store.EndSessionDown, i18n.Of(err)
			break loop
		case <-fast.C:
			if r.arr.Reached() >= total {
				endReason = store.EndAllReached
				break loop
			}
			for _, s := range r.sess {
				select {
				case <-s.s.Done():
					endReason, detail = store.EndSessionDown, i18n.M("err.engine.session_down", "peer", s.cfg.PeerAddr, "err", s.s.Err())
					break loop
				default:
				}
			}
			if err := r.snd.Err(); err != nil {
				endReason, detail = store.EndError, i18n.M("err.engine.probe_tx", "err", err)
				break loop
			}
			if err := r.rcv.Err(); err != nil {
				endReason, detail = store.EndError, i18n.M("err.engine.probe_rx", "err", err)
				break loop
			}
			if time.Duration(clock.Now()-r.t0) > timeout {
				endReason, detail = store.EndTimeout, i18n.M("err.engine.timeout", "sec", r.cfg.Test.TimeoutSec, "unreached", total-r.arr.Reached())
				break loop
			}
		case <-tick.C:
			sample()
		}
	}
	endNs := clock.Now()
	e.event("ev.measure_end", "reason", i18n.WithDetail(i18n.M("end."+endReason), detail), "reached", r.arr.Reached(), "total", total)
	r.snd.Stop()
	// keep receiving for one more period, then close (design ch.10)
	if endReason != store.EndAborted {
		time.Sleep(period)
	}
	r.arr.Disarm()
	sample()
	r.collect(endNs)
	r.meta.EndReason = endReason
	if !detail.IsZero() {
		r.setDetail(detail)
	}
	if endReason == store.EndAborted {
		return ctx.Err()
	}
	return nil
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// collect computes metrics and saves the measurement data.
func (r *runState) collect(endNs int64) {
	e := r.e
	a := store.Analyze(r.tbl, r.arr.First, r.t0)
	r.meta.Metrics = a.All
	if a.V4.Total > 0 {
		r.meta.MetricsV4 = &a.V4
	}
	if a.V6.Total > 0 {
		r.meta.MetricsV6 = &a.V6
	}
	c := r.rcv.Counters()
	late, lag := r.snd.Late()
	r.meta.Probe = store.ProbeStats{Sent: r.snd.Sent(), Received: c.Received, Duplicate: c.Duplicate, Stale: c.Stale,
		Invalid: c.Invalid, NotProbe: c.NotProbe, Drops: r.rxPort.Drops(), LatePeriods: late, MaxLagMs: round3(float64(lag) / 1e6)}
	if late > 0 {
		r.warn("warn.late_periods", "late", late, "lag", float64(lag)/1e6)
	}
	if r.meta.Probe.Drops > 0 {
		r.warn("warn.rx_drops", "drops", r.meta.Probe.Drops)
	}
	if err := e.st.SaveArrivals(r.meta.ID, r.arr.First, r.arr.Last, r.arr.Count, r.t0); err != nil {
		r.warn("warn.save_failed", "file", "arrivals.bin", "err", err)
	} else {
		r.meta.HasArrivals = true
	}
	if err := e.st.SaveCurve(r.meta.ID, &a.Curve); err != nil {
		r.warn("warn.save_failed", "file", "curve.csv", "err", err)
	}
	if err := e.st.SaveMeta(r.meta); err != nil {
		r.warn("warn.save_failed", "file", "meta.json", "err", err)
	}
	_ = endNs
}

// finish runs the post-processing state: withdraw, cooldown, close.
func (r *runState) finish(ctx context.Context) {
	e := r.e
	if r.snd != nil {
		r.snd.Stop()
	}
	for i, s := range r.sess {
		if s.s != nil {
			r.meta.Sessions = append(r.meta.Sessions, sessionResult(s, r.t0))
		} else {
			sr := store.SessionResult{Peer: s.cfg.PeerAddr.String()}
			for _, f := range s.cfg.Families {
				sr.Families = append(sr.Families, f.String())
			}
			m := i18n.M("msg.not_established")
			sr.Down, sr.DownMsg = m.String(), &m
			r.meta.Sessions = append(r.meta.Sessions, sr)
		}
		_ = i
	}
	e.setState(Finishing, "msg.finishing")
	announced := r.t0 != 0
	if announced && r.cfg.Test.Withdraw {
		for _, s := range r.sess {
			if s.s == nil || s.s.Err() != nil {
				continue
			}
			if _, err := s.s.WriteStream(s.withdraw); err != nil {
				e.event("ev.withdraw_failed", "peer", s.cfg.PeerAddr, "err", err)
			} else {
				e.event("ev.withdrawn", "peer", s.cfg.PeerAddr, "prefixes", s.withdraw.Prefixes)
			}
		}
	}
	if r.rcv != nil {
		r.rcv.Stop()
	}
	if r.rxPort != nil {
		r.rxPort.Close()
	}
	if r.txPort != nil {
		r.txPort.Close()
	}
	if announced && r.cfg.Test.CooldownSec > 0 && ctx.Err() == nil {
		// wait before the next test (the result is already viewable)
		for left := r.cfg.Test.CooldownSec; left > 0; left-- {
			e.update(func(p *Progress) {
				p.CooldownLeft = left
				m := i18n.M("msg.cooldown", "left", left)
				p.Message, p.MessageMsg = m.String(), &m
			})
			select {
			case <-ctx.Done():
				left = 0
			case <-time.After(time.Second):
			}
			if ctx.Err() != nil {
				break
			}
		}
	}
	for _, s := range r.sess {
		if s.s != nil {
			s.s.Close(true)
		}
	}
	e.event("ev.test_end", "id", r.meta.ID)
}

func sessionResult(s *sess, t0 int64) store.SessionResult {
	sr := store.SessionResult{
		Peer: s.cfg.PeerAddr.String(), MaxMsgLen: s.s.MaxMsgLen, FourOctetAS: s.s.FourOctetAS,
		ExtendedMsg: s.s.ExtendedMsg, HoldTime: int(s.s.Hold / time.Second), RxUpdates: s.s.RxUpdates(),
	}
	for _, f := range s.cfg.Families {
		sr.Families = append(sr.Families, f.String())
	}
	if s.announce != nil {
		sr.Prefixes, sr.Messages, sr.Bytes = s.announce.Prefixes, s.announce.Messages, len(s.announce.Buf)
	}
	if s.doneNs != 0 && t0 != 0 {
		v := round3(float64(s.doneNs-t0) / 1e6)
		sr.UpdateDoneMs = &v
	}
	if err := s.s.Err(); err != nil {
		sr.Down, sr.DownMsg = err.Error(), msgPtr(i18n.Of(err))
	}
	return sr
}
