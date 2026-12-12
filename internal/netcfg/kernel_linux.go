//go:build linux

package netcfg

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

var sysKernel kernel = linuxKernel{}

type linuxKernel struct{}

func (linuxKernel) snapshot() (*Snapshot, error) {
	s, err := ReadSnapshot()
	if err != nil {
		return nil, i18n.New("err.ports.read_kernel", "err", err)
	}
	return s, nil
}

func index(name string) (int, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return 0, err
	}
	return ifi.Index, nil
}

func (linuxKernel) exec(op Op) ([]i18n.Message, error) {
	if op.Kind == OpSysctl {
		return autoconfOff(op.Ifname)
	}
	n, err := OpenNL()
	if err != nil {
		return nil, err
	}
	defer n.Close()
	switch op.Kind {
	case OpDelVLAN:
		if err := n.DeleteLink(op.Ifname); err != nil {
			return nil, i18n.New("err.ports.op_vlan_del", "ifname", op.Ifname, "err", err)
		}
		return []i18n.Message{i18n.M("ev.ports.vlan_del", "ifname", op.Ifname)}, nil
	case OpAddVLAN:
		parent, err := index(op.Parent)
		if err == nil {
			err = n.AddVLAN(op.Ifname, parent, op.VLAN)
		}
		if err != nil {
			return nil, i18n.New("err.ports.op_vlan_add", "ifname", op.Ifname, "err", err)
		}
		return []i18n.Message{i18n.M("ev.ports.vlan_add", "ifname", op.Ifname, "vlan", strconv.Itoa(op.VLAN))}, nil
	case OpUp:
		idx, err := index(op.Ifname)
		if err == nil {
			err = n.Up(idx)
		}
		if err != nil {
			return nil, i18n.New("err.ports.op_up", "ifname", op.Ifname, "err", err)
		}
		return []i18n.Message{i18n.M("ev.ports.link_up", "ifname", op.Ifname)}, nil
	case OpDelAddr:
		idx, err := index(op.Ifname)
		if err == nil {
			err = n.DelAddr(idx, op.Prefix)
		}
		if err != nil {
			return nil, i18n.New("err.ports.op_addr_del", "ifname", op.Ifname, "addr", op.Prefix.String(), "err", err)
		}
		return []i18n.Message{i18n.M("ev.ports.addr_del", "ifname", op.Ifname, "addr", op.Prefix.String())}, nil
	case OpAddAddr:
		idx, err := index(op.Ifname)
		if err == nil {
			err = n.AddAddr(idx, op.Prefix)
		}
		if err != nil {
			return nil, i18n.New("err.ports.op_addr_add", "ifname", op.Ifname, "addr", op.Prefix.String(), "err", err)
		}
		return []i18n.Message{i18n.M("ev.ports.addr_add", "ifname", op.Ifname, "addr", op.Prefix.String())}, nil
	}
	return nil, nil
}

// autoconfOff turns IPv6 router advertisements and address
// autoconfiguration off on an interface (skipped when IPv6 is disabled).
func autoconfOff(ifname string) ([]i18n.Message, error) {
	var out []i18n.Message
	for _, key := range []string{"accept_ra", "autoconf"} {
		path := filepath.Join("/proc/sys/net/ipv6/conf", ifname, key)
		ch, err := SetSysctl(path, "0")
		if err != nil {
			return out, i18n.New("err.ports.op_sysctl", "path", path, "err", err)
		}
		if ch != nil {
			out = append(out, *ch)
		}
	}
	return out, nil
}

// SetSysctl writes val to a /proc/sys file when it differs and returns the
// change (nil when unchanged or when the file does not exist).
func SetSysctl(path, val string) (*i18n.Message, error) {
	old, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o := strings.TrimSpace(string(old))
	if o == val {
		return nil, nil
	}
	if err := os.WriteFile(path, []byte(val), 0o644); err != nil {
		return nil, err
	}
	m := i18n.M("ev.sysctl", "path", path, "old", o, "new", val)
	return &m, nil
}

// networkd reports whether systemd-networkd manages the link.
func (linuxKernel) networkd(index int) bool {
	f, err := os.Open(filepath.Join("/run/systemd/netif/links", strconv.Itoa(index)))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "ADMIN_STATE="); ok {
			return v != "unmanaged"
		}
	}
	return false
}

// ---- VLAN offloads (ethtool ioctl) ----------------------------------------

const (
	siocEthtool   = 0x8946
	ethtoolGFlags = 0x25
	ethtoolSFlags = 0x26
	ethFlagTxVLAN = 1 << 7
	ethFlagRxVLAN = 1 << 8
)

type ethtoolValue struct {
	cmd  uint32
	data uint32
}

type ifreqData struct {
	name [16]byte
	data unsafe.Pointer
	_    [16]byte
}

func ethtool(ifname string, v *ethtoolValue) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	ifr := &ifreqData{data: unsafe.Pointer(v)}
	copy(ifr.name[:15], ifname)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), siocEthtool, uintptr(unsafe.Pointer(ifr))); e != 0 {
		return e
	}
	return nil
}

// RxVLANOffload reports whether the NIC strips VLAN tags on receive
// (rx-vlan-offload, ETH_FLAG_RXVLAN). XDP does not see stripped tags.
func RxVLANOffload(ifname string) (bool, error) {
	v := &ethtoolValue{cmd: ethtoolGFlags}
	if err := ethtool(ifname, v); err != nil {
		return false, err
	}
	return v.data&ethFlagRxVLAN != 0, nil
}

// DisableRxVLANOffload turns rx-vlan-offload off. changed is false when it
// was already off. It fails when the NIC cannot turn it off.
func DisableRxVLANOffload(ifname string) (changed bool, err error) {
	return clearFlag(ifname, ethFlagRxVLAN)
}

// DisableTxVLANOffload turns tx-vlan-offload off, so that the kernel writes
// the VLAN tag into the frame. testenv uses it on the DUT side veths: with
// the offload, the tag travels as packet metadata and the XDP program on the
// tester side does not see it.
func DisableTxVLANOffload(ifname string) (changed bool, err error) {
	return clearFlag(ifname, ethFlagTxVLAN)
}

// clearFlag turns off one of the legacy ethtool flags (ETHTOOL_GFLAGS) and
// checks that it is off afterwards.
func clearFlag(ifname string, flag uint32) (changed bool, err error) {
	v := &ethtoolValue{cmd: ethtoolGFlags}
	if err := ethtool(ifname, v); err != nil {
		return false, err
	}
	if v.data&flag == 0 {
		return false, nil
	}
	s := &ethtoolValue{cmd: ethtoolSFlags, data: v.data &^ flag}
	if err := ethtool(ifname, s); err != nil {
		return false, err
	}
	if err := ethtool(ifname, v); err != nil {
		return false, err
	}
	if v.data&flag != 0 {
		return false, syscall.EOPNOTSUPP
	}
	return true, nil
}
