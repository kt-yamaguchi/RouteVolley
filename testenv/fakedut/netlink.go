//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"syscall"
)

// Minimal rtnetlink client: veth creation, link up, namespace move, address.

type nl struct {
	fd  int
	seq uint32
}

func newNL() (*nl, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &nl{fd: fd}, nil
}

func attr(t uint16, v []byte) []byte {
	l := 4 + len(v)
	b := make([]byte, (l+3)&^3)
	binary.LittleEndian.PutUint16(b, uint16(l))
	binary.LittleEndian.PutUint16(b[2:], t)
	copy(b[4:], v)
	return b
}

func cstr(s string) []byte { return append([]byte(s), 0) }

func u32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

func ifinfo(index int32, flags, change uint32) []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[4:], uint32(index))
	binary.LittleEndian.PutUint32(b[8:], flags)
	binary.LittleEndian.PutUint32(b[12:], change)
	return b
}

func (n *nl) req(typ, flags uint16, body []byte) error {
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
	buf := make([]byte, 8192)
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

func (n *nl) createVeth(a, b string) error {
	peer := append(ifinfo(0, 0, 0), attr(syscall.IFLA_IFNAME, cstr(b))...)
	data := attr(1 /* VETH_INFO_PEER */, peer)
	info := append(attr(1 /* IFLA_INFO_KIND */, cstr("veth")), attr(2 /* IFLA_INFO_DATA */, data)...)
	body := append(ifinfo(0, 0, 0), attr(syscall.IFLA_IFNAME, cstr(a))...)
	body = append(body, attr(18 /* IFLA_LINKINFO */, info)...)
	if err := n.req(syscall.RTM_NEWLINK, syscall.NLM_F_CREATE|syscall.NLM_F_EXCL, body); err != nil {
		return fmt.Errorf("veth %s/%s: %w", a, b, err)
	}
	return nil
}

func (n *nl) deleteLink(name string) error {
	return n.req(syscall.RTM_DELLINK, 0, append(ifinfo(0, 0, 0), attr(syscall.IFLA_IFNAME, cstr(name))...))
}

func (n *nl) up(index int) error {
	return n.req(syscall.RTM_NEWLINK, 0, ifinfo(int32(index), syscall.IFF_UP, syscall.IFF_UP))
}

func (n *nl) setNS(index int, nsfd int) error {
	return n.req(syscall.RTM_NEWLINK, 0, append(ifinfo(int32(index), 0, 0), attr(28 /* IFLA_NET_NS_FD */, u32(uint32(nsfd)))...))
}

func (n *nl) addAddr(index int, p netip.Prefix) error {
	fam := byte(syscall.AF_INET)
	if p.Addr().Is6() {
		fam = syscall.AF_INET6
	}
	b := []byte{fam, byte(p.Bits()), 0, 0}
	b = binary.LittleEndian.AppendUint32(b, uint32(index))
	a := p.Addr().AsSlice()
	b = append(b, attr(syscall.IFA_LOCAL, a)...)
	b = append(b, attr(syscall.IFA_ADDRESS, a)...)
	b = append(b, attr(8 /* IFA_FLAGS */, u32(0x02 /* IFA_F_NODAD */))...)
	if err := n.req(syscall.RTM_NEWADDR, syscall.NLM_F_CREATE|syscall.NLM_F_REPLACE, b); err != nil {
		return fmt.Errorf("address %s: %w", p, err)
	}
	return nil
}
