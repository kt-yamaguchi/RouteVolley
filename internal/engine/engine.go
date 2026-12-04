// Package engine runs a convergence test: the six-state sequence of design
// ch.10 (idle → preparing → bgp_wait → precheck → measuring → finishing).
package engine

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/config"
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
	Peer         string   `json:"peer"`
	Families     []string `json:"families"`
	State        string   `json:"state"` // idle / connecting / established / down
	Detail       string   `json:"detail,omitempty"`
	UpdateDoneMs *float64 `json:"update_done_ms,omitempty"`
	RxUpdates    int64    `json:"rx_updates"`
}

// Progress is broadcast every second and on state changes.
type Progress struct {
	State        State           `json:"state"`
	TestID       string          `json:"test_id,omitempty"`
	Message      string          `json:"message,omitempty"`
	Error        string          `json:"error,omitempty"`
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
	LastResult *store.Summary `json:"last_result,omitempty"`
}

// Message is pushed to WebSocket subscribers.
type Message struct {
	Type string `json:"type"` // progress / event / done
	Data any    `json:"data"`
}

// Engine runs at most one test at a time.
type Engine struct {
	sys     *config.System
	st      *store.Store
	version string

	mu       sync.Mutex
	prog     Progress
	live     []LivePoint
	events   []string
	t0       int64
	cancel   context.CancelFunc
	runDone  chan struct{}
	lastMeta *store.Meta

	subMu sync.Mutex
	subs  map[chan Message]struct{}
}

// New creates an engine.
func New(sys *config.System, st *store.Store, version string) *Engine {
	return &Engine{sys: sys, st: st, version: version, prog: Progress{State: Idle}, subs: map[chan Message]struct{}{}}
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

func (e *Engine) setState(s State, msg string) {
	e.update(func(p *Progress) { p.State, p.Message = s, msg })
	e.event("状態: %s（%s）", s, msg)
}

func (e *Engine) event(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	e.mu.Lock()
	rel := ""
	if e.t0 != 0 {
		rel = fmt.Sprintf(" [T0%+.6fs]", float64(clock.Now()-e.t0)/1e9)
	}
	line := time.Now().Format("2006-01-02T15:04:05.000000Z07:00") + rel + " " + msg
	e.events = append(e.events, line)
	e.mu.Unlock()
	e.publish(Message{Type: "event", Data: line})
}

// Status returns the current status.
func (e *Engine) Status() Status {
	s := Status{Version: e.version, Progress: e.progress()}
	e.mu.Lock()
	s.Live = append([]LivePoint{}, e.live...)
	e.mu.Unlock()
	s.Ports = []PortStatus{portStatus("A", e.sys.Ports.A.Ifname), portStatus("B", e.sys.Ports.B.Ifname)}
	if list, err := e.st.List(); err == nil && len(list) > 0 {
		s.LastResult = &list[0]
	}
	return s
}

// Events returns the event log of the current (or last) test.
func (e *Engine) Events() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.events...)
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
var ErrBusy = errors.New("試験の実行中です。終了してから開始してください")

// Start validates the configuration and starts a test in the background.
// It returns the test ID.
func (e *Engine) Start(cfg config.TestConfig) (string, error) {
	cfg.Defaults()
	if _, err := cfg.Resolve(); err != nil {
		return "", err
	}
	e.mu.Lock()
	if e.prog.State != Idle || e.runDone != nil {
		e.mu.Unlock()
		return "", ErrBusy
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
	e.prog = Progress{State: Preparing, TestID: id, TimeoutSec: cfg.Test.TimeoutSec}
	done := e.runDone
	e.mu.Unlock()
	go func() {
		m := e.run(ctx, id, cfg)
		e.mu.Lock()
		e.lastMeta = m
		e.runDone = nil
		e.cancel = nil
		e.mu.Unlock()
		cancel()
		e.update(func(p *Progress) { p.State, p.CooldownLeft = Idle, 0 })
		e.publish(Message{Type: "done", Data: map[string]string{"id": id, "end_reason": m.EndReason, "detail": m.EndDetail}})
		close(done)
	}()
	return id, nil
}

// Stop aborts the running test (id may be empty for "the current one").
func (e *Engine) Stop(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cancel == nil {
		return errors.New("実行中の試験はありません")
	}
	if id != "" && id != e.prog.TestID {
		return fmt.Errorf("試験 %s は実行中ではありません", id)
	}
	e.cancel()
	return nil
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
