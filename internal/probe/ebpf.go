//go:build linux

package probe

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/link"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// The XDP filter that redirects probe packets to the AF_XDP sockets. It is
// written with cilium/ebpf's assembler (no clang needed at build time) and
// loaded and attached (as a BPF link) with cilium/ebpf.

const (
	xdpDrop = 1
	xdpPass = 2

	// struct xdp_md offsets
	xdpMdData         = 0
	xdpMdDataEnd      = 4
	xdpMdRxQueueIndex = 16

	xsksMapSymbol = "rv_xsks"
)

// probeXDPInstructions returns the XDP program: UDP to dport carrying the
// probe magic is redirected to the AF_XDP socket of the receive queue;
// everything else (BGP/TCP, ARP, ND, ...) goes to the kernel with XDP_PASS.
// With vlan > 0 only probes with one 802.1Q tag of that VLAN ID are
// redirected (untagged probes and other VLANs pass); with vlan 0 only
// untagged probes are. noSocket is the action when the queue has no socket
// in the map (XDP_PASS in production; tests use XDP_DROP to see that the
// redirect was reached).
func probeXDPInstructions(dport uint16, vlan int, noSocket int32) asm.Instructions {
	port := int32(htons(dport))                                                // loaded as little-endian u16
	magic := int32(binary.LittleEndian.Uint32([]byte{0x42, 0x47, 0x50, 0x43})) // "BGPC"
	const (
		ctx, data, end, p, v = asm.R6, asm.R2, asm.R3, asm.R4, asm.R5
	)
	l2 := int16(EthLen) // offset of the IP header
	insns := asm.Instructions{
		asm.Mov.Reg(ctx, asm.R1),
		asm.LoadMem(data, asm.R1, xdpMdData, asm.Word),
		asm.LoadMem(end, asm.R1, xdpMdDataEnd, asm.Word),
	}
	if vlan > 0 {
		// one 802.1Q tag with the VLAN ID (TCI loaded as little-endian u16:
		// the VLAN ID bits are 0xff0f)
		l2 += VLANTagLen
		insns = append(insns,
			asm.Mov.Reg(p, data),
			asm.Add.Imm(p, int32(l2)),
			asm.JGT.Reg(p, end, "pass"),
			asm.LoadMem(v, data, 12, asm.Half),
			asm.JNE.Imm(v, int32(htons(etherTypeVLAN)), "pass"),
			asm.LoadMem(v, data, 14, asm.Half),
			asm.And.Imm(v, 0xff0f),
			asm.JNE.Imm(v, int32(htons(uint16(vlan))), "pass"),
		)
	} else {
		insns = append(insns,
			asm.Mov.Reg(p, data),
			asm.Add.Imm(p, EthLen),
			asm.JGT.Reg(p, end, "pass"),
		)
	}
	payV4 := l2 + IPv4HdrLen + UDPHdrLen
	payV6 := l2 + IPv6HdrLen + UDPHdrLen
	return append(insns,
		asm.LoadMem(v, data, l2-2, asm.Half),
		asm.JEq.Imm(v, int32(htons(0x0800)), "v4"),
		asm.JEq.Imm(v, int32(htons(0x86dd)), "v6"),
		asm.Ja.Label("pass"),

		// IPv4 without options, UDP to dport, payload starting with the magic
		asm.Mov.Reg(p, data).WithSymbol("v4"),
		asm.Add.Imm(p, int32(payV4)+4),
		asm.JGT.Reg(p, end, "pass"),
		asm.LoadMem(v, data, l2, asm.Byte),
		asm.JNE.Imm(v, 0x45, "pass"),
		asm.LoadMem(v, data, l2+9, asm.Byte),
		asm.JNE.Imm(v, 17, "pass"),
		asm.LoadMem(v, data, l2+IPv4HdrLen+2, asm.Half),
		asm.JNE.Imm(v, port, "pass"),
		asm.LoadMem(v, data, payV4, asm.Word),
		asm.JNE.Imm(v, magic, "pass"),
		asm.Ja.Label("redirect"),

		// IPv6 with UDP as the next header
		asm.Mov.Reg(p, data).WithSymbol("v6"),
		asm.Add.Imm(p, int32(payV6)+4),
		asm.JGT.Reg(p, end, "pass"),
		asm.LoadMem(v, data, l2+6, asm.Byte),
		asm.JNE.Imm(v, 17, "pass"),
		asm.LoadMem(v, data, l2+IPv6HdrLen+2, asm.Half),
		asm.JNE.Imm(v, port, "pass"),
		asm.LoadMem(v, data, payV6, asm.Word),
		asm.JNE.Imm(v, magic, "pass"),

		// bpf_redirect_map(&rv_xsks, ctx->rx_queue_index, noSocket)
		asm.LoadMem(asm.R2, ctx, xdpMdRxQueueIndex, asm.Word).WithSymbol("redirect"),
		asm.LoadMapPtr(asm.R1, 0).WithReference(xsksMapSymbol),
		asm.Mov.Imm(asm.R3, noSocket),
		asm.FnRedirectMap.Call(),
		asm.Return(),

		asm.Mov.Imm(asm.R0, xdpPass).WithSymbol("pass"),
		asm.Return(),
	)
}

// xdpFilter is the loaded XSKMAP and XDP program (not yet attached).
type xdpFilter struct {
	xsks *ebpf.Map
	prog *ebpf.Program
}

func loadXDPFilter(queues int, dport uint16, vlan int, noSocket int32) (*xdpFilter, error) {
	m, err := ebpf.NewMap(&ebpf.MapSpec{
		Name:       xsksMapSymbol,
		Type:       ebpf.XSKMap,
		KeySize:    4,
		ValueSize:  4,
		MaxEntries: uint32(queues),
	})
	if err != nil {
		return nil, i18n.New("err.probe.xskmap_create", "err", err)
	}
	insns := probeXDPInstructions(dport, vlan, noSocket)
	if err := insns.AssociateMap(xsksMapSymbol, m); err != nil {
		m.Close()
		return nil, err
	}
	prog, err := ebpf.NewProgram(&ebpf.ProgramSpec{
		Name:         "rv_probe",
		Type:         ebpf.XDP,
		License:      "GPL",
		Instructions: insns,
	})
	if err != nil {
		m.Close()
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			return nil, i18n.New("err.probe.xdp_verifier", "err", fmt.Sprintf("%+v", ve))
		}
		return nil, i18n.New("err.probe.xdp_load", "err", err)
	}
	return &xdpFilter{xsks: m, prog: prog}, nil
}

// setSocket puts the AF_XDP socket fd for an RX queue into the map.
func (f *xdpFilter) setSocket(queue, fd int) error {
	if err := f.xsks.Put(uint32(queue), uint32(fd)); err != nil {
		return i18n.New("err.probe.xskmap_update", "err", err)
	}
	return nil
}

// attach attaches the program to the interface as a BPF link, which the
// kernel detaches when the link is closed or the process exits.
func (f *xdpFilter) attach(ifindex int, generic bool) (link.Link, error) {
	return attachXDP(f.prog, ifindex, generic)
}

// loadXDPPassProgram loads a program that hands every frame to the kernel
// (XDP_PASS). It is attached to the TX-only port: some drivers (ixgbe) set up
// the XDP TX rings used by AF_XDP zero-copy transmit only while an XDP
// program is attached, and reject the TX wakeup with EINVAL otherwise.
func loadXDPPassProgram() (*ebpf.Program, error) {
	prog, err := ebpf.NewProgram(&ebpf.ProgramSpec{
		Name:    "rv_pass",
		Type:    ebpf.XDP,
		License: "GPL",
		Instructions: asm.Instructions{
			asm.Mov.Imm(asm.R0, xdpPass),
			asm.Return(),
		},
	})
	if err != nil {
		return nil, i18n.New("err.probe.xdp_load", "err", err)
	}
	return prog, nil
}

func attachXDP(prog *ebpf.Program, ifindex int, generic bool) (link.Link, error) {
	flags := link.XDPDriverMode
	if generic {
		flags = link.XDPGenericMode
	}
	return link.AttachXDP(link.XDPOptions{Program: prog, Interface: ifindex, Flags: flags})
}

func (f *xdpFilter) Close() {
	f.prog.Close()
	f.xsks.Close()
}
