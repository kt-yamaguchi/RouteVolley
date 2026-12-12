//go:build linux

package netcfg

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Minimal rtnetlink client (no ip command): links, addresses, VLAN and veth
// creation, network namespace moves, and dumps of links, addresses and
// default routes. The routing table is only read.

const (
	iflaLink      = 5
	iflaMaster    = 10
	iflaOperstate = 16
	iflaLinkinfo  = 18
	iflaNetNSFD   = 28
	infoKind      = 1
	infoData      = 2
	vlanID        = 1
	vethInfoPeer  = 1
	ifaFlags      = 8
	ifaFNoDAD     = 0x02
	ifaFPermanent = 0x80
	rtaOIF        = 4
	rtaMultipath  = 9
	rtaTable      = 15
	rtTableLocal  = 255
	rtnUnicast    = 1
)

// NL is a netlink route socket.
type NL struct {
	fd  int
	seq uint32
}

// OpenNL opens a netlink route socket in the current network namespace.
func OpenNL() (*NL, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &NL{fd: fd}, nil
}

// Close closes the socket.
func (n *NL) Close() error { return syscall.Close(n.fd) }

func nlattr(t uint16, v []byte) []byte {
	l := 4 + len(v)
	b := make([]byte, (l+3)&^3)
	binary.LittleEndian.PutUint16(b, uint16(l))
	binary.LittleEndian.PutUint16(b[2:], t)
	copy(b[4:], v)
	return b
}

func cstr(s string) []byte { return append([]byte(s), 0) }

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

func ifinfo(index int32, flags, change uint32) []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[4:], uint32(index))
	binary.LittleEndian.PutUint32(b[8:], flags)
	binary.LittleEndian.PutUint32(b[12:], change)
	return b
}

func (n *NL) req(typ, flags uint16, body []byte) error {
	n.seq++
	msg := make([]byte, 16, 16+len(body))
	binary.LittleEndian.PutUint32(msg, uint32(16+len(body)))
	binary.LittleEndian.PutUint16(msg[4:], typ)
	binary.LittleEndian.PutUint16(msg[6:], flags|syscall.NLM_F_REQUEST|syscall.NLM_F_ACK)
	binary.LittleEndian.PutUint32(msg[8:], n.seq)
	msg = append(msg, body...)
	if err := syscall.Sendto(n.fd, msg, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 16384)
	for {
		k, _, err := syscall.Recvfrom(n.fd, buf, 0)
		if err != nil {
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:k])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if m.Header.Seq != n.seq || m.Header.Type != syscall.NLMSG_ERROR {
				continue
			}
			if e := int32(binary.LittleEndian.Uint32(m.Data)); e != 0 {
				return syscall.Errno(-e)
			}
			return nil
		}
	}
}

// CreateVeth creates a veth pair.
func (n *NL) CreateVeth(a, b string) error {
	peer := append(ifinfo(0, 0, 0), nlattr(syscall.IFLA_IFNAME, cstr(b))...)
	info := append(nlattr(infoKind, cstr("veth")), nlattr(infoData, nlattr(vethInfoPeer, peer))...)
	body := append(ifinfo(0, 0, 0), nlattr(syscall.IFLA_IFNAME, cstr(a))...)
	body = append(body, nlattr(iflaLinkinfo, info)...)
	if err := n.req(syscall.RTM_NEWLINK, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, body); err != nil {
		return fmt.Errorf("veth %s/%s: %w", a, b, err)
	}
	return nil
}

// AddVLAN creates the VLAN subinterface name on the link parent.
func (n *NL) AddVLAN(name string, parent, vlan int) error {
	data := nlattr(vlanID, binary.LittleEndian.AppendUint16(nil, uint16(vlan)))
	info := append(nlattr(infoKind, cstr("vlan")), nlattr(infoData, data)...)
	body := append(ifinfo(0, 0, 0), nlattr(syscall.IFLA_IFNAME, cstr(name))...)
	body = append(body, nlattr(iflaLink, le32(uint32(parent)))...)
	body = append(body, nlattr(iflaLinkinfo, info)...)
	return n.req(syscall.RTM_NEWLINK, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, body)
}

// DeleteLink deletes the link named name.
func (n *NL) DeleteLink(name string) error {
	return n.req(syscall.RTM_DELLINK, 0, append(ifinfo(0, 0, 0), nlattr(syscall.IFLA_IFNAME, cstr(name))...))
}

// Up sets the link up.
func (n *NL) Up(index int) error {
	return n.req(syscall.RTM_NEWLINK, 0, ifinfo(int32(index), syscall.IFF_UP, syscall.IFF_UP))
}

// SetNS moves the link to the network namespace of nsfd.
func (n *NL) SetNS(index int, nsfd int) error {
	return n.req(syscall.RTM_NEWLINK, 0, append(ifinfo(int32(index), 0, 0), nlattr(iflaNetNSFD, le32(uint32(nsfd)))...))
}

func ifaddrmsg(index int, p netip.Prefix) []byte {
	fam := byte(syscall.AF_INET)
	if p.Addr().Is6() {
		fam = syscall.AF_INET6
	}
	b := []byte{fam, byte(p.Bits()), 0, 0}
	b = binary.LittleEndian.AppendUint32(b, uint32(index))
	a := p.Addr().AsSlice()
	b = append(b, nlattr(syscall.IFA_LOCAL, a)...)
	return append(b, nlattr(syscall.IFA_ADDRESS, a)...)
}

// AddAddr adds an address without duplicate address detection (IPv6).
func (n *NL) AddAddr(index int, p netip.Prefix) error {
	b := append(ifaddrmsg(index, p), nlattr(ifaFlags, le32(ifaFNoDAD))...)
	if err := n.req(syscall.RTM_NEWADDR, syscall.NLM_F_CREATE|syscall.NLM_F_REPLACE, b); err != nil {
		return fmt.Errorf("address %s: %w", p, err)
	}
	return nil
}

// DelAddr removes an address.
func (n *NL) DelAddr(index int, p netip.Prefix) error {
	if err := n.req(syscall.RTM_DELADDR, 0, ifaddrmsg(index, p)); err != nil {
		return fmt.Errorf("address %s: %w", p, err)
	}
	return nil
}

// attrs parses netlink attributes into type -> value (the last one wins).
func attrs(b []byte) map[uint16][]byte {
	out := map[uint16][]byte{}
	for len(b) >= 4 {
		l := int(binary.LittleEndian.Uint16(b[0:2]))
		t := binary.LittleEndian.Uint16(b[2:4]) & 0x3fff // without NLA_F_NESTED / NET_BYTEORDER
		if l < 4 || l > len(b) {
			break
		}
		out[t] = b[4:l]
		b = b[min((l+3)&^3, len(b)):]
	}
	return out
}

func dump(typ, family int) ([]syscall.NetlinkMessage, error) {
	b, err := syscall.NetlinkRIB(typ, family)
	if err != nil {
		return nil, err
	}
	return syscall.ParseNetlinkMessage(b)
}

// ReadSnapshot reads the links with their addresses and the default routes.
func ReadSnapshot() (*Snapshot, error) {
	s := &Snapshot{}
	msgs, err := dump(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return nil, fmt.Errorf("RTM_GETLINK: %w", err)
	}
	byIndex := map[int]int{}
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWLINK || len(m.Data) < 16 {
			continue
		}
		l := Link{Index: int(int32(binary.LittleEndian.Uint32(m.Data[4:8])))}
		flags := binary.LittleEndian.Uint32(m.Data[8:12])
		l.Up = flags&syscall.IFF_UP != 0
		l.Loopback = flags&syscall.IFF_LOOPBACK != 0
		a := attrs(m.Data[16:])
		l.Name = strings.TrimRight(string(a[syscall.IFLA_IFNAME]), "\x00")
		if v := a[syscall.IFLA_ADDRESS]; len(v) == 6 {
			l.MAC = fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", v[0], v[1], v[2], v[3], v[4], v[5])
		}
		if v := a[iflaLink]; len(v) == 4 {
			l.Parent = int(int32(binary.LittleEndian.Uint32(v)))
		}
		if v := a[iflaMaster]; len(v) == 4 {
			l.Master = int(int32(binary.LittleEndian.Uint32(v)))
		}
		if v := a[iflaOperstate]; len(v) == 1 {
			l.Oper = operState(v[0])
		}
		if li, ok := a[iflaLinkinfo]; ok {
			info := attrs(li)
			l.Kind = strings.TrimRight(string(info[infoKind]), "\x00")
			if l.Kind == "vlan" {
				if v := attrs(info[infoData])[vlanID]; len(v) == 2 {
					l.VLAN = int(binary.LittleEndian.Uint16(v))
				}
			}
		}
		if sp, err := os.ReadFile(filepath.Join("/sys/class/net", l.Name, "speed")); err == nil {
			if v := strings.TrimSpace(string(sp)); v != "" && v != "-1" {
				l.Speed = v + "Mb/s"
			}
		}
		l.Addrs = []Addr{}
		byIndex[l.Index] = len(s.Links)
		s.Links = append(s.Links, l)
	}
	if msgs, err = dump(syscall.RTM_GETADDR, syscall.AF_UNSPEC); err != nil {
		return nil, fmt.Errorf("RTM_GETADDR: %w", err)
	}
	for _, m := range msgs {
		if m.Header.Type != syscall.RTM_NEWADDR || len(m.Data) < 8 {
			continue
		}
		bits := int(m.Data[1])
		flags := uint32(m.Data[2])
		idx := int(int32(binary.LittleEndian.Uint32(m.Data[4:8])))
		a := attrs(m.Data[8:])
		if v := a[ifaFlags]; len(v) == 4 {
			flags = binary.LittleEndian.Uint32(v)
		}
		raw := a[syscall.IFA_LOCAL]
		if raw == nil {
			raw = a[syscall.IFA_ADDRESS]
		}
		ip, ok := netip.AddrFromSlice(raw)
		i, known := byIndex[idx]
		if !ok || !known {
			continue
		}
		s.Links[i].Addrs = append(s.Links[i].Addrs, Addr{Prefix: netip.PrefixFrom(ip, bits), Permanent: flags&ifaFPermanent != 0})
	}
	for _, fam := range []int{syscall.AF_INET, syscall.AF_INET6} {
		if msgs, err = dump(syscall.RTM_GETROUTE, fam); err != nil {
			return nil, fmt.Errorf("RTM_GETROUTE: %w", err)
		}
		for _, m := range msgs {
			if m.Header.Type != syscall.RTM_NEWROUTE || len(m.Data) < 12 {
				continue
			}
			d := m.Data
			if d[1] != 0 || d[7] != rtnUnicast { // dst_len, type
				continue
			}
			r := Route{V6: d[0] == syscall.AF_INET6, Proto: int(d[5]), Table: int(d[4])}
			a := attrs(d[12:])
			if v := a[rtaTable]; len(v) == 4 {
				r.Table = int(binary.LittleEndian.Uint32(v))
			}
			if r.Table == rtTableLocal {
				continue
			}
			if v := a[rtaOIF]; len(v) == 4 {
				r.OIFs = append(r.OIFs, int(int32(binary.LittleEndian.Uint32(v))))
			}
			for mp := a[rtaMultipath]; len(mp) >= 8; {
				l := int(binary.LittleEndian.Uint16(mp[0:2]))
				r.OIFs = append(r.OIFs, int(int32(binary.LittleEndian.Uint32(mp[4:8]))))
				if l < 8 || l > len(mp) {
					break
				}
				mp = mp[min((l+3)&^3, len(mp)):]
			}
			s.DefaultRoutes = append(s.DefaultRoutes, r)
		}
	}
	return s, nil
}

func operState(v byte) string {
	switch v {
	case 1:
		return "notpresent"
	case 2:
		return "down"
	case 3:
		return "lowerlayerdown"
	case 4:
		return "testing"
	case 5:
		return "dormant"
	case 6:
		return "up"
	}
	return "unknown"
}
