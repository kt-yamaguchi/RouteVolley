package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/bgp"
	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/probe"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// Route injection (F-18, design ch.17) announces routes to the DUT over
// port A's BGP sessions and holds them until stopped. It shares port A and
// TCP port 179 with the convergence test, so at most one of the two runs.

// InjectState is the state of route injection.
type InjectState string

const (
	InjStopped     InjectState = "stopped"
	InjBGPWait     InjectState = "bgp_wait"
	InjAdvertising InjectState = "advertising"
	InjAdvertised  InjectState = "advertised" // holding
	InjStopping    InjectState = "stopping"
)

// Errors of the port A exclusion.
var (
	ErrInjectRunning    = i18n.New("err.engine.inject_running")
	ErrTestRunning      = i18n.New("err.engine.test_running")
	ErrInjectBusy       = i18n.New("err.engine.inject_busy")
	ErrInjectNotRunning = i18n.New("err.engine.inject_not_running")
)

// InjectSession is the live state of one BGP session of route injection.
type InjectSession struct {
	Peer         string        `json:"peer"`
	Families     []string      `json:"families"`
	State        string        `json:"state"`            // connecting / established / down / closed
	Detail       string        `json:"detail,omitempty"` // English text of DetailMsg
	DetailMsg    *i18n.Message `json:"detail_msg,omitempty"`
	Routes       int           `json:"routes"`
	Advertised   int64         `json:"advertised"`
	UpdateDoneMs *float64      `json:"update_done_ms,omitempty"` // from the start of sending
	RxUpdates    int64         `json:"rx_updates"`
}

// FamilyPlan describes the generated routes of one family.
type FamilyPlan struct {
	Family  string  `json:"family"`
	Count   int     `json:"count"`
	Method  string  `json:"method"`
	First   string  `json:"first"`
	Last    string  `json:"last"`
	SpanPct float64 `json:"span_pct"`
	// Lengths is the number of routes per prefix length ("24": 100000).
	Lengths map[string]int `json:"lengths"`
}

// InjectStatus is broadcast as "inject" every second while running and on
// every change.
type InjectStatus struct {
	State        InjectState     `json:"state"`
	StartedAt    *time.Time      `json:"started_at,omitempty"`
	ElapsedMs    int64           `json:"elapsed_ms"`
	Total        int             `json:"total"`
	Advertised   int64           `json:"advertised"`
	UpdateDoneMs *float64        `json:"update_done_ms,omitempty"` // all sessions
	RxUpdates    int64           `json:"rx_updates"`
	ASPath       string          `json:"as_path,omitempty"`
	Plans        []FamilyPlan    `json:"plans,omitempty"`
	Sessions     []InjectSession `json:"sessions"`
	Error        string          `json:"error,omitempty"` // English text of ErrorMsg
	ErrorMsg     *i18n.Message   `json:"error_msg,omitempty"`
	ErrorAt      *time.Time      `json:"error_at,omitempty"`
	StartedBy    *store.Actor    `json:"started_by,omitempty"` // shown while running, not saved
}

// InjectPlan is the result of planning (validating and generating) an
// injection without starting it.
type InjectPlan struct {
	Resolved *config.InjectResolved
	V4, V6   *routegen.FamilyRoutes
	Plans    []FamilyPlan
	ASPath   []uint32
}

// PlanInject validates the configuration and generates its routes. It is
// what POST /api/inject/validate shows and what InjectStart uses.
func PlanInject(c config.InjectConfig) (*InjectPlan, error) {
	c.Defaults()
	res, err := c.Resolve()
	if err != nil {
		return nil, err
	}
	p := &InjectPlan{Resolved: res, ASPath: res.Attrs.ASPath}
	gen := func(s *routegen.FamilySpec) (*routegen.FamilyRoutes, error) {
		if s == nil {
			return nil, nil
		}
		r, err := routegen.GenerateFamily(*s)
		if err != nil {
			return nil, err
		}
		fp := FamilyPlan{Family: famName(s.V6), Count: s.Count, Method: s.Method, First: r.First.String(),
			Last: r.Last.String(), SpanPct: r.SpanPct, Lengths: map[string]int{}}
		for l, n := range r.Lengths {
			fp.Lengths[strconv.Itoa(l)] = n
		}
		p.Plans = append(p.Plans, fp)
		return r, nil
	}
	if p.V4, err = gen(res.V4); err != nil {
		return nil, err
	}
	if p.V6, err = gen(res.V6); err != nil {
		return nil, err
	}
	return p, nil
}

func famName(v6 bool) string {
	if v6 {
		return "IPv6"
	}
	return "IPv4"
}

// injSess is one planned session of an injection.
type injSess struct {
	cfg      bgp.Config
	groups   []bgp.Group
	routes   int
	s        *bgp.Session
	announce *bgp.Stream
	withdraw *bgp.Stream
	sent     atomic.Int64
	started  bool // sending has begun (something may need withdrawing)
}

type injector struct {
	e       *Engine
	cfg     config.InjectConfig
	plan    *InjectPlan
	sess    []*injSess
	stop    chan struct{} // closed by InjectStop
	stopped chan struct{} // closed when the injection has ended
	startNs int64
}

// injectHooks lets tests point sessions at a test peer.
type injectHooks struct {
	peerPort         int
	establishTimeout time.Duration
}

// InjectStatus returns the current route injection status.
func (e *Engine) InjectStatus() InjectStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.injSnapshot()
}

// injSnapshot copies the status; e.mu must be held.
func (e *Engine) injSnapshot() InjectStatus {
	s := e.inj
	s.Sessions = append([]InjectSession(nil), e.inj.Sessions...)
	if e.injRun != nil {
		s.ElapsedMs = (clock.Now() - e.injRun.startNs) / 1e6
		var adv, rx int64
		for i, x := range e.injRun.sess {
			if i < len(s.Sessions) {
				s.Sessions[i].Advertised = x.sent.Load()
				if x.s != nil {
					s.Sessions[i].RxUpdates = x.s.RxUpdates()
				}
				adv += s.Sessions[i].Advertised
				rx += s.Sessions[i].RxUpdates
			}
		}
		s.Advertised, s.RxUpdates = adv, rx
	}
	return s
}

// injUpdate changes the status and broadcasts it.
func (e *Engine) injUpdate(f func(s *InjectStatus)) {
	e.mu.Lock()
	if f != nil {
		f(&e.inj)
	}
	s := e.injSnapshot()
	e.mu.Unlock()
	e.publish(Message{Type: "inject", Data: s})
}

func (e *Engine) injEvent(id string, kv ...any) {
	m := i18n.M(id, kv...)
	ev := Event{At: time.Now(), Msg: &m}
	ev.Line = ev.Text(i18n.EN)
	e.publish(Message{Type: "inject_event", Data: ev})
}

// InjectStart validates the configuration, generates the routes and starts
// route injection in the background. It fails while a convergence test or
// another injection is running.
// by (may be nil) is shown as who started it while it runs.
func (e *Engine) InjectStart(c config.InjectConfig, by *store.Actor) error {
	plan, err := PlanInject(c)
	if err == nil {
		err = checkPortA(e.sys.Ports.A.Ifname, plan.Resolved)
	}
	if err != nil {
		// A settings error ends the attempt in the stopped state with the
		// reason shown, unless something else is running.
		m := i18n.Of(err)
		now := time.Now()
		e.mu.Lock()
		idle := e.injRun == nil
		if idle {
			e.inj = InjectStatus{State: InjStopped, Error: m.String(), ErrorMsg: &m, ErrorAt: &now}
		}
		e.mu.Unlock()
		if idle {
			e.injUpdate(nil)
		}
		return err
	}
	c.Defaults()
	e.mu.Lock()
	if e.prog.State != Idle || e.runDone != nil {
		e.mu.Unlock()
		return ErrTestRunning
	}
	if e.injRun != nil {
		e.mu.Unlock()
		return ErrInjectBusy
	}
	in := &injector{e: e, cfg: c, plan: plan, stop: make(chan struct{}), stopped: make(chan struct{}), startNs: clock.Now()}
	in.planSessions()
	now := time.Now()
	e.injRun = in
	if by != nil {
		a := *by
		a.At = now
		by = &a
	}
	e.inj = InjectStatus{State: InjBGPWait, StartedAt: &now, ASPath: config.FormatASPath(plan.ASPath), Plans: plan.Plans, StartedBy: by}
	for _, s := range in.sess {
		var fs []string
		for _, f := range s.cfg.Families {
			fs = append(fs, f.String())
		}
		e.inj.Sessions = append(e.inj.Sessions, InjectSession{Peer: s.cfg.PeerAddr.String(), Families: fs, State: "connecting", Routes: s.routes})
		e.inj.Total += s.routes
	}
	e.mu.Unlock()
	go in.run()
	return nil
}

// InjectStop asks the running injection to stop (withdrawing the routes
// first when so configured). It returns at once; the status shows the
// progress.
func (e *Engine) InjectStop() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	in := e.injRun
	if in == nil {
		return ErrInjectNotRunning
	}
	select {
	case <-in.stop:
	default:
		close(in.stop)
	}
	return nil
}

// InjectWait blocks until no injection is running.
func (e *Engine) InjectWait() {
	e.mu.Lock()
	in := e.injRun
	e.mu.Unlock()
	if in != nil {
		<-in.stopped
	}
}

// checkPortA verifies that port A exists and has the addresses used as
// NEXT_HOP (the same check as the convergence test). Unlike the test, no
// kernel setting is changed: no probe traffic is involved.
func checkPortA(ifname string, r *config.InjectResolved) error {
	if _, err := net.InterfaceByName(ifname); err != nil {
		return i18n.New("err.engine.no_port_if", "port", "A", "ifname", ifname)
	}
	for _, p := range []netip.Prefix{r.A4, r.A6} {
		if (p == r.A4 && r.V4 == nil) || (p == r.A6 && r.V6 == nil) || !p.IsValid() {
			continue
		}
		if !probe.InterfaceHasAddr(ifname, p.Addr()) {
			return i18n.New("err.engine.no_addr", "port", "A", "ifname", ifname, "addr", p.Addr(), "prefix", p)
		}
	}
	return nil
}

func (in *injector) planSessions() {
	c, r := in.cfg.BGP, in.plan.Resolved
	base := bgp.Config{
		LocalAS: c.LocalAS, PeerAS: c.PeerAS, RouterID: r.RouterID, Passive: c.Mode == "passive",
		PeerPort: in.e.injHooks.peerPort,
		HoldTime: time.Duration(c.HoldTime) * time.Second, Keepalive: time.Duration(c.Keepalive) * time.Second,
		ExtendedMessage: c.ExtendedMessage,
	}
	group := func(rt *routegen.FamilyRoutes, v6 bool) bgp.Group {
		a := r.Attrs
		if v6 {
			a.NextHop = r.A6.Addr()
		} else {
			a.NextHop = r.A4.Addr()
		}
		return bgp.Group{V6: v6, Attrs: a, Prefixes: rt.Prefixes}
	}
	add := func(peer netip.Addr, local netip.Prefix, fams []bgp.Family, gs []bgp.Group) {
		s := &injSess{cfg: base, groups: gs}
		for _, g := range gs {
			s.routes += len(g.Prefixes)
		}
		s.cfg.PeerAddr, s.cfg.LocalAddr, s.cfg.Families = peer, addrOf(local), fams
		s.cfg.Event = func(m i18n.Message) { in.e.injEvent("ev.bgp", "peer", peer, "message", m) }
		in.sess = append(in.sess, s)
	}
	var g4, g6 []bgp.Group
	if in.plan.V4 != nil {
		g4 = []bgp.Group{group(in.plan.V4, false)}
	}
	if in.plan.V6 != nil {
		g6 = []bgp.Group{group(in.plan.V6, true)}
	}
	if c.Combined && g4 != nil && g6 != nil {
		fams := []bgp.Family{bgp.IPv4Unicast, bgp.IPv6Unicast}
		gs := append(append([]bgp.Group{}, g4...), g6...)
		if r.Peer4.IsValid() {
			add(r.Peer4, r.A4, fams, gs)
		} else {
			add(r.Peer6, r.A6, fams, gs)
		}
		return
	}
	if g4 != nil {
		add(r.Peer4, r.A4, []bgp.Family{bgp.IPv4Unicast}, g4)
	}
	if g6 != nil {
		add(r.Peer6, r.A6, []bgp.Family{bgp.IPv6Unicast}, g6)
	}
}

func (in *injector) setState(s InjectState) {
	in.e.injUpdate(func(st *InjectStatus) { st.State = s })
	in.e.injEvent("ev.inject.state", "state", i18n.M("state.inject."+string(s)))
}

func (in *injector) setSess(i int, f func(s *InjectSession)) {
	in.e.injUpdate(func(st *InjectStatus) {
		if i < len(st.Sessions) {
			f(&st.Sessions[i])
		}
	})
}

// run drives the injection: bgp_wait → advertising → advertised (holding)
// → stopping → stopped. Errors end it with the reason shown in the status;
// it never reconnects by itself.
func (in *injector) run() {
	e := in.e
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-in.stop:
		case <-in.stopped:
		}
		cancel()
	}()
	tick := time.NewTicker(time.Second)
	go func() {
		for {
			select {
			case <-tick.C:
				e.injUpdate(nil)
			case <-in.stopped:
				return
			}
		}
	}()
	e.injEvent("ev.inject.start", "routes", e.InjectStatus().Total)
	in.setState(InjBGPWait)
	err := in.execute(ctx)
	if err != nil && errors.Is(err, context.Canceled) {
		err = nil // stopped by the user
	}
	if err != nil {
		e.injEvent("ev.inject.error", "err", err)
		m := i18n.Of(err)
		now := time.Now()
		e.injUpdate(func(st *InjectStatus) { st.Error, st.ErrorMsg, st.ErrorAt = m.String(), &m, &now })
	}
	in.shutdown()
	tick.Stop()
	e.mu.Lock()
	e.inj.State = InjStopped
	snap := e.injSnapshot() // final counters, while injRun is still set
	e.inj.Sessions = snap.Sessions
	e.inj.Advertised, e.inj.RxUpdates = snap.Advertised, snap.RxUpdates
	e.inj.StartedAt, e.inj.StartedBy = nil, nil
	e.injRun = nil
	e.mu.Unlock()
	e.injUpdate(nil)
	e.injEvent("ev.inject.state", "state", i18n.M("state.inject."+string(InjStopped)))
	close(in.stopped)
}

func (in *injector) execute(ctx context.Context) error {
	e := in.e
	if err := in.establish(ctx); err != nil {
		return err
	}
	for _, s := range in.sess {
		opt := bgp.BuildOptions{MaxMsgLen: s.s.MaxMsgLen, FourOctetAS: s.s.FourOctetAS}
		var err error
		if s.announce, err = bgp.BuildAnnounce(s.groups, opt); err != nil {
			return i18n.New("err.engine.update_build", "err", err)
		}
		if in.cfg.Stop == config.StopWithdraw {
			if s.withdraw, err = bgp.BuildWithdraw(s.groups, opt); err != nil {
				return i18n.New("err.engine.update_build", "err", err)
			}
		}
		e.injEvent("ev.update_built", "peer", s.cfg.PeerAddr, "prefixes", s.announce.Prefixes, "messages", s.announce.Messages, "bytes", len(s.announce.Buf))
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	in.setState(InjAdvertising)
	errc := make(chan error, len(in.sess))
	var wg sync.WaitGroup
	var maxMs float64
	var mu sync.Mutex
	for i, s := range in.sess {
		s.started = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := clock.Now()
			done, err := s.s.WriteStreamContext(ctx, s.announce, &s.sent)
			if err != nil {
				if ctx.Err() == nil {
					errc <- i18n.New("err.engine.update_write", "peer", s.cfg.PeerAddr, "err", err)
				}
				return
			}
			ms := round3(float64(done-t) / 1e6)
			mu.Lock()
			maxMs = max(maxMs, ms)
			mu.Unlock()
			in.setSess(i, func(st *InjectSession) { st.UpdateDoneMs = &ms })
			e.injEvent("ev.inject.update_done", "peer", s.cfg.PeerAddr, "ms", ms, "prefixes", s.announce.Prefixes)
		}()
	}
	wg.Wait()
	select {
	case err := <-errc:
		return err
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, s := range in.sess {
		// The announce stream is no longer needed while holding.
		s.announce = nil
	}
	e.injUpdate(func(st *InjectStatus) { st.UpdateDoneMs = &maxMs })
	in.setState(InjAdvertised)

	// Hold until stopped or a session goes down.
	down := make(chan int, len(in.sess))
	for i, s := range in.sess {
		go func() {
			select {
			case <-s.s.Done():
				down <- i
			case <-ctx.Done():
			}
		}()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case i := <-down:
		s := in.sess[i]
		return i18n.New("err.inject.session_down", "peer", s.cfg.PeerAddr, "err", s.s.Err())
	}
}

func (in *injector) establish(ctx context.Context) error {
	timeout := in.e.injHooks.establishTimeout
	if timeout == 0 {
		timeout = establishTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	first := -1 // the session that failed first; it cancelled the others
	errs := make([]error, len(in.sess))
	for i, s := range in.sess {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bs, err := bgp.Establish(ctx, s.cfg)
			if err != nil {
				errs[i] = err
				mu.Lock()
				if first < 0 && ctx.Err() == nil {
					first = i
				}
				mu.Unlock()
				in.setSess(i, func(st *InjectSession) { st.State, st.Detail, st.DetailMsg = "down", err.Error(), msgPtr(i18n.Of(err)) })
				cancel()
				return
			}
			in.e.mu.Lock() // injSnapshot reads s.s
			s.s = bs
			in.e.mu.Unlock()
			in.setSess(i, func(st *InjectSession) {
				st.State = "established"
				m := i18n.M("msg.inject.session_detail", "as", strconv.FormatUint(uint64(bs.Peer.AS), 10), "hold", bs.Hold)
				st.Detail, st.DetailMsg = m.String(), &m
			})
		}()
	}
	wg.Wait()
	switch {
	case in.stopRequested():
		return context.Canceled
	case first >= 0:
		return i18n.New("err.engine.establish", "peer", in.sess[first].cfg.PeerAddr, "err", errs[first])
	case ctx.Err() == context.DeadlineExceeded:
		for i, err := range errs {
			if err != nil {
				return i18n.New("err.engine.establish_timeout", "peer", in.sess[i].cfg.PeerAddr, "timeout", timeout, "err", err)
			}
		}
	}
	return nil
}

func (in *injector) stopRequested() bool {
	select {
	case <-in.stop:
		return true
	default:
		return false
	}
}

// shutdown applies the stop action to every live session: withdraw the
// routes (when configured and something may have been announced), then
// NOTIFICATION Cease.
func (in *injector) shutdown() {
	e := in.e
	in.setState(InjStopping)
	var wg sync.WaitGroup
	for i, s := range in.sess {
		if s.s == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.s.Err() == nil && s.started && s.withdraw != nil {
				if _, err := s.s.WriteStream(s.withdraw); err != nil {
					e.injEvent("ev.withdraw_failed", "peer", s.cfg.PeerAddr, "err", err)
				} else {
					e.injEvent("ev.withdrawn", "peer", s.cfg.PeerAddr, "prefixes", s.withdraw.Prefixes)
				}
			}
			alive := s.s.Err() == nil
			s.s.Close(true)
			in.setSess(i, func(st *InjectSession) {
				if alive {
					st.State = "closed"
				} else if st.State != "down" {
					st.State = "down"
					err := s.s.Err()
					st.Detail, st.DetailMsg = err.Error(), msgPtr(i18n.Of(err))
				}
			})
		}()
	}
	wg.Wait()
	for i, s := range in.sess {
		if s.s == nil {
			in.setSess(i, func(st *InjectSession) {
				if st.State == "connecting" {
					st.State = "closed"
				}
			})
		}
	}
}
