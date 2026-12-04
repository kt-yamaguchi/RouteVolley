package probe

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// Minimal eBPF support: the XDP filter that redirects probe packets to the
// AF_XDP sockets is assembled here instruction by instruction, and loaded
// with the bpf(2) syscall directly (cilium/ebpf could not be used; see the
// README section on deviations from the design).

const (
	bpfMapCreate  = 0
	bpfMapUpdate  = 2
	bpfProgLoad   = 5
	bpfLinkCreate = 28

	bpfMapTypeXSKMap  = 17
	bpfProgTypeXDP    = 6
	bpfAttachXDP      = 37
	xdpFlagsSKBMode   = 1 << 1
	xdpFlagsDrvMode   = 1 << 2
	bpfPseudoMapFD    = 1
	fnRedirectMap     = 51
	xdpPass           = 2
	xdpMdDataOff      = 0
	xdpMdDataEndOff   = 4
	xdpMdRxQueueIndex = 16
)

type insn struct {
	code uint8
	regs uint8
	off  int16
	imm  int32
}

type assembler struct {
	ins    []insn
	labels map[string]int
	fix    map[int]string
}

func newAsm() *assembler { return &assembler{labels: map[string]int{}, fix: map[int]string{}} }

func (a *assembler) emit(code uint8, dst, src uint8, off int16, imm int32) {
	a.ins = append(a.ins, insn{code, dst | src<<4, off, imm})
}
func (a *assembler) label(l string)             { a.labels[l] = len(a.ins) }
func (a *assembler) movReg(d, s uint8)          { a.emit(0xbf, d, s, 0, 0) }
func (a *assembler) movImm(d uint8, v int32)    { a.emit(0xb7, d, 0, 0, v) }
func (a *assembler) addImm(d uint8, v int32)    { a.emit(0x07, d, 0, 0, v) }
func (a *assembler) ldxW(d, s uint8, off int16) { a.emit(0x61, d, s, off, 0) }
func (a *assembler) ldxH(d, s uint8, off int16) { a.emit(0x69, d, s, off, 0) }
func (a *assembler) ldxB(d, s uint8, off int16) { a.emit(0x71, d, s, off, 0) }
func (a *assembler) call(fn int32)              { a.emit(0x85, 0, 0, 0, fn) }
func (a *assembler) exit()                      { a.emit(0x95, 0, 0, 0, 0) }
func (a *assembler) jmp(code, d, s uint8, imm int32, l string) {
	a.fix[len(a.ins)] = l
	a.emit(code, d, s, 0, imm)
}
func (a *assembler) ja(l string)                       { a.jmp(0x05, 0, 0, 0, l) }
func (a *assembler) jgtReg(d, s uint8, l string)       { a.jmp(0x2d, d, s, 0, l) }
func (a *assembler) jeqImm(d uint8, v int32, l string) { a.jmp(0x15, d, 0, v, l) }
func (a *assembler) jneImm(d uint8, v int32, l string) { a.jmp(0x55, d, 0, v, l) }
func (a *assembler) ldMapFD(d uint8, fd int) {
	a.emit(0x18, d, bpfPseudoMapFD, 0, int32(fd))
	a.emit(0, 0, 0, 0, 0)
}

func (a *assembler) bytes() ([]byte, error) {
	for i, l := range a.fix {
		t, ok := a.labels[l]
		if !ok {
			return nil, fmt.Errorf("undefined label %s", l)
		}
		a.ins[i].off = int16(t - i - 1)
	}
	b := make([]byte, 0, len(a.ins)*8)
	for _, in := range a.ins {
		b = append(b, in.code, in.regs)
		b = binary.LittleEndian.AppendUint16(b, uint16(in.off))
		b = binary.LittleEndian.AppendUint32(b, uint32(in.imm))
	}
	return b, nil
}

// probeXDPProgram returns the XDP program: UDP to dport carrying the probe
// magic is redirected to the AF_XDP socket of the receive queue; everything
// else (BGP/TCP, ARP, ND, ...) goes to the kernel with XDP_PASS.
func probeXDPProgram(mapFD int, dport uint16) ([]byte, error) {
	a := newAsm()
	port := int32(htons(dport))                                                // loaded as little-endian u16
	magic := int32(binary.LittleEndian.Uint32([]byte{0x42, 0x47, 0x50, 0x43})) // "BGPC"
	a.movReg(6, 1)
	a.ldxW(2, 1, xdpMdDataOff)
	a.ldxW(3, 1, xdpMdDataEndOff)
	a.movReg(4, 2)
	a.addImm(4, EthLen)
	a.jgtReg(4, 3, "pass")
	a.ldxH(5, 2, 12)
	a.jeqImm(5, 0x0008, "v4")
	a.jeqImm(5, int32(htons(0x86dd)), "v6")
	a.ja("pass")

	a.label("v4")
	a.movReg(4, 2)
	a.addImm(4, payloadOffV4+4)
	a.jgtReg(4, 3, "pass")
	a.ldxB(5, 2, EthLen)
	a.jneImm(5, 0x45, "pass")
	a.ldxB(5, 2, EthLen+9)
	a.jneImm(5, 17, "pass")
	a.ldxH(5, 2, EthLen+IPv4HdrLen+2)
	a.jneImm(5, port, "pass")
	a.ldxW(5, 2, payloadOffV4)
	a.jneImm(5, magic, "pass")
	a.ja("redirect")

	a.label("v6")
	a.movReg(4, 2)
	a.addImm(4, payloadOffV6+4)
	a.jgtReg(4, 3, "pass")
	a.ldxB(5, 2, EthLen+6)
	a.jneImm(5, 17, "pass")
	a.ldxH(5, 2, EthLen+IPv6HdrLen+2)
	a.jneImm(5, port, "pass")
	a.ldxW(5, 2, payloadOffV6)
	a.jneImm(5, magic, "pass")

	a.label("redirect")
	a.ldxW(2, 6, xdpMdRxQueueIndex)
	a.ldMapFD(1, mapFD)
	a.movImm(3, xdpPass) // fallback action when the queue has no socket
	a.call(fnRedirectMap)
	a.exit()

	a.label("pass")
	a.movImm(0, xdpPass)
	a.exit()
	return a.bytes()
}

func bpf(cmd int, attr []byte) (int, error) {
	r, _, e := syscall.Syscall(sysBPF, uintptr(cmd), uintptr(unsafe.Pointer(&attr[0])), uintptr(len(attr)))
	runtime.KeepAlive(attr)
	if e != 0 {
		return -1, e
	}
	return int(r), nil
}

func ptr(p unsafe.Pointer) uint64 { return uint64(uintptr(p)) }

func createXSKMap(entries int) (int, error) {
	attr := make([]byte, 64)
	le := binary.LittleEndian
	le.PutUint32(attr[0:], bpfMapTypeXSKMap)
	le.PutUint32(attr[4:], 4)
	le.PutUint32(attr[8:], 4)
	le.PutUint32(attr[12:], uint32(entries))
	copy(attr[28:], "rv_xsks")
	fd, err := bpf(bpfMapCreate, attr)
	if err != nil {
		return -1, fmt.Errorf("XSKMAPの作成に失敗しました: %w", err)
	}
	return fd, nil
}

func mapUpdateU32(mapFD int, key, val uint32) error {
	attr := make([]byte, 32)
	le := binary.LittleEndian
	le.PutUint32(attr[0:], uint32(mapFD))
	le.PutUint64(attr[8:], ptr(unsafe.Pointer(&key)))
	le.PutUint64(attr[16:], ptr(unsafe.Pointer(&val)))
	_, err := bpf(bpfMapUpdate, attr)
	runtime.KeepAlive(&key)
	runtime.KeepAlive(&val)
	return err
}

func loadXDP(code []byte) (int, error) {
	license := []byte("GPL\x00")
	logBuf := make([]byte, 64<<10)
	attr := make([]byte, 128)
	le := binary.LittleEndian
	le.PutUint32(attr[0:], bpfProgTypeXDP)
	le.PutUint32(attr[4:], uint32(len(code)/8))
	le.PutUint64(attr[8:], ptr(unsafe.Pointer(&code[0])))
	le.PutUint64(attr[16:], ptr(unsafe.Pointer(&license[0])))
	le.PutUint32(attr[24:], 1)
	le.PutUint32(attr[28:], uint32(len(logBuf)))
	le.PutUint64(attr[32:], ptr(unsafe.Pointer(&logBuf[0])))
	copy(attr[48:], "rv_probe")
	fd, err := bpf(bpfProgLoad, attr)
	runtime.KeepAlive(code)
	runtime.KeepAlive(license)
	if err != nil {
		n := 0
		for n < len(logBuf) && logBuf[n] != 0 {
			n++
		}
		return -1, fmt.Errorf("XDPプログラムの読み込みに失敗しました: %w\n%s", err, logBuf[:n])
	}
	return fd, nil
}

func attachXDP(progFD, ifindex int, flags uint32) (int, error) {
	attr := make([]byte, 64)
	le := binary.LittleEndian
	le.PutUint32(attr[0:], uint32(progFD))
	le.PutUint32(attr[4:], uint32(ifindex))
	le.PutUint32(attr[8:], bpfAttachXDP)
	le.PutUint32(attr[12:], flags)
	return bpf(bpfLinkCreate, attr)
}
