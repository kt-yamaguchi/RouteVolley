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
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/bgp"
	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/config"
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
}

// endErr carries an end reason with its detail.
type endErr struct {
	reason string
	err    error
}

func (x *endErr) Error() string { return x.err.Error() }

func fail(reason string, format string, a ...any) error {
	return &endErr{reason, fmt.Errorf(format, a...)}
}

func (e *Engine) run(ctx context.Context, id string, cfg config.TestConfig) *store.Meta {
	r := &runState{e: e, cfg: cfg}
	r.meta = &store.Meta{ID: id, TestID: newTestID(), Version: e.version, StartedAt: time.Now(), Config: cfg}
	e.event("試験 %s を開始します（test_id=%d）", id, r.meta.TestID)
	err := r.execute(ctx)
	switch {
	case err == nil:
	case ctx.Err() != nil && r.meta.EndReason == "":
		r.meta.EndReason, r.meta.EndDetail = store.EndAborted, "試験を中止しました"
	default:
		var ee *endErr
		if errors.As(err, &ee) {
			r.meta.EndReason = ee.reason
		} else if r.meta.EndReason == "" {
			r.meta.EndReason = store.EndError
		}
		r.meta.EndDetail = err.Error()
	}
	if r.meta.EndDetail != "" {
		e.event("終了理由: %s（%s）", r.meta.EndReason, r.meta.EndDetail)
		e.update(func(p *Progress) {
			if r.meta.EndReason != store.EndAborted {
				p.Error = r.meta.EndDetail
			}
		})
	}
	r.finish(ctx)
	r.meta.EndedAt = time.Now()
	if err := e.st.SaveMeta(r.meta); err != nil {
		e.event("結果の保存に失敗しました: %v", err)
	}
	e.st.SaveEvents(id, e.Events())
	return r.meta
}

func (r *runState) execute(ctx context.Context) error {
	e := r.e
	// ---- preparing ---------------------------------------------------
	e.setState(Preparing, "経路・UPDATE生成、XDP装着、ARP/ND解決")
	var err error
	if r.res, err = r.cfg.Resolve(); err != nil {
		return fail(store.EndError, "%v", err)
	}
	if r.tbl, err = routegen.Generate(r.res.Specs); err != nil {
		return fail(store.EndError, "%v", err)
	}
	v4, v6 := r.tbl.CountFamily()
	e.update(func(p *Progress) { p.Total, p.TotalV4, p.TotalV6 = r.tbl.Len(), v4, v6 })
	e.event("経路を生成しました: IPv4 %d、IPv6 %d", v4, v6)
	if err := r.checkHost(); err != nil {
		return fail(store.EndError, "%v", err)
	}
	sys := e.sys
	if r.rxPort, err = probe.OpenRx(sys.Ports.A.Ifname, probe.Options{Driver: sys.Ports.A.Driver, XDPMode: sys.Ports.A.XDPMode, Queues: sys.Ports.A.Queues, UDPPort: r.cfg.Probe.DstPort}); err != nil {
		return fail(store.EndError, "ポートA（%s）の受信準備に失敗しました: %v", sys.Ports.A.Ifname, err)
	}
	r.meta.PortA = r.rxPort.Info()
	e.event("ポートA: %+v", r.meta.PortA)
	if r.txPort, err = probe.OpenTx(sys.Ports.B.Ifname, probe.Options{Driver: sys.Ports.B.Driver, XDPMode: sys.Ports.B.XDPMode, Queues: sys.TxWorkers()}); err != nil {
		return fail(store.EndError, "ポートB（%s）の送信準備に失敗しました: %v", sys.Ports.B.Ifname, err)
	}
	r.meta.PortB = r.txPort.Info()
	e.event("ポートB: %+v", r.meta.PortB)
	if r.meta.PortA.Driver != "afxdp" || r.meta.PortB.Driver != "afxdp" {
		r.warn("AF_XDPを使えないポートがあり、AF_PACKETで動作しています。性能目標（200万pps）は満たせません")
	}
	tpl, err := r.templates()
	if err != nil {
		return fail(store.EndError, "%v", err)
	}
	r.arr = probe.NewArrivals(r.tbl, r.cfg.Probe.DstPort)
	r.rcv = probe.StartReceiver(r.rxPort, r.arr, sys.CPU.RxCores)
	groups, err := bgp.GroupsFromTable(r.tbl, r.cfg.BGP.LocalAS, addrOf(r.res.A4), addrOf(r.res.A6))
	if err != nil {
		return fail(store.EndError, "%v", err)
	}
	r.planSessions(groups)

	// ---- bgp_wait ------------------------------------------------------
	e.setState(BGPWait, "BGPセッションの確立を待っています")
	if err := r.establish(ctx); err != nil {
		return err
	}
	for _, s := range r.sess {
		opt := bgp.BuildOptions{MaxMsgLen: s.s.MaxMsgLen, FourOctetAS: s.s.FourOctetAS}
		if s.announce, err = bgp.BuildAnnounce(s.groups, opt); err != nil {
			return fail(store.EndError, "UPDATEの組み立てに失敗しました: %v", err)
		}
		if s.withdraw, err = bgp.BuildWithdraw(s.groups, opt); err != nil {
			return fail(store.EndError, "UPDATEの組み立てに失敗しました: %v", err)
		}
		e.event("UPDATEを組み立てました（%s）: %d経路、%dメッセージ、%dバイト", s.cfg.PeerAddr, s.announce.Prefixes, s.announce.Messages, len(s.announce.Buf))
	}

	// ---- precheck --------------------------------------------------------
	if r.cfg.Test.Precheck {
		e.setState(Precheck, "既存経路の検出（プローブを1周期送信）")
		if err := r.precheck(ctx, tpl); err != nil {
			return err
		}
	} else {
		r.warn("事前チェックを省略しました")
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

func (r *runState) warn(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	r.meta.Warnings = append(r.meta.Warnings, msg)
	r.e.event("警告: %s", msg)
}

// checkHost verifies interface addresses and applies kernel settings
// (design ch.9: IP forwarding off on port A, relaxed rp_filter).
func (r *runState) checkHost() error {
	a, b := r.e.sys.Ports.A.Ifname, r.e.sys.Ports.B.Ifname
	if a == b {
		return errors.New("ポートAとポートBには別のインターフェースを指定してください")
	}
	check := func(ifname string, p netip.Prefix, port string) error {
		if !p.IsValid() {
			return nil
		}
		if !probe.InterfaceHasAddr(ifname, p.Addr()) {
			return fmt.Errorf("ポート%s（%s）にアドレス %s が設定されていません（例: ip addr add %s dev %s）", port, ifname, p.Addr(), p, ifname)
		}
		return nil
	}
	for _, c := range []struct {
		ifn  string
		p    netip.Prefix
		port string
	}{{a, r.res.A4, "A"}, {a, r.res.A6, "A"}, {b, r.res.B4, "B"}, {b, r.res.B6, "B"}} {
		if _, err := net.InterfaceByName(c.ifn); err != nil {
			return fmt.Errorf("ポート%sのインターフェース %s が見つかりません", c.port, c.ifn)
		}
		if err := check(c.ifn, c.p, c.port); err != nil {
			return err
		}
	}
	set := func(path, val string) {
		old, err := os.ReadFile(path)
		if err != nil {
			return
		}
		if string(old) != val+"\n" {
			if err := os.WriteFile(path, []byte(val), 0o644); err != nil {
				r.warn("%s を %s にできませんでした: %v", path, val, err)
			} else {
				r.e.event("%s: %s → %s", path, string(old[:len(old)-1]), val)
			}
		}
	}
	set(filepath.Join("/proc/sys/net/ipv4/conf", a, "forwarding"), "0")
	set(filepath.Join("/proc/sys/net/ipv6/conf", a, "forwarding"), "0")
	for _, ifn := range []string{a, b} {
		set(filepath.Join("/proc/sys/net/ipv4/conf", ifn, "rp_filter"), "0")
	}
	if v, err := os.ReadFile("/proc/sys/net/ipv4/conf/all/rp_filter"); err == nil && len(v) > 0 && v[0] == '1' {
		r.warn("net.ipv4.conf.all.rp_filter が1（厳格）です。2（緩い）または0を推奨します")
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
		mac, err := probe.ResolveNeighbor(ifi.Name, src.Addr(), gw, 5*time.Second)
		if err != nil {
			return nil, nil, err
		}
		r.e.event("ゲートウェイ %s の MAC アドレス: %s", gw, mac)
		c := probe.TemplateConfig{SrcMAC: ifi.HardwareAddr, DstMAC: mac, Src: src.Addr(),
			SrcPort: r.cfg.Probe.SrcPort, DstPort: r.cfg.Probe.DstPort, TestID: r.meta.TestID}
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
		s.cfg.Event = func(msg string) {
			r.e.event("[BGP %s] %s", peer, msg)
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
				r.setSess(i, func(st *SessionStatus) { st.State, st.Detail = "down", err.Error() })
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
				return fail(store.EndError, "BGPセッション（%s）が%s以内に確立しませんでした: %v", r.sess[i].cfg.PeerAddr, establishTimeout, err)
			}
			if errors.Is(err, context.Canceled) {
				continue
			}
			return fail(store.EndError, "BGPセッション（%s）を確立できません: %v", r.sess[i].cfg.PeerAddr, err)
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
		return fail(store.EndError, "プローブ送信エラー: %v", err)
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
	r.e.event("事前チェック: 送信 %d、到達 %d", pc.Sent, pc.Hits)
	if pc.Hits > 0 {
		return fail(store.EndPrecheckFailed, "DUTに既存の経路があり、経路の広報前に %d 件のプレフィックスへプローブが届きました（例: %v）。デフォルトルートや集約経路を削除してから再試験してください", pc.Hits, pc.Samples)
	}
	return nil
}

func (r *runState) measure(ctx context.Context, t *templates) error {
	e := r.e
	period := time.Duration(r.cfg.Probe.PeriodMs) * time.Millisecond
	e.setState(Measuring, "T0：経路広報とプローブ送信を開始")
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
				writeErr <- fmt.Errorf("UPDATE送信（%s）: %w", s.cfg.PeerAddr, err)
				return
			}
			s.doneNs = done
			ms := round3(float64(done-r.t0) / 1e6)
			r.setSess(i, func(st *SessionStatus) { st.UpdateDoneMs = &ms })
			e.event("UPDATE書き込み完了（%s）: T0+%.3fms", s.cfg.PeerAddr, ms)
		}()
	}
	e.event("T0")
	timeout := time.Duration(r.cfg.Test.TimeoutSec) * time.Second
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	total := int64(r.tbl.Len())
	var endReason, detail string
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
			endReason, detail = store.EndAborted, "試験を中止しました"
			break loop
		case err := <-writeErr:
			endReason, detail = store.EndSessionDown, err.Error()
			break loop
		case <-fast.C:
			if r.arr.Reached() >= total {
				endReason = store.EndAllReached
				break loop
			}
			for _, s := range r.sess {
				select {
				case <-s.s.Done():
					endReason, detail = store.EndSessionDown, fmt.Sprintf("BGPセッション（%s）が切断されました: %v", s.cfg.PeerAddr, s.s.Err())
					break loop
				default:
				}
			}
			if err := r.snd.Err(); err != nil {
				endReason, detail = store.EndError, "プローブ送信エラー: "+err.Error()
				break loop
			}
			if err := r.rcv.Err(); err != nil {
				endReason, detail = store.EndError, "プローブ受信エラー: "+err.Error()
				break loop
			}
			if time.Duration(clock.Now()-r.t0) > timeout {
				endReason, detail = store.EndTimeout, fmt.Sprintf("タイムアウト（%d秒）: 未到達 %d", r.cfg.Test.TimeoutSec, total-r.arr.Reached())
				break loop
			}
		case <-tick.C:
			sample()
		}
	}
	endNs := clock.Now()
	e.event("計測終了: %s %s（到達 %d / %d）", endReason, detail, r.arr.Reached(), total)
	r.snd.Stop()
	// keep receiving for one more period, then close (design ch.10)
	if endReason != store.EndAborted {
		time.Sleep(period)
	}
	r.arr.Disarm()
	sample()
	r.collect(endNs)
	r.meta.EndReason, r.meta.EndDetail = endReason, detail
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
		r.warn("プローブ送信が周期内に終わらなかった周期が %d 回ありました（最大遅れ %.1fms）", late, float64(lag)/1e6)
	}
	if r.meta.Probe.Drops > 0 {
		r.warn("受信側で %d パケットの取りこぼしがありました", r.meta.Probe.Drops)
	}
	if err := e.st.SaveArrivals(r.meta.ID, r.arr.First, r.arr.Last, r.arr.Count, r.t0); err != nil {
		r.warn("arrivals.bin の保存に失敗しました: %v", err)
	} else {
		r.meta.HasArrivals = true
	}
	if err := e.st.SaveCurve(r.meta.ID, &a.Curve); err != nil {
		r.warn("curve.csv の保存に失敗しました: %v", err)
	}
	if err := e.st.SaveMeta(r.meta); err != nil {
		r.warn("meta.json の保存に失敗しました: %v", err)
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
			sr.Down = "確立せず"
			r.meta.Sessions = append(r.meta.Sessions, sr)
		}
		_ = i
	}
	e.setState(Finishing, "結果保存・経路の取り消し")
	announced := r.t0 != 0
	if announced && r.cfg.Test.Withdraw {
		for _, s := range r.sess {
			if s.s == nil || s.s.Err() != nil {
				continue
			}
			if _, err := s.s.WriteStream(s.withdraw); err != nil {
				e.event("経路の取り消しに失敗しました（%s）: %v", s.cfg.PeerAddr, err)
			} else {
				e.event("経路を取り消しました（%s）: %d経路", s.cfg.PeerAddr, s.withdraw.Prefixes)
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
				p.Message = fmt.Sprintf("次の試験までの待ち時間 残り%d秒", left)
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
	e.event("試験 %s を終了しました", r.meta.ID)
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
		sr.Down = err.Error()
	}
	return sr
}
