//go:build linux

package probe

import (
	"errors"
	"net/netip"
	"os"
	"testing"

	"github.com/cilium/ebpf"
)

// TestXDPFilter runs the XDP program in the kernel (BPF_PROG_TEST_RUN) on
// probe and non-probe frames. The map is left empty and the "no socket"
// action is XDP_DROP, so XDP_DROP means the frame reached bpf_redirect_map
// and XDP_PASS means it was handed to the kernel. Needs root.
func TestXDPFilter(t *testing.T) {
	f, err := loadXDPFilter(4, 7747, 0, xdpDrop)
	if errors.Is(err, os.ErrPermission) || errors.Is(err, ebpf.ErrNotSupported) {
		t.Skipf("needs root and BPF support: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	tb := table(t)
	t4, t6 := templates(t, 1, 0)
	probe := func(tpl *Template, i int) []byte {
		var d [16]byte
		ProbeDst(&tb.Prefixes[i], &d)
		b := make([]byte, 128)
		return b[:tpl.Write(b, &d, uint32(i), 0, 0)]
	}
	v6 := tb.Len() - 1
	mod := func(b []byte, off int, v byte) []byte {
		c := append([]byte(nil), b...)
		c[off] = v
		return c
	}
	p4, p6 := probe(t4, 0), probe(t6, v6)
	otherPort, _ := NewTemplate(TemplateConfig{SrcMAC: macB, DstMAC: macA, Src: netip.MustParseAddr("198.51.100.1"),
		SrcPort: 7747, DstPort: 7748, TestID: 1})

	for _, tc := range []struct {
		name  string
		frame []byte
		want  uint32
	}{
		{"IPv4 probe", p4, xdpDrop},
		{"IPv6 probe", p6, xdpDrop},
		{"IPv4 other UDP port", probe(otherPort, 0), xdpPass},
		{"IPv4 bad magic", mod(p4, payloadOffV4, 'X'), xdpPass},
		{"IPv6 bad magic", mod(p6, payloadOffV6, 'X'), xdpPass},
		{"IPv4 TCP", mod(p4, EthLen+9, 6), xdpPass},
		{"IPv6 TCP", mod(p6, EthLen+6, 6), xdpPass},
		{"IPv4 with options", mod(p4, EthLen, 0x46), xdpPass},
		{"ARP", mod(p4, 13, 0x06), xdpPass},
		{"IPv4 truncated", p4[:payloadOffV4+3], xdpPass},
		{"IPv6 truncated", p6[:payloadOffV6+3], xdpPass},
		{"Ethernet header only", p4[:EthLen], xdpPass},
		{"IPv4 probe with a VLAN tag", vlanProbe(t, 100, false), xdpPass},
	} {
		got, err := f.prog.Run(&ebpf.RunOptions{Data: tc.frame})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: action %d, want %d", tc.name, got, tc.want)
		}
	}
}

func vlanProbe(t *testing.T, vlan int, v6 bool) []byte {
	tb := table(t)
	t4, t6 := vlanTemplates(t, 1, 0, vlan)
	tpl, i := t4, 0
	if v6 {
		tpl, i = t6, tb.Len()-1
	}
	var d [16]byte
	ProbeDst(&tb.Prefixes[i], &d)
	b := make([]byte, 128)
	return b[:tpl.Write(b, &d, uint32(i), 0, 0)]
}

// TestXDPFilterVLAN checks the program of a port with VLAN 100: only probes
// tagged with VLAN 100 are redirected. Needs root.
func TestXDPFilterVLAN(t *testing.T) {
	f, err := loadXDPFilter(4, 7747, 100, xdpDrop)
	if errors.Is(err, os.ErrPermission) || errors.Is(err, ebpf.ErrNotSupported) {
		t.Skipf("needs root and BPF support: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p4, p6 := vlanProbe(t, 100, false), vlanProbe(t, 100, true)
	mod := func(b []byte, off int, v byte) []byte {
		c := append([]byte(nil), b...)
		c[off] = v
		return c
	}
	off := EthLen + VLANTagLen
	for _, tc := range []struct {
		name  string
		frame []byte
		want  uint32
	}{
		{"IPv4 probe VLAN 100", p4, xdpDrop},
		{"IPv6 probe VLAN 100", p6, xdpDrop},
		{"IPv4 probe VLAN 100 with PCP 5", mod(p4, 14, 0xa0), xdpDrop},
		{"IPv4 probe VLAN 101", vlanProbe(t, 101, false), xdpPass},
		{"IPv4 probe VLAN 356 (100 + 256)", vlanProbe(t, 356, false), xdpPass},
		{"IPv6 probe VLAN 4094", vlanProbe(t, 4094, true), xdpPass},
		{"untagged IPv4 probe", vlanProbe(t, 0, false), xdpPass},
		{"untagged IPv6 probe", vlanProbe(t, 0, true), xdpPass},
		{"802.1ad outer tag", mod(mod(p4, 12, 0x88), 13, 0xa8), xdpPass},
		{"IPv4 bad magic", mod(p4, off+IPv4HdrLen+UDPHdrLen, 'X'), xdpPass},
		{"IPv6 TCP", mod(p6, off+6, 6), xdpPass},
		{"ARP in VLAN 100", mod(p4, 17, 0x06), xdpPass},
		{"truncated tag", p4[:EthLen+2], xdpPass},
		{"IPv4 truncated", p4[:off+IPv4HdrLen+UDPHdrLen+3], xdpPass},
	} {
		got, err := f.prog.Run(&ebpf.RunOptions{Data: tc.frame})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: action %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestXDPPassProgram checks that the program attached to the TX port hands
// every frame to the kernel. Needs root.
func TestXDPPassProgram(t *testing.T) {
	prog, err := loadXDPPassProgram()
	if errors.Is(err, os.ErrPermission) || errors.Is(err, ebpf.ErrNotSupported) {
		t.Skipf("needs root and BPF support: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer prog.Close()
	t4, _ := templates(t, 1, 0)
	var d [16]byte
	tb := table(t)
	ProbeDst(&tb.Prefixes[0], &d)
	b := make([]byte, 128)
	frame := b[:t4.Write(b, &d, 0, 0, 0)]
	for _, f := range [][]byte{frame, frame[:EthLen]} {
		got, err := prog.Run(&ebpf.RunOptions{Data: f})
		if err != nil {
			t.Fatal(err)
		}
		if got != xdpPass {
			t.Errorf("action %d, want XDP_PASS (%d)", got, xdpPass)
		}
	}
}
