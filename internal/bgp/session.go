package bgp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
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
	Event func(msg string)
}

func (c *Config) event(format string, a ...any) {
	if c.Event != nil {
		c.Event(fmt.Sprintf(format, a...))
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
		return nil, errors.New("ルータIDはIPv4形式で指定してください")
	}
	if len(cfg.Families) == 0 {
		return nil, errors.New("アドレスファミリが指定されていません")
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
	cfg.event("BGPセッション確立 peer=%s AS%d hold=%s 4octetAS=%v extmsg=%v families=%v",
		cfg.PeerAddr, s.Peer.AS, s.Hold, s.FourOctetAS, s.ExtendedMsg, s.Peer.Families)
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
		cfg.event("BGP接続試行 %s（%d回目）", addr, attempt)
		c, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			return c, nil
		}
		cfg.event("BGP接続失敗: %v", err)
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("BGP接続待ちを中断しました: %w", ctx.Err())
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
		return nil, fmt.Errorf("BGPの待ち受けに失敗しました: %w", err)
	}
	defer ln.Close()
	cfg.event("BGP接続待ち %s（DUT %s から）", laddr, cfg.PeerAddr)
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("BGP接続待ちを中断しました: %w", ctx.Err())
			}
			return nil, err
		}
		ra, _ := netip.ParseAddrPort(c.RemoteAddr().String())
		if ra.Addr().Unmap() != cfg.PeerAddr.Unmap() {
			cfg.event("想定外のアドレス %s からの接続を拒否しました", ra.Addr())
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
	defer s.conn.SetDeadline(time.Time{})

	if _, err := s.conn.Write(EncodeOpen(cfg.LocalAS, hold, cfg.RouterID, cfg.Families, advExt)); err != nil {
		return fmt.Errorf("OPEN送信失敗: %w", err)
	}
	typ, body, err := s.readMsg()
	if err != nil {
		return fmt.Errorf("OPEN受信失敗: %w", err)
	}
	if typ == MsgNotification {
		return decodeNotif(body)
	}
	if typ != MsgOpen {
		s.notify(ErrFSM, 0)
		return fmt.Errorf("OPENを待っている間にタイプ%dのメッセージを受信しました", typ)
	}
	o, err := DecodeOpen(body)
	if err != nil {
		s.notify(ErrOpen, 0)
		return err
	}
	if o.Version != defaultVersion {
		s.notify(ErrOpen, 1)
		return fmt.Errorf("BGPバージョン %d には対応していません", o.Version)
	}
	if cfg.PeerAS != 0 && o.AS != cfg.PeerAS {
		s.notify(ErrOpen, SubBadPeerAS)
		return fmt.Errorf("DUTのAS番号が設定と異なります（受信 AS%d、設定 AS%d）", o.AS, cfg.PeerAS)
	}
	if o.HoldTime == 1 || o.HoldTime == 2 {
		s.notify(ErrOpen, SubUnacceptHold)
		return fmt.Errorf("DUTのHold Time %d秒は受け付けられません", o.HoldTime)
	}
	s.Peer = o
	h := min(hold, o.HoldTime)
	s.Hold = time.Duration(h) * time.Second
	s.KeepaliveIntv = min(cfg.Keepalive, s.Hold/3)
	s.FourOctetAS = o.FourOctetAS
	s.ExtendedMsg = advExt && o.ExtendedMsg
	if cfg.ExtendedMessage == "on" && !s.ExtendedMsg {
		s.notify(ErrCease, 0)
		return errors.New("DUTがExtended Message（RFC 8654）に対応していません")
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
			cfg.event("警告: DUTが %s をOPENで広告していません", f)
		}
	}
	if _, err := s.conn.Write(EncodeKeepalive()); err != nil {
		return fmt.Errorf("KEEPALIVE送信失敗: %w", err)
	}
	for {
		typ, body, err = s.readMsg()
		if err != nil {
			return fmt.Errorf("KEEPALIVE受信失敗: %w", err)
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
			return fmt.Errorf("OpenConfirm状態でタイプ%dのメッセージを受信しました", typ)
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
			return 0, nil, errors.New("BGPヘッダのマーカーが不正です")
		}
	}
	l := int(binary.BigEndian.Uint16(hdr[16:]))
	max := MaxMsgLen
	if s.ExtendedMsg {
		max = MaxExtMsgLen
	}
	if l < HeaderLen || l > max {
		s.notify(ErrMsgHeader, SubBadMsgLength)
		return 0, nil, fmt.Errorf("BGPメッセージ長 %d が不正です", l)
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
			s.fail(fmt.Errorf("セッション断: %w", err))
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
			s.fail(errors.New("Established状態でOPENを受信しました"))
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
				s.fail(fmt.Errorf("KEEPALIVE送信失敗: %w", err))
				return
			}
		case <-ht.C:
			if time.Duration(clock.Now()-s.lastRx.Load()) > s.Hold {
				s.notify(ErrHoldTimer, 0)
				s.fail(errors.New("Hold Timerが満了しました（DUTからの受信が途絶えました）"))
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
		s.cfg.event("BGPセッション終了: %v", err)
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
	buf := st.Buf
	for len(buf) > 0 {
		n := 0
		for n < len(buf) {
			l := int(binary.BigEndian.Uint16(buf[n+16:]))
			if n > 0 && n+l > WriteChunk {
				break
			}
			n += l
		}
		s.wmu.Lock()
		_, err := s.conn.Write(buf[:n])
		s.wmu.Unlock()
		if err != nil {
			if e := s.Err(); e != nil {
				return 0, e
			}
			return 0, fmt.Errorf("UPDATE送信失敗: %w", err)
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
	s.fail(errors.New("セッションを閉じました"))
}
