// Package engine runs a convergence test: the six-state sequence of design
// ch.10 (idle → preparing → bgp_wait → precheck → measuring → finishing).
package engine

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// State of the engine.
type State string

const (
	Idle      State = "idle"
	Preparing State = "preparing"
	BGPWait   State = "bgp_wait"
	Precheck  State = "precheck"
	Measuring State = "measuring"
	Finishing State = "finishing"
)

// LivePoint is a once-per-second progress sample.
type LivePoint struct {
	Ms      int64 `json:"ms"`
	Reached int64 `json:"reached"`
	V4      int64 `json:"v4"`
	V6      int64 `json:"v6"`
}

// SessionStatus is the live state of a BGP session.
type SessionStatus struct {
	Peer         string        `json:"peer"`
	Families     []string      `json:"families"`
	State        string        `json:"state"`            // idle / connecting / established / down
	Detail       string        `json:"detail,omitempty"` // English text
	DetailMsg    *i18n.Message `json:"detail_msg,omitempty"`
	UpdateDoneMs *float64      `json:"update_done_ms,omitempty"`
	RxUpdates    int64         `json:"rx_updates"`
}

// Progress is broadcast every second and on state changes.
type Progress struct {
	State        State           `json:"state"`
	TestID       string          `json:"test_id,omitempty"`
	Message      string          `json:"message,omitempty"` // English text of MessageMsg
	MessageMsg   *i18n.Message   `json:"message_msg,omitempty"`
	Error        string          `json:"error,omitempty"` // English text of ErrorMsg
	ErrorMsg     *i18n.Message   `json:"error_msg,omitempty"`
	ElapsedMs    int64           `json:"elapsed_ms"`
	TimeoutSec   int             `json:"timeout_sec"`
	Total        int             `json:"total"`
	TotalV4      int             `json:"total_v4"`
	TotalV6      int             `json:"total_v6"`
	Reached      int64           `json:"reached"`
	ReachedV4    int64           `json:"reached_v4"`
	ReachedV6    int64           `json:"reached_v6"`
	TxProbes     uint64          `json:"tx_probes"`
	RxProbes     uint64          `json:"rx_probes"`
	Discarded    uint64          `json:"discarded"`
	Drops        uint64          `json:"drops"`
	LatePeriods  int64           `json:"late_periods"`
	Sessions     []SessionStatus `json:"sessions"`
	Precheck     *store.Precheck `json:"precheck,omitempty"`
	CooldownLeft int             `json:"cooldown_left,omitempty"`
	StartedBy    *store.Actor    `json:"started_by,omitempty"`
}

// PortStatus is the link state of a tester port.
type PortStatus struct {
	Name   string `json:"name"`
	Ifname string `json:"ifname"`
	Exists bool   `json:"exists"`
	Oper   string `json:"oper"`
	Speed  string `json:"speed"`
	MAC    string `json:"mac"`
}

// Status is the response of GET /api/status.
type Status struct {
	Version    string         `json:"version"`
	Progress   Progress       `json:"progress"`
	Live       []LivePoint    `json:"live"`
	Ports      []PortStatus   `json:"ports"`
	Inject     InjectStatus   `json:"inject"`
	LastResult *store.Summary `json:"last_result,omitempty"`
}

// Message is pushed to WebSocket subscribers.
type Message struct {
	Type string `json:"type"` // progress / event / done / inject / inject_event
	Data any    `json:"data"`
}

// Event is one entry of the event log of a test. Line is the English text
// as written to events.log; Msg lets the Web UI show it in any language.
// Events read from an events.log of an older version have only Line.
type Event struct {
	At   time.Time     `json:"at,omitzero"`
	T0Ns *int64        `json:"t0_ns,omitempty"` // time since T0, once measuring has started
	Msg  *i18n.Message `json:"msg,omitempty"`
	Line string        `json:"line"`
}

// Text returns the event as a log line (as in events.log) in language l.
func (ev Event) Text(l i18n.Lang) string {
	if ev.Msg == nil {
		return ev.Line
	}
	rel := ""
	if ev.T0Ns != nil {
		rel = fmt.Sprintf(" [T0%+.6fs]", float64(*ev.T0Ns)/1e9)
	}
	return ev.At.Format("2006-01-02T15:04:05.000000Z07:00") + rel + " " + ev.Msg.Text(l)
}

// Done is the data of the "done" message.
type Done struct {
	ID        string        `json:"id"`
	EndReason string        `json:"end_reason"`
	Detail    string        `json:"detail"` // English text of DetailMsg
	DetailMsg *i18n.Message `json:"detail_msg,omitempty"`
}

func msgPtr(m i18n.Message) *i18n.Message {
	if m.IsZero() {
		return nil
	}
	return &m
}

// PortProvider gives the settings of ports A and B (netcfg.Manager). Tests
// replace it.
type PortProvider interface {
	// Ports returns the stored settings.
	Ports() (a, b *netcfg.Port, f *netcfg.File, err error)
	// Acquire applies the settings again and holds the ports until the
	// lease is released.
	Acquire() (lease *netcfg.Lease, a, b *netcfg.Port, changes []i18n.Message, err error)
}

// Engine runs at most one test at a time.
type Engine struct {
	sys     *config.System
	st      *store.Store
	version string
	ports   PortProvider

	mu       sync.Mutex
	prog     Progress
	live     []LivePoint
	events   []Event
	t0       int64
	cancel   context.CancelFunc
	runDone  chan struct{}
	lastMeta *store.Meta
	// stoppedBy is who aborted the running test (the first request counts).
	stoppedBy *store.Actor

	// Route injection (inject.go). injRun is set while an injection is
	// running; together with the test state it keeps port A to one user.
	inj      InjectStatus
	injRun   *injector
	injHooks injectHooks

	subMu sync.Mutex
	subs  map[chan Message]struct{}
}

// New creates an engine.
func New(sys *config.System, st *store.Store, version string) *Engine {
	return &Engine{sys: sys, st: st, version: version, prog: Progress{State: Idle}, inj: InjectStatus{State: InjStopped},
		subs:  map[chan Message]struct{}{},
		ports: netcfg.NewManager(st.Dir(), sys.Ports.A.Ifname, sys.Ports.B.Ifname, sys.Web.Listen)}
}

// SetPorts replaces the port settings provider (the netcfg.Manager that
// serve, run and inject start with; tests use their own).
func (e *Engine) SetPorts(p PortProvider) { e.ports = p }

// PortAddrs returns the addresses of ports A and B from the port settings.
func (e *Engine) PortAddrs() (config.PortAddrs, error) {
	a, b, _, err := e.ports.Ports()
	if err != nil {
		return config.PortAddrs{}, err
	}
	return portAddrs(a, b), nil
}

func portAddrs(a, b *netcfg.Port) config.PortAddrs {
	return config.PortAddrs{A4: a.V4, A6: a.V6, B4: b.V4, B6: b.V6}
}

// idleErr returns why a test cannot start now, or nil.
func (e *Engine) idleErr() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.prog.State != Idle || e.runDone != nil {
		return ErrBusy
	}
	if e.injRun != nil {
		return ErrInjectRunning
	}
	return nil
}

// Busy reports whether a test or route injection is running (the port
// settings cannot be changed then).
func (e *Engine) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.prog.State != Idle || e.runDone != nil || e.injRun != nil
}

// System returns the system configuration.
func (e *Engine) System() *config.System { return e.sys }

// Subscribe registers a subscriber channel. Slow subscribers lose messages.
func (e *Engine) Subscribe() (<-chan Message, func()) {
	ch := make(chan Message, 256)
	e.subMu.Lock()
	e.subs[ch] = struct{}{}
	e.subMu.Unlock()
	return ch, func() {
		e.subMu.Lock()
		if _, ok := e.subs[ch]; ok {
			delete(e.subs, ch)
			close(ch)
		}
		e.subMu.Unlock()
	}
}

func (e *Engine) publish(m Message) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- m:
		default:
		}
	}
}

func (e *Engine) progress() Progress {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.prog
	p.Sessions = append([]SessionStatus(nil), e.prog.Sessions...)
	return p
}

func (e *Engine) update(f func(p *Progress)) {
	e.mu.Lock()
	f(&e.prog)
	p := e.prog
	p.Sessions = append([]SessionStatus(nil), e.prog.Sessions...)
	e.mu.Unlock()
	e.publish(Message{Type: "progress", Data: p})
}

// setState changes the state; id names the message shown with it.
func (e *Engine) setState(s State, id string, kv ...any) {
	m := i18n.M(id, kv...)
	e.update(func(p *Progress) { p.State, p.Message, p.MessageMsg = s, m.String(), &m })
	e.event("ev.state", "state", i18n.M("state."+string(s)), "message", m)
}

// event adds an entry to the event log.
func (e *Engine) event(id string, kv ...any) {
	e.eventMsg(i18n.M(id, kv...))
}

func (e *Engine) eventMsg(m i18n.Message) {
	ev := Event{At: time.Now(), Msg: &m}
	e.mu.Lock()
	if e.t0 != 0 {
		d := clock.Now() - e.t0
		ev.T0Ns = &d
	}
	ev.Line = ev.Text(i18n.EN)
	e.events = append(e.events, ev)
	e.mu.Unlock()
	e.publish(Message{Type: "event", Data: ev})
}

// Status returns the current status.
func (e *Engine) Status() Status {
	s := Status{Version: e.version, Progress: e.progress()}
	e.mu.Lock()
	s.Live = append([]LivePoint{}, e.live...)
	s.Inject = e.injSnapshot()
	e.mu.Unlock()
	s.Ports = []PortStatus{portStatus("A", e.sys.Ports.A.Ifname), portStatus("B", e.sys.Ports.B.Ifname)}
	if list, err := e.st.List(); err == nil && len(list) > 0 {
		s.LastResult = &list[0]
	}
	return s
}

// Events returns the event log of the current (or last) test.
func (e *Engine) Events() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Event(nil), e.events...)
}

// EventLines returns the English lines of events (as in events.log).
func EventLines(evs []Event) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.Line
	}
	return out
}

func portStatus(name, ifname string) PortStatus {
	ps := PortStatus{Name: name, Ifname: ifname}
	base := filepath.Join("/sys/class/net", ifname)
	if _, err := os.Stat(base); err != nil {
		return ps
	}
	ps.Exists = true
	read := func(f string) string {
		b, _ := os.ReadFile(filepath.Join(base, f))
		return strings.TrimSpace(string(b))
	}
	ps.Oper = read("operstate")
	if sp := read("speed"); sp != "" && sp != "-1" {
		ps.Speed = sp + "Mb/s"
	}
	ps.MAC = read("address")
	return ps
}

// ErrBusy is returned when a test is already running.
var ErrBusy = i18n.New("err.engine.busy")

// Start validates the configuration and starts a test in the background.
// It returns the test ID. by (may be nil) is recorded as who started it.
func (e *Engine) Start(cfg config.TestConfig, by *store.Actor) (string, error) {
	cfg.Defaults()
	cfg.DropLegacy()
	if err := e.idleErr(); err != nil {
		return "", err
	}
	addrs, err := e.PortAddrs()
	if err != nil {
		return "", err
	}
	if _, err := cfg.Resolve(addrs); err != nil {
		return "", err
	}
	e.mu.Lock()
	if e.prog.State != Idle || e.runDone != nil {
		e.mu.Unlock()
		return "", ErrBusy
	}
	if e.injRun != nil {
		e.mu.Unlock()
		return "", ErrInjectRunning
	}
	id, err := e.st.NewID(time.Now())
	if err != nil {
		e.mu.Unlock()
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.runDone = make(chan struct{})
	e.events = nil
	e.live = nil
	e.t0 = 0
	if by != nil {
		a := *by
		if a.At.IsZero() {
			a.At = time.Now()
		}
		by = &a
	}
	e.stoppedBy = nil
	e.prog = Progress{State: Preparing, TestID: id, TimeoutSec: cfg.Test.TimeoutSec, StartedBy: by}
	done := e.runDone
	e.mu.Unlock()
	go func() {
		m := e.run(ctx, id, cfg, by)
		e.mu.Lock()
		e.lastMeta = m
		e.runDone = nil
		e.cancel = nil
		e.mu.Unlock()
		cancel()
		e.update(func(p *Progress) { p.State, p.CooldownLeft = Idle, 0 })
		e.publish(Message{Type: "done", Data: Done{ID: id, EndReason: m.EndReason, Detail: m.EndDetail, DetailMsg: m.EndDetailMsg}})
		close(done)
	}()
	return id, nil
}

// Stop aborts the running test (id may be empty for "the current one").
// by (may be nil) is recorded as who aborted it.
func (e *Engine) Stop(id string, by *store.Actor) error {
	e.mu.Lock()
	if e.cancel == nil {
		e.mu.Unlock()
		return i18n.New("err.engine.not_running")
	}
	if id != "" && id != e.prog.TestID {
		e.mu.Unlock()
		return i18n.New("err.engine.not_running_id", "id", id)
	}
	first := e.stoppedBy == nil && by != nil
	if first {
		a := *by
		if a.At.IsZero() {
			a.At = time.Now()
		}
		e.stoppedBy = &a
	}
	e.cancel()
	e.mu.Unlock()
	if first {
		e.event("ev.abort_by", "user", by.Label(), "via", by.Via)
	}
	return nil
}

// StartedBy returns who started the running test (nil if none or unknown).
func (e *Engine) StartedBy() *store.Actor {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil {
		return nil
	}
	return e.prog.StartedBy
}

// Wait blocks until the running test (if any) has finished and returns its
// result metadata.
func (e *Engine) Wait() *store.Meta {
	e.mu.Lock()
	d := e.runDone
	e.mu.Unlock()
	if d != nil {
		<-d
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastMeta
}

func newTestID() uint32 {
	var b [4]byte
	for {
		rand.Read(b[:])
		if v := binary.BigEndian.Uint32(b[:]); v != 0 {
			return v
		}
	}
}
