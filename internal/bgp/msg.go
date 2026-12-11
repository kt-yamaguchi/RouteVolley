// Package bgp is a purpose-built BGP-4 speaker for RouteVolley (design ch.7).
//
// It supports eBGP only, 4-octet AS numbers (RFC 6793), MP-BGP for IPv6
// unicast (RFC 4760) and the Extended Message capability (RFC 8654). UPDATE
// messages are assembled before the test starts and written to the socket in
// one burst; UPDATEs received from the DUT are only counted.
package bgp

import (
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Message types.
const (
	MsgOpen         = 1
	MsgUpdate       = 2
	MsgNotification = 3
	MsgKeepalive    = 4
	MsgRouteRefresh = 5
)

// Sizes.
const (
	HeaderLen      = 19
	MaxMsgLen      = 4096
	MaxExtMsgLen   = 65535
	ASTrans        = 23456
	defaultVersion = 4
)

// Capability codes.
const (
	capMultiprotocol = 1
	capExtendedMsg   = 6
	capFourOctetAS   = 65
)

// AFI/SAFI.
const (
	AFIIPv4     = 1
	AFIIPv6     = 2
	SAFIUnicast = 1
)

// Family is an AFI/SAFI pair.
type Family struct {
	AFI  uint16
	SAFI uint8
}

var (
	IPv4Unicast = Family{AFIIPv4, SAFIUnicast}
	IPv6Unicast = Family{AFIIPv6, SAFIUnicast}
)

func (f Family) String() string {
	switch f {
	case IPv4Unicast:
		return "ipv4-unicast"
	case IPv6Unicast:
		return "ipv6-unicast"
	}
	return fmt.Sprintf("afi%d/safi%d", f.AFI, f.SAFI)
}

// Notification error codes used by RouteVolley.
const (
	ErrMsgHeader     = 1
	ErrOpen          = 2
	ErrUpdate        = 3
	ErrHoldTimer     = 4
	ErrFSM           = 5
	ErrCease         = 6
	SubBadPeerAS     = 2
	SubUnacceptHold  = 6
	SubBadMsgLength  = 2
	SubAdminShutdown = 2
)

// Open is a decoded OPEN message.
type Open struct {
	Version     uint8
	AS          uint32 // 4-octet AS if advertised, else the 2-octet field
	HoldTime    uint16
	RouterID    netip.Addr
	Families    []Family
	FourOctetAS bool
	ExtendedMsg bool
}

func header(buf []byte, typ byte, length int) {
	for i := 0; i < 16; i++ {
		buf[i] = 0xff
	}
	binary.BigEndian.PutUint16(buf[16:], uint16(length))
	buf[18] = typ
}

// EncodeOpen builds an OPEN message.
func EncodeOpen(as uint32, hold uint16, routerID netip.Addr, fams []Family, extMsg bool) []byte {
	var caps []byte
	for _, f := range fams {
		caps = append(caps, capMultiprotocol, 4, byte(f.AFI>>8), byte(f.AFI), 0, f.SAFI)
	}
	caps = append(caps, capFourOctetAS, 4, byte(as>>24), byte(as>>16), byte(as>>8), byte(as))
	if extMsg {
		caps = append(caps, capExtendedMsg, 0)
	}
	opt := append([]byte{2, byte(len(caps))}, caps...)
	n := HeaderLen + 10 + len(opt)
	b := make([]byte, n)
	header(b, MsgOpen, n)
	b[19] = defaultVersion
	as2 := uint16(ASTrans)
	if as <= 0xffff {
		as2 = uint16(as)
	}
	binary.BigEndian.PutUint16(b[20:], as2)
	binary.BigEndian.PutUint16(b[22:], hold)
	id := routerID.As4()
	copy(b[24:28], id[:])
	b[28] = byte(len(opt))
	copy(b[29:], opt)
	return b
}

// DecodeOpen parses an OPEN body (after the 19-byte header).
func DecodeOpen(body []byte) (*Open, error) {
	if len(body) < 10 {
		return nil, i18n.New("err.bgp.open_short")
	}
	o := &Open{
		Version:  body[0],
		AS:       uint32(binary.BigEndian.Uint16(body[1:])),
		HoldTime: binary.BigEndian.Uint16(body[3:]),
		RouterID: netip.AddrFrom4([4]byte(body[5:9])),
	}
	optLen := int(body[9])
	opt := body[10:]
	if len(opt) < optLen {
		return nil, i18n.New("err.bgp.open_optlen")
	}
	opt = opt[:optLen]
	for len(opt) >= 2 {
		typ, l := opt[0], int(opt[1])
		if len(opt) < 2+l {
			return nil, i18n.New("err.bgp.open_opt")
		}
		val := opt[2 : 2+l]
		opt = opt[2+l:]
		if typ != 2 {
			continue
		}
		for len(val) >= 2 {
			code, cl := val[0], int(val[1])
			if len(val) < 2+cl {
				return nil, i18n.New("err.bgp.capability")
			}
			cv := val[2 : 2+cl]
			val = val[2+cl:]
			switch code {
			case capMultiprotocol:
				if cl == 4 {
					o.Families = append(o.Families, Family{binary.BigEndian.Uint16(cv), cv[3]})
				}
			case capFourOctetAS:
				if cl == 4 {
					o.FourOctetAS = true
					o.AS = binary.BigEndian.Uint32(cv)
				}
			case capExtendedMsg:
				o.ExtendedMsg = true
			}
		}
	}
	return o, nil
}

// EncodeKeepalive builds a KEEPALIVE message.
func EncodeKeepalive() []byte {
	b := make([]byte, HeaderLen)
	header(b, MsgKeepalive, HeaderLen)
	return b
}

// EncodeNotification builds a NOTIFICATION message.
func EncodeNotification(code, sub uint8, data []byte) []byte {
	n := HeaderLen + 2 + len(data)
	b := make([]byte, n)
	header(b, MsgNotification, n)
	b[19], b[20] = code, sub
	copy(b[21:], data)
	return b
}

// NotificationError describes a received or sent NOTIFICATION.
type NotificationError struct {
	Code, Subcode uint8
	Sent          bool
}

func (e *NotificationError) Error() string { return e.Message().String() }

// Message returns the message of the error (i18n.Messager).
func (e *NotificationError) Message() i18n.Message {
	id := "err.bgp.notification_rx"
	if e.Sent {
		id = "err.bgp.notification_tx"
	}
	return i18n.M(id, "text", notificationText(e.Code, e.Subcode), "code", int(e.Code), "subcode", int(e.Subcode))
}

func notificationText(code, sub uint8) string {
	switch code {
	case ErrMsgHeader:
		return "Message Header Error"
	case ErrOpen:
		switch sub {
		case SubBadPeerAS:
			return "OPEN Message Error / Bad Peer AS"
		case SubUnacceptHold:
			return "OPEN Message Error / Unacceptable Hold Time"
		}
		return "OPEN Message Error"
	case ErrUpdate:
		return "UPDATE Message Error"
	case ErrHoldTimer:
		return "Hold Timer Expired"
	case ErrFSM:
		return "Finite State Machine Error"
	case ErrCease:
		switch sub {
		case 1:
			return "Cease / Maximum Number of Prefixes Reached"
		case 2:
			return "Cease / Administrative Shutdown"
		case 4:
			return "Cease / Administrative Reset"
		}
		return "Cease"
	}
	return "Unknown"
}
