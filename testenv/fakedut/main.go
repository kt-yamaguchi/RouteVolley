//go:build linux

// Command fakedut is a minimal software "DUT" for trying RouteVolley without
// a router or FRRouting. It creates two veth pairs, moves the DUT ends into a
// private network namespace, speaks passive eBGP there, and forwards probe
// packets from port B to port A only for prefixes it has "installed" in its
// FIB, at a configurable installation rate. Everything is removed when the
// process exits. Functional testing only (AF_PACKET, copy mode).
//
// fakedut does not set addresses on the tester side: RouteVolley does that
// from its port settings (routevolley port set, or the Port settings page).
// With -vlan N the DUT side uses VLAN N, so the tester ports need VLAN N too.
//
//	sudo fakedut -rate 50000
//	sudo routevolley serve -c testenv/fakedut/config.yaml
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/bgp"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
)

var (
	rate     = flag.Int("rate", 50000, "FIB install rate (routes/s); 0 = immediately")
	delay    = flag.Duration("delay", 50*time.Millisecond, "delay from receiving an UPDATE to starting to install it")
	reject   = flag.Int("reject", 0, "do not install every Nth route (to test unreached prefixes); 0 = off")
	deflt    = flag.Bool("default", false, "simulate an existing default route (to test the pre-check)")
	as       = flag.Uint("as", 65000, "AS number of the DUT")
	extmsg   = flag.Bool("extmsg", true, "advertise Extended Message")
	testerA  = flag.String("a", "rvA", "tester port A (veth to create)")
	testerB  = flag.String("b", "rvB", "tester port B (veth to create)")
	_        = flag.Bool("no-tester-addr", true, "no effect (kept for compatibility): the tester side addresses come from the RouteVolley port settings")
	vlan     = flag.Int("vlan", 0, "802.1Q VLAN ID (1-4094) on both DUT ports; set the same VLAN in the RouteVolley port settings. 0 = untagged")
	netA     = flag.String("net-a", "192.0.2.0/30", "IPv4 subnet on the port A side (tester .1, DUT .2)")
	netB     = flag.String("net-b", "198.51.100.0/30", "IPv4 subnet on the port B side (tester .1, DUT .2)")
	netA6    = flag.String("net-a6", "2001:db8:a::/64", "IPv6 subnet on the port A side (tester ::1, DUT ::2)")
	netB6    = flag.String("net-b6", "2001:db8:b::/64", "IPv6 subnet on the port B side (tester ::1, DUT ::2)")
	showAttr = flag.Bool("show-attrs", false, "log AS_PATH, COMMUNITY and LARGE_COMMUNITY whenever they change, and the prefix length counts at the end of a session")
)

// setPlan replaces the addresses of the plan with -net-a / -net-b /
// -net-a6 / -net-b6.
func setPlan() {
	host := func(n string, i int) netip.Prefix {
		p, err := netip.ParsePrefix(n)
		if err != nil {
			log.Fatal(err)
		}
		p = p.Masked()
		a := p.Addr().As16()
		a[15] += byte(i)
		addr := netip.AddrFrom16(a)
		if p.Addr().Is4() {
			addr = addr.Unmap()
		}
		return netip.PrefixFrom(addr, p.Bits())
	}
	plan.testerA[0], plan.dutA[0] = host(*netA, 1), host(*netA, 2)
	plan.testerB[0], plan.dutB[0] = host(*netB, 1), host(*netB, 2)
	plan.testerA[1], plan.dutA[1] = host(*netA6, 1), host(*netA6, 2)
	plan.testerB[1], plan.dutB[1] = host(*netB6, 1), host(*netB6, 2)
}

var plan = struct{ testerA, testerB, dutA, dutB []netip.Prefix }{
	testerA: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/30"), netip.MustParsePrefix("2001:db8:a::1/64")},
	testerB: []netip.Prefix{netip.MustParsePrefix("198.51.100.1/30"), netip.MustParsePrefix("2001:db8:b::1/64")},
	dutA:    []netip.Prefix{netip.MustParsePrefix("192.0.2.2/30"), netip.MustParsePrefix("2001:db8:a::2/64")},
	dutB:    []netip.Prefix{netip.MustParsePrefix("198.51.100.2/30"), netip.MustParsePrefix("2001:db8:b::2/64")},
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func hasIPv6() bool {
	_, err := os.Stat("/proc/net/if_inet6")
	return err == nil
}

// only keeps IPv4 prefixes when the kernel has no IPv6.
func only(ps []netip.Prefix) []netip.Prefix {
	if hasIPv6() {
		return ps
	}
	var out []netip.Prefix
	for _, p := range ps {
		if p.Addr().Is4() {
			out = append(out, p)
		}
	}
	return out
}

func main() {
	flag.Parse()
	if *vlan < 0 || *vlan > 4094 {
		log.Fatalf("-vlan must be 1-4094 (0 = untagged)")
	}
	setPlan()
	if !hasIPv6() {
		log.Printf("IPv6 is disabled in this kernel; running with IPv4 only")
	}
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	runtime.LockOSThread() // this goroutine moves into the DUT namespace

	root, err := netcfg.OpenNL()
	must(err)
	root.DeleteLink(*testerA)
	root.DeleteLink(*testerB)
	must(root.CreateVeth(*testerA, "dutA"))
	must(root.CreateVeth(*testerB, "dutB"))
	idx := func(n string) int { i, err := net.InterfaceByName(n); must(err); return i.Index }
	ta, tb, da, db := idx(*testerA), idx(*testerB), idx("dutA"), idx("dutB")
	must(root.Up(ta))
	must(root.Up(tb))
	macA, _ := net.InterfaceByName(*testerA)

	must(syscall.Unshare(syscall.CLONE_NEWNET))
	nsfd, err := syscall.Open(fmt.Sprintf("/proc/self/task/%d/ns/net", syscall.Gettid()), syscall.O_RDONLY, 0)
	must(err)
	must(root.SetNS(da, nsfd))
	must(root.SetNS(db, nsfd))
	ns, err := netcfg.OpenNL()
	must(err)
	da, db = idx("dutA"), idx("dutB")
	must(ns.Up(1)) // lo
	must(ns.Up(da))
	must(ns.Up(db))
	// l3a and l3b carry the DUT addresses: the VLAN subinterfaces with -vlan
	l3a, l3b := da, db
	if *vlan > 0 {
		na, nb := fmt.Sprintf("dutA.%d", *vlan), fmt.Sprintf("dutB.%d", *vlan)
		must(ns.AddVLAN(na, da, *vlan))
		must(ns.AddVLAN(nb, db, *vlan))
		// keep the tags of the DUT's own frames (BGP, ARP, ND) in the frame:
		// as packet metadata, the XDP program on the tester side would not
		// see them
		for _, d := range []string{"dutA", "dutB"} {
			_, err := netcfg.DisableTxVLANOffload(d)
			must(err)
		}
		l3a, l3b = idx(na), idx(nb)
		must(ns.Up(l3a))
		must(ns.Up(l3b))
	}
	for _, p := range only(plan.dutA) {
		must(ns.AddAddr(l3a, p))
	}
	for _, p := range only(plan.dutB) {
		must(ns.AddAddr(l3b, p))
	}
	dutA, _ := net.InterfaceByIndex(da)

	f := newFIB()
	// sockets are created on this thread, i.e. inside the DUT namespace.
	// Probes are received on the port B side after the kernel removed the
	// VLAN tag (on dutB.N with -vlan) and sent on dutA itself, with the tag
	// written into the frame.
	in, err := packetSock(l3b)
	must(err)
	out, err := packetSock(da)
	must(err)
	listen := []string{plan.dutA[0].Addr().String()}
	if hasIPv6() {
		listen = append(listen, plan.dutA[1].Addr().String())
	}
	for _, a := range listen {
		ln, err := net.Listen("tcp", net.JoinHostPort(a, "179"))
		must(err)
		go acceptLoop(ln, f)
	}
	go forward(in, out, dutA.HardwareAddr, macA.HardwareAddr, *vlan, f)
	log.Printf("fakedut: AS%d, tester side %s (port A) / %s (port B), FIB install %d routes/s. Ctrl-C to quit (the veths are removed too)", *as, *testerA, *testerB, *rate)
	vopt := ""
	if *vlan > 0 {
		vopt = fmt.Sprintf(" -vlan %d", *vlan)
		log.Printf("DUT ports use VLAN %d", *vlan)
	}
	log.Printf("Tester side addresses (RouteVolley port settings), if not set yet:")
	for i, p := range []string{"a", "b"} {
		ps := [][]netip.Prefix{plan.testerA, plan.testerB}[i]
		v6 := ""
		if hasIPv6() {
			v6 = " -ipv6 " + ps[1].String()
		}
		log.Printf("  sudo routevolley port set -c <config> %s%s -ipv4 %s%s", p, vopt, ps[0], v6)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	log.Printf("Exiting")
}

// ---- FIB --------------------------------------------------------------------

type fib struct {
	mu        sync.RWMutex
	routes    map[netip.Prefix]int64 // prefix -> install time (unix ns)
	lens4     map[int]bool
	lens6     map[int]bool
	next      int64
	n         int
	installed int
}

func newFIB() *fib {
	return &fib{routes: map[netip.Prefix]int64{}, lens4: map[int]bool{}, lens6: map[int]bool{}}
}

func (f *fib) add(p netip.Prefix) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if *reject > 0 && f.n%*reject == 0 {
		return
	}
	now := time.Now().UnixNano() + int64(*delay)
	at := now
	if *rate > 0 {
		at = max(now, f.next) + int64(time.Second)/int64(*rate)
		f.next = at
	}
	f.routes[p] = at
	if p.Addr().Is4() {
		f.lens4[p.Bits()] = true
	} else {
		f.lens6[p.Bits()] = true
	}
}

func (f *fib) del(p netip.Prefix) {
	f.mu.Lock()
	delete(f.routes, p)
	f.mu.Unlock()
}

func (f *fib) lookup(a netip.Addr) bool {
	if *deflt {
		return true
	}
	now := time.Now().UnixNano()
	f.mu.RLock()
	defer f.mu.RUnlock()
	lens := f.lens4
	if a.Is6() {
		lens = f.lens6
	}
	for l := range lens {
		p, _ := a.Prefix(l)
		if at, ok := f.routes[p]; ok && now >= at {
			return true
		}
	}
	return false
}

// ---- BGP (passive, receive only) ------------------------------------------

func acceptLoop(ln net.Listener, f *fib) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go peer(c, f)
	}
}

func readMsg(c net.Conn) (byte, []byte, error) {
	var h [19]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, err
	}
	b := make([]byte, int(binary.BigEndian.Uint16(h[16:]))-19)
	_, err := io.ReadFull(c, b)
	return h[18], b, err
}

func nlri(b []byte, v6 bool) []netip.Prefix {
	var out []netip.Prefix
	for len(b) > 0 {
		bits := int(b[0])
		n := (bits + 7) / 8
		if len(b) < 1+n {
			break
		}
		var a [16]byte
		copy(a[:], b[1:1+n])
		addr := netip.AddrFrom16(a)
		if !v6 {
			addr = netip.AddrFrom4([4]byte(a[:4]))
		}
		out = append(out, netip.PrefixFrom(addr, bits))
		b = b[1+n:]
	}
	return out
}

func peer(c net.Conn, f *fib) {
	defer c.Close()
	log.Printf("BGP connection: %s", c.RemoteAddr())
	typ, body, err := readMsg(c)
	if err != nil || typ != bgp.MsgOpen {
		log.Printf("Cannot receive OPEN: %v", err)
		return
	}
	o, err := bgp.DecodeOpen(body)
	if err != nil {
		log.Print(err)
		return
	}
	c.Write(bgp.EncodeOpen(uint32(*as), 90, plan.dutA[0].Addr(), []bgp.Family{bgp.IPv4Unicast, bgp.IPv6Unicast}, *extmsg))
	c.Write(bgp.EncodeKeepalive())
	var wmu sync.Mutex
	go func() {
		for range time.Tick(20 * time.Second) {
			wmu.Lock()
			_, err := c.Write(bgp.EncodeKeepalive())
			wmu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	log.Printf("BGP Established: AS%d（%s）", o.AS, c.RemoteAddr())
	adds, dels := 0, 0
	last := time.Now()
	var attrs attrLog
	attrs.four = o.FourOctetAS
	defer attrs.lengths()
	for {
		typ, body, err := readMsg(c)
		if err != nil {
			log.Printf("BGP disconnected (%s): announced %d, withdrawn %d, %v", c.RemoteAddr(), adds, dels, err)
			return
		}
		switch typ {
		case bgp.MsgNotification:
			log.Printf("NOTIFICATION received code=%d sub=%d (announced %d, withdrawn %d)", body[0], body[1], adds, dels)
			return
		case bgp.MsgUpdate:
			wl := int(binary.BigEndian.Uint16(body))
			for _, p := range nlri(body[2:2+wl], false) {
				f.del(p)
				dels++
			}
			rest := body[2+wl:]
			al := int(binary.BigEndian.Uint16(rest))
			pa := rest[2 : 2+al]
			if *showAttr {
				attrs.update(pa)
			}
			for _, p := range nlri(rest[2+al:], false) {
				f.add(p)
				adds++
				attrs.count(p)
			}
			for len(pa) > 3 {
				fl, t := pa[0], pa[1]
				vl, off := int(pa[2]), 3
				if fl&0x10 != 0 {
					vl, off = int(binary.BigEndian.Uint16(pa[2:])), 4
				}
				v := pa[off : off+vl]
				pa = pa[off+vl:]
				switch t {
				case 14:
					afi := binary.BigEndian.Uint16(v)
					nhl := int(v[3])
					for _, p := range nlri(v[4+nhl+1:], afi == 2) {
						f.add(p)
						adds++
						attrs.count(p)
					}
				case 15:
					afi := binary.BigEndian.Uint16(v)
					for _, p := range nlri(v[3:], afi == 2) {
						f.del(p)
						dels++
					}
				}
			}
			if time.Since(last) > time.Second {
				log.Printf("Receiving: announced %d, withdrawn %d", adds, dels)
				last = time.Now()
			}
		}
	}
}

// ---- forwarding -------------------------------------------------------------

func packetSock(ifindex int) (int, error) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(htons(syscall.ETH_P_ALL)))
	if err != nil {
		return -1, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ALL), Ifindex: ifindex}); err != nil {
		return -1, err
	}
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUFFORCE, 64<<20)
	syscall.SetsockoptInt(fd, syscall.SOL_PACKET, 23 /* PACKET_IGNORE_OUTGOING */, 1)
	return fd, nil
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// forward relays the probes that match an installed route. With vlan > 0
// the frames come in untagged (from the VLAN subinterface) and go out with
// an 802.1Q tag.
func forward(in, out int, src, dst net.HardwareAddr, vlan int, f *fib) {
	buf := make([]byte, 2048)
	tagged := make([]byte, 2048+4)
	fwd := 0
	for {
		n, _, err := syscall.Recvfrom(in, buf, 0)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			log.Printf("Receive error: %v", err)
			return
		}
		p := buf[:n]
		if n < 34 {
			continue
		}
		var a netip.Addr
		switch binary.BigEndian.Uint16(p[12:]) {
		case 0x0800:
			if p[22] <= 1 {
				continue
			}
			a = netip.AddrFrom4([4]byte(p[30:34]))
			p[22]--
			p[24], p[25] = 0, 0
			var s uint32
			for i := 14; i < 34; i += 2 {
				s += uint32(p[i])<<8 | uint32(p[i+1])
			}
			for s>>16 != 0 {
				s = s&0xffff + s>>16
			}
			binary.BigEndian.PutUint16(p[24:], ^uint16(s))
		case 0x86dd:
			if n < 54 || p[21] <= 1 {
				continue
			}
			a = netip.AddrFrom16([16]byte(p[38:54]))
			if a.IsLinkLocalUnicast() || a.IsMulticast() {
				continue
			}
			p[21]--
		default:
			continue
		}
		if a.IsMulticast() || !f.lookup(a) {
			continue
		}
		copy(p[0:6], dst)
		copy(p[6:12], src)
		if vlan > 0 {
			copy(tagged, p[:12])
			binary.BigEndian.PutUint16(tagged[12:], 0x8100)
			binary.BigEndian.PutUint16(tagged[14:], uint16(vlan))
			copy(tagged[16:], p[12:])
			p, n = tagged[:n+4], n+4
		}
		if _, _, e := syscall.Syscall6(syscall.SYS_SENDTO, uintptr(out), uintptr(unsafePtr(p)), uintptr(n), 0, 0, 0); e != 0 && e != syscall.ENOBUFS {
			log.Printf("Send error: %v", e)
		}
		fwd++
	}
}
