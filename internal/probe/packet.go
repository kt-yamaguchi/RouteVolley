// Package probe implements probe (measurement packet) transmission on port B
// and reception on port A (design ch.9).
package probe

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strconv"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Payload format (28 bytes, network byte order).
const (
	Magic          uint32 = 0x42475043 // "BGPC"
	PayloadVersion uint8  = 1
	PayloadLen            = 28
	FlagPrecheck   uint8  = 0x01

	offMagic    = 0
	offVersion  = 4
	offFlags    = 5
	offTestID   = 8
	offPrefixID = 12
	offSeq      = 16
	offTxTime   = 20
)

// Frame sizes without FCS. With an 802.1Q tag (VLAN) frames are VLANTagLen
// longer: 74 / 94 bytes (78 / 98 with FCS).
const (
	EthLen       = 14
	VLANTagLen   = 4
	IPv4HdrLen   = 20
	IPv6HdrLen   = 40
	UDPHdrLen    = 8
	FrameLenV4   = EthLen + IPv4HdrLen + UDPHdrLen + PayloadLen // 70 (+4 FCS = 74)
	FrameLenV6   = EthLen + IPv6HdrLen + UDPHdrLen + PayloadLen // 90 (+4 FCS = 94)
	payloadOffV4 = EthLen + IPv4HdrLen + UDPHdrLen
	payloadOffV6 = EthLen + IPv6HdrLen + UDPHdrLen

	etherTypeVLAN = 0x8100
)

// Payload is a decoded probe payload.
type Payload struct {
	Flags    uint8
	TestID   uint32
	PrefixID uint32
	Seq      uint32
	TxTimeNs int64
}

// PutPayload writes p into b (len >= PayloadLen).
func PutPayload(b []byte, p Payload) {
	binary.BigEndian.PutUint32(b[offMagic:], Magic)
	b[offVersion] = PayloadVersion
	b[offFlags] = p.Flags
	b[6], b[7] = 0, 0
	binary.BigEndian.PutUint32(b[offTestID:], p.TestID)
	binary.BigEndian.PutUint32(b[offPrefixID:], p.PrefixID)
	binary.BigEndian.PutUint32(b[offSeq:], p.Seq)
	binary.BigEndian.PutUint64(b[offTxTime:], uint64(p.TxTimeNs))
}

// Template is a pre-built probe frame. Write only patches the destination
// address, the variable payload fields and the checksums (design ch.9).
// With a VLAN the frame carries an 802.1Q tag and every offset after the
// Ethernet addresses moves by VLANTagLen.
type Template struct {
	V6     bool
	buf    [FrameLenV6 + VLANTagLen]byte
	length int
	ipOff  int // offset of the IP header
	payOff int // offset of the probe payload
	// partial one's-complement sums of the constant fields
	ipSum  uint32 // IPv4 header without dst and checksum
	udpSum uint32 // IPv6: pseudo header + UDP header + constant payload, without dst
}

// TemplateConfig describes the fixed fields of probe frames.
type TemplateConfig struct {
	SrcMAC, DstMAC net.HardwareAddr
	Src            netip.Addr // port B address of the family
	SrcPort        uint16
	DstPort        uint16
	TestID         uint32
	Flags          uint8
	TTL            uint8
	VLAN           int // 802.1Q VLAN ID, 0 = untagged
}

// NewTemplate builds a frame template for one address family.
func NewTemplate(c TemplateConfig) (*Template, error) {
	if len(c.SrcMAC) != 6 || len(c.DstMAC) != 6 {
		return nil, i18n.New("err.probe.bad_mac")
	}
	if !c.Src.IsValid() {
		return nil, i18n.New("err.probe.bad_src")
	}
	if c.TTL == 0 {
		c.TTL = 64
	}
	if c.VLAN < 0 || c.VLAN > 4094 {
		return nil, i18n.New("err.probe.bad_vlan", "vlan", strconv.Itoa(c.VLAN))
	}
	t := &Template{V6: c.Src.Is6(), ipOff: EthLen}
	b := t.buf[:]
	copy(b[0:6], c.DstMAC)
	copy(b[6:12], c.SrcMAC)
	if c.VLAN > 0 {
		binary.BigEndian.PutUint16(b[12:], etherTypeVLAN)
		binary.BigEndian.PutUint16(b[14:], uint16(c.VLAN)) // PCP 0, DEI 0
		t.ipOff += VLANTagLen
	}
	et := b[t.ipOff-2:]
	var udp []byte
	if !t.V6 {
		t.length = t.ipOff - EthLen + FrameLenV4
		t.payOff = t.ipOff + IPv4HdrLen + UDPHdrLen
		binary.BigEndian.PutUint16(et, 0x0800)
		ip := b[t.ipOff:]
		ip[0] = 0x45
		binary.BigEndian.PutUint16(ip[2:], IPv4HdrLen+UDPHdrLen+PayloadLen)
		binary.BigEndian.PutUint16(ip[6:], 0x4000) // DF
		ip[8] = c.TTL
		ip[9] = 17
		src := c.Src.As4()
		copy(ip[12:16], src[:])
		t.ipSum = sum16(ip[:10], 0)
		t.ipSum = sum16(ip[12:16], t.ipSum)
		udp = ip[IPv4HdrLen:]
	} else {
		t.length = t.ipOff - EthLen + FrameLenV6
		t.payOff = t.ipOff + IPv6HdrLen + UDPHdrLen
		binary.BigEndian.PutUint16(et, 0x86dd)
		ip := b[t.ipOff:]
		ip[0] = 0x60
		binary.BigEndian.PutUint16(ip[4:], UDPHdrLen+PayloadLen)
		ip[6] = 17
		ip[7] = c.TTL
		src := c.Src.As16()
		copy(ip[8:24], src[:])
		udp = ip[IPv6HdrLen:]
	}
	binary.BigEndian.PutUint16(udp[0:], c.SrcPort)
	binary.BigEndian.PutUint16(udp[2:], c.DstPort)
	binary.BigEndian.PutUint16(udp[4:], UDPHdrLen+PayloadLen)
	PutPayload(udp[UDPHdrLen:], Payload{Flags: c.Flags, TestID: c.TestID})
	if t.V6 {
		// pseudo header: src, (dst added per packet), length, next header
		s := sum16(b[t.ipOff+8:t.ipOff+24], 0)
		s += UDPHdrLen + PayloadLen + 17
		s = sum16(udp[0:6], s) // ports + length (checksum field excluded)
		s = sum16(udp[UDPHdrLen:UDPHdrLen+offPrefixID], s)
		t.udpSum = s
	}
	return t, nil
}

// Len returns the frame length (without FCS).
func (t *Template) Len() int { return t.length }

// Write builds a probe frame into dst (len >= Len()) and returns its length.
// dstAddr holds the probe address (first 4 bytes for IPv4). It does not
// allocate.
func (t *Template) Write(dst []byte, dstAddr *[16]byte, prefixID, seq uint32, txNs int64) int {
	n := t.length
	copy(dst[:n], t.buf[:n])
	if !t.V6 {
		ip := dst[t.ipOff:]
		copy(ip[16:20], dstAddr[:4])
		s := t.ipSum + uint32(binary.BigEndian.Uint16(dstAddr[0:])) + uint32(binary.BigEndian.Uint16(dstAddr[2:]))
		binary.BigEndian.PutUint16(ip[10:], ^fold(s))
		p := dst[t.payOff:]
		binary.BigEndian.PutUint32(p[offPrefixID:], prefixID)
		binary.BigEndian.PutUint32(p[offSeq:], seq)
		binary.BigEndian.PutUint64(p[offTxTime:], uint64(txNs))
		return n
	}
	ip := dst[t.ipOff:]
	copy(ip[24:40], dstAddr[:])
	p := dst[t.payOff:]
	binary.BigEndian.PutUint32(p[offPrefixID:], prefixID)
	binary.BigEndian.PutUint32(p[offSeq:], seq)
	binary.BigEndian.PutUint64(p[offTxTime:], uint64(txNs))
	s := sum16(dstAddr[:], t.udpSum)
	s = sum16(p[offPrefixID:PayloadLen], s)
	c := ^fold(s)
	if c == 0 {
		c = 0xffff
	}
	binary.BigEndian.PutUint16(ip[IPv6HdrLen+6:], c)
	return n
}

func sum16(b []byte, s uint32) uint32 {
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	return s
}

func fold(s uint32) uint16 {
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return uint16(s)
}

// Parsed is the result of parsing a received frame.
type Parsed struct {
	V6      bool
	Dst     [16]byte
	Payload Payload
}

// Parse errors.
var (
	ErrNotProbe = errors.New("not a probe")
	ErrVersion  = errors.New("unsupported payload version")
)

// ParseFrame parses an Ethernet frame and returns the probe payload if the
// frame is a RouteVolley probe addressed to UDP port dport. With vlan > 0
// only frames with one 802.1Q tag of that VLAN ID are probes; with vlan 0
// only untagged frames are.
func ParseFrame(f []byte, dport uint16, vlan int, out *Parsed) error {
	off := EthLen
	if vlan > 0 {
		if len(f) < EthLen+VLANTagLen || binary.BigEndian.Uint16(f[12:]) != etherTypeVLAN ||
			int(binary.BigEndian.Uint16(f[14:])&0x0fff) != vlan {
			return ErrNotProbe
		}
		off += VLANTagLen
	}
	if len(f) < off-EthLen+FrameLenV4 {
		return ErrNotProbe
	}
	var p []byte
	switch binary.BigEndian.Uint16(f[off-2:]) {
	case 0x0800:
		ip := f[off:]
		if ip[0] != 0x45 || ip[9] != 17 || binary.BigEndian.Uint16(ip[IPv4HdrLen+2:]) != dport {
			return ErrNotProbe
		}
		out.V6 = false
		copy(out.Dst[:4], ip[16:20])
		p = ip[IPv4HdrLen+UDPHdrLen:]
	case 0x86dd:
		if len(f) < off-EthLen+FrameLenV6 {
			return ErrNotProbe
		}
		ip := f[off:]
		if ip[6] != 17 || binary.BigEndian.Uint16(ip[IPv6HdrLen+2:]) != dport {
			return ErrNotProbe
		}
		out.V6 = true
		copy(out.Dst[:], ip[24:40])
		p = ip[IPv6HdrLen+UDPHdrLen:]
	default:
		return ErrNotProbe
	}
	if binary.BigEndian.Uint32(p[offMagic:]) != Magic {
		return ErrNotProbe
	}
	if p[offVersion] != PayloadVersion {
		return ErrVersion
	}
	out.Payload = Payload{
		Flags:    p[offFlags],
		TestID:   binary.BigEndian.Uint32(p[offTestID:]),
		PrefixID: binary.BigEndian.Uint32(p[offPrefixID:]),
		Seq:      binary.BigEndian.Uint32(p[offSeq:]),
		TxTimeNs: int64(binary.BigEndian.Uint64(p[offTxTime:])),
	}
	return nil
}
