package bgp

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Config configures one eBGP session.
type Config struct {
	LocalAS   uint32
	PeerAS    uint32
	RouterID  netip.Addr // IPv4 router ID
	LocalAddr netip.Addr
	PeerAddr  netip.Addr
	PeerPort  int  // default 179
	Passive   bool // wait for the DUT to connect
	HoldTime  time.Duration
	Keepalive time.Duration
	// ExtendedMessage: "auto" (advertise, use if the peer also does),
	// "on" (require), "off" (never advertise).
	ExtendedMessage string
	Families        []Family
	// Event receives session events for the test log. May be nil.
	Event func(m i18n.Message)
}

func (c *Config) event(id string, kv ...any) {
	if c.Event != nil {
		c.Event(i18n.M(id, kv...))
	}
}

// Session is an established BGP session.
type Session struct {
	cfg  Config
	conn net.Conn
	wmu  sync.Mutex

	Peer          *Open
	Hold          time.Duration // negotiated
	KeepaliveIntv time.Duration
	FourOctetAS   bool
	ExtendedMsg   bool
	MaxMsgLen     int
	EstablishedNs int64

	rxUpdates  atomic.Int64
	rxMessages atomic.Int64
	lastRx     atomic.Int64

	closeOnce sync.Once
	done      chan struct{}
	errMu     sync.Mutex
	err       error
}

// Establish connects (or waits for a connection) and runs the OPEN /
// KEEPALIVE exchange until the session is Established.
func Establish(ctx context.Context, cfg Config) (*Session, error) {
	if cfg.PeerPort == 0 {
		cfg.PeerPort = 179
	}
	if cfg.HoldTime == 0 {
		cfg.HoldTime = 90 * time.Second
	}
	if cfg.Keepalive == 0 {
		cfg.Keepalive = cfg.HoldTime / 3
	}
	if cfg.ExtendedMessage == "" {
		cfg.ExtendedMessage = "auto"
	}
	if !cfg.RouterID.Is4() {
		return nil, i18n.New("err.bgp.router_id")
	}
	if len(cfg.Families) == 0 {
		return nil, i18n.New("err.bgp.no_family")
	}
	var conn net.Conn
	var err error
	if cfg.Passive {
		conn, err = accept(ctx, &cfg)
	} else {
		conn, err = dial(ctx, &cfg)
	}
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetWriteBuffer(8 << 20)
		_ = tc.SetReadBuffer(4 << 20)
	}
	s := &Session{cfg: cfg, conn: conn, done: make(chan struct{}), MaxMsgLen: MaxMsgLen}
	if err := s.handshake(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	s.EstablishedNs = clock.Now()
	s.lastRx.Store(clock.Now())
	cfg.event("ev.bgp.established", "peer", cfg.PeerAddr, "as", strconv.FormatUint(uint64(s.Peer.AS), 10), "hold", s.Hold,
		"four_octet", s.FourOctetAS, "extmsg", s.ExtendedMsg, "families", fmt.Sprint(s.Peer.Families))
	go s.readLoop()
	if s.Hold > 0 {
		go s.timerLoop()
	}
	return s, nil
}

func dial(ctx context.Context, cfg *Config) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	if cfg.LocalAddr.IsValid() {
		d.LocalAddr = &net.TCPAddr{IP: cfg.LocalAddr.AsSlice(), Zone: cfg.LocalAddr.Zone()}
	}
	addr := net.JoinHostPort(cfg.PeerAddr.String(), strconv.Itoa(cfg.PeerPort))
	for attempt := 1; ; attempt++ {
		cfg.event("ev.bgp.connecting", "addr", addr, "attempt", attempt)
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			return c, nil
		}
		cfg.event("ev.bgp.connect_failed", "err", err)
		select {
		case <-ctx.Done():
			return nil, i18n.New("err.bgp.connect_aborted", "err", ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
}

func accept(ctx context.Context, cfg *Config) (net.Conn, error) {
	laddr := net.JoinHostPort(cfg.LocalAddr.String(), "179")
	if !cfg.LocalAddr.IsValid() {
		laddr = ":179"
	}
	ln, err := net.Listen("tcp", laddr)
	if err != nil {
		return nil, i18n.New("err.bgp.listen", "err", err)
	}
	defer ln.Close()
	cfg.event("ev.bgp.listening", "addr", laddr, "peer", cfg.PeerAddr)
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil, i18n.New("err.bgp.connect_aborted", "err", ctx.Err())
			}
			return nil, err
		}
		ra, _ := netip.ParseAddrPort(c.RemoteAddr().String())
		if ra.Addr().Unmap() != cfg.PeerAddr.Unmap() {
			cfg.event("ev.bgp.rejected", "addr", ra.Addr())
			c.Close()
			continue
		}
		return c, nil
	}
}

func (s *Session) handshake(ctx context.Context) error {
	cfg := s.cfg
	advExt := cfg.ExtendedMessage != "off"
	hold := uint16(cfg.HoldTime / time.Second)
	deadline := time.Now().Add(60 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = s.conn.SetDeadline(deadline)
	// Abort a pending read or write when ctx is cancelled (a stop while the
	// peer accepted TCP but does not answer). The mutex keeps the callback
	// from touching the connection once the handshake has returned.
	var mu sync.Mutex
	finished := false
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		if !finished {
			_ = s.conn.SetDeadline(time.Now())
		}
		mu.Unlock()
	})
	defer func() {
		stop()
		mu.Lock()
		finished = true
		mu.Unlock()
		_ = s.conn.SetDeadline(time.Time{})
	}()

	if _, err := s.conn.Write(EncodeOpen(cfg.LocalAS, hold, cfg.RouterID, cfg.Families, advExt)); err != nil {
		return i18n.New("err.bgp.open_send", "err", err)
	}
	typ, body, err := s.readMsg()
	if err != nil {
		return i18n.New("err.bgp.open_recv", "err", err)
	}
	if typ == MsgNotification {
		return decodeNotif(body)
	}
	if typ != MsgOpen {
		s.notify(ErrFSM, 0)
		return i18n.New("err.bgp.unexpected_before_open", "type", int(typ))
	}
	o, err := DecodeOpen(body)
	if err != nil {
		s.notify(ErrOpen, 0)
		return err
	}
	if o.Version != defaultVersion {
		s.notify(ErrOpen, 1)
		return i18n.New("err.bgp.version", "version", int(o.Version))
	}
	if cfg.PeerAS != 0 && o.AS != cfg.PeerAS {
		s.notify(ErrOpen, SubBadPeerAS)
		return i18n.New("err.bgp.peer_as", "got", strconv.FormatUint(uint64(o.AS), 10), "want", strconv.FormatUint(uint64(cfg.PeerAS), 10))
	}
	if o.HoldTime == 1 || o.HoldTime == 2 {
		s.notify(ErrOpen, SubUnacceptHold)
		return i18n.New("err.bgp.hold_time", "hold", int(o.HoldTime))
	}
	s.Peer = o
	h := min(hold, o.HoldTime)
	s.Hold = time.Duration(h) * time.Second
	s.KeepaliveIntv = min(cfg.Keepalive, s.Hold/3)
	s.FourOctetAS = o.FourOctetAS
	s.ExtendedMsg = advExt && o.ExtendedMsg
	if cfg.ExtendedMessage == "on" && !s.ExtendedMsg {
		s.notify(ErrCease, 0)
		return i18n.New("err.bgp.no_extmsg")
	}
	if s.ExtendedMsg {
		s.MaxMsgLen = MaxExtMsgLen
	}
	for _, f := range cfg.Families {
		found := len(o.Families) == 0 && f == IPv4Unicast // no MP caps: IPv4 implied
		for _, pf := range o.Families {
			found = found || pf == f
		}
		if !found {
			cfg.event("ev.bgp.family_not_advertised", "family", f)
		}
	}
	if _, err := s.conn.Write(EncodeKeepalive()); err != nil {
		return i18n.New("err.bgp.keepalive_send", "err", err)
	}
	for {
		typ, body, err = s.readMsg()
		if err != nil {
			return i18n.New("err.bgp.keepalive_recv", "err", err)
		}
		switch typ {
		case MsgKeepalive:
			return nil
		case MsgNotification:
			return decodeNotif(body)
		case MsgUpdate:
			// Some peers send UPDATEs right after their KEEPALIVE; counted later.
			s.rxUpdates.Add(1)
			return nil
		default:
			s.notify(ErrFSM, 0)
			return i18n.New("err.bgp.unexpected_openconfirm", "type", int(typ))
		}
	}
}

func decodeNotif(body []byte) error {
	if len(body) < 2 {
		return &NotificationError{}
	}
	return &NotificationError{Code: body[0], Subcode: body[1]}
}

func (s *Session) readMsg() (byte, []byte, error) {
	var hdr [HeaderLen]byte
	if _, err := io.ReadFull(s.conn, hdr[:]); err != nil {
		return 0, nil, err
	}
	for i := 0; i < 16; i++ {
		if hdr[i] != 0xff {
			s.notify(ErrMsgHeader, 1)
			return 0, nil, i18n.New("err.bgp.marker")
		}
	}
	l := int(binary.BigEndian.Uint16(hdr[16:]))
	max := MaxMsgLen
	if s.ExtendedMsg {
		max = MaxExtMsgLen
	}
	if l < HeaderLen || l > max {
		s.notify(ErrMsgHeader, SubBadMsgLength)
		return 0, nil, i18n.New("err.bgp.length", "length", l)
	}
	body := make([]byte, l-HeaderLen)
	if _, err := io.ReadFull(s.conn, body); err != nil {
		return 0, nil, err
	}
	return hdr[18], body, nil
}

func (s *Session) notify(code, sub uint8) {
	s.wmu.Lock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, _ = s.conn.Write(EncodeNotification(code, sub, nil))
	_ = s.conn.SetWriteDeadline(time.Time{})
	s.wmu.Unlock()
}

func (s *Session) readLoop() {
	for {
		typ, body, err := s.readMsg()
		if err != nil {
			s.fail(i18n.New("err.bgp.session_lost", "err", err))
			return
		}
		s.lastRx.Store(clock.Now())
		s.rxMessages.Add(1)
		switch typ {
		case MsgUpdate:
			s.rxUpdates.Add(1)
		case MsgNotification:
			s.fail(decodeNotif(body))
			return
		case MsgOpen:
			s.notify(ErrFSM, 0)
			s.fail(i18n.New("err.bgp.open_established"))
			return
		}
	}
}

func (s *Session) timerLoop() {
	kt := time.NewTicker(s.KeepaliveIntv)
	defer kt.Stop()
	ht := time.NewTicker(time.Second)
	defer ht.Stop()
	ka := EncodeKeepalive()
	for {
		select {
		case <-s.done:
			return
		case <-kt.C:
			// A dedicated timer so that KEEPALIVEs are not delayed by the
			// bulk UPDATE write (it releases the lock between chunks).
			s.wmu.Lock()
			_, err := s.conn.Write(ka)
			s.wmu.Unlock()
			if err != nil {
				s.fail(i18n.New("err.bgp.keepalive_send", "err", err))
				return
			}
		case <-ht.C:
			if time.Duration(clock.Now()-s.lastRx.Load()) > s.Hold {
				s.notify(ErrHoldTimer, 0)
				s.fail(i18n.New("err.bgp.hold_expired"))
				return
			}
		}
	}
}

func (s *Session) fail(err error) {
	s.closeOnce.Do(func() {
		s.errMu.Lock()
		s.err = err
		s.errMu.Unlock()
		s.cfg.event("ev.bgp.session_ended", "err", err)
		s.conn.Close()
		close(s.done)
	})
}

// Done is closed when the session goes down.
func (s *Session) Done() <-chan struct{} { return s.done }

// Err returns the reason the session went down (nil while up).
func (s *Session) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

// RxUpdates returns the number of UPDATE messages received from the DUT.
func (s *Session) RxUpdates() int64 { return s.rxUpdates.Load() }

// WriteChunk is the size of one write while streaming pre-built UPDATEs.
const WriteChunk = 256 << 10

// WriteStream writes a pre-built message stream. The stream is written in
// chunks cut at message boundaries so the keepalive timer can interleave.
// It returns the monotonic time when the last byte was handed to the kernel.
func (s *Session) WriteStream(st *Stream) (int64, error) {
	return s.WriteStreamContext(context.Background(), st, nil)
}

// WriteStreamContext is WriteStream that stops at a chunk boundary (so the
// stream stays at a message boundary) when ctx is done, returning ctx's
// error. When sent is not nil, the number of prefixes of the messages
// written so far is added to it after each chunk.
func (s *Session) WriteStreamContext(ctx context.Context, st *Stream, sent *atomic.Int64) (int64, error) {
	buf := st.Buf
	msg := 0
	for len(buf) > 0 {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, prefixes := 0, int64(0)
		for n < len(buf) {
			l := int(binary.BigEndian.Uint16(buf[n+16:]))
			if n > 0 && n+l > WriteChunk {
				break
			}
			n += l
			if msg < len(st.Counts) {
				prefixes += int64(st.Counts[msg])
			}
			msg++
		}
		s.wmu.Lock()
		_, err := s.conn.Write(buf[:n])
		s.wmu.Unlock()
		if err != nil {
			if e := s.Err(); e != nil {
				return 0, e
			}
			return 0, i18n.New("err.bgp.update_send", "err", err)
		}
		if sent != nil {
			sent.Add(prefixes)
		}
		buf = buf[n:]
	}
	return clock.Now(), nil
}

// Close shuts the session down; with notify it first sends
// NOTIFICATION Cease / Administrative Shutdown.
func (s *Session) Close(notify bool) {
	select {
	case <-s.done:
		return
	default:
	}
	if notify {
		s.notify(ErrCease, SubAdminShutdown)
		s.fail(&NotificationError{Code: ErrCease, Subcode: SubAdminShutdown, Sent: true})
		return
	}
	s.fail(i18n.New("err.bgp.closed"))
}
