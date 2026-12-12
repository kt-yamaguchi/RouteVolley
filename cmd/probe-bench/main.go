// Command probe-bench is the phase 1 AF_XDP performance check (design ch.14):
// it sends probes from port B at a given rate (every prefix once per second)
// and receives and counts them on port A, without BGP.
//
// Example (ports connected back to back, IPv4 and IPv6, 2 Mpps each, 60 s):
//
// Add -lang ja for Japanese output.
//
//	probe-bench -tx ens1f1 -rx ens1f0 -family 4 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
package main

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/clock"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/probe"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// lang is the language of the output, chosen with -lang (default English).
var lang = i18n.EN

// tr returns the text of a message in the output language.
func tr(id string, kv ...any) string { return i18n.M(id, kv...).Text(lang) }

func cores(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		v, err := strconv.Atoi(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, tr("bench.bad_cpu", "value", f))
			os.Exit(2)
		}
		out = append(out, v)
	}
	return out
}

func main() {
	l, err := i18n.FromArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("cli.error", "err", err))
		os.Exit(2)
	}
	lang = l
	flag.String("lang", "en", tr("cli.flag.lang"))
	txIf := flag.String("tx", "", tr("bench.flag.tx"))
	rxIf := flag.String("rx", "", tr("bench.flag.rx"))
	family := flag.String("family", "4", tr("bench.flag.family"))
	rate := flag.Int("rate", 2_000_000, tr("bench.flag.rate"))
	duration := flag.Int("duration", 60, tr("bench.flag.duration"))
	txWorkers := flag.Int("tx-workers", 0, tr("bench.flag.tx_workers"))
	txCores := flag.String("tx-cores", "", tr("bench.flag.tx_cores"))
	rxCores := flag.String("rx-cores", "", tr("bench.flag.rx_cores"))
	driver := flag.String("driver", "auto", "auto / afxdp / afpacket")
	xdpMode := flag.String("xdp-mode", "auto", "auto / zerocopy / copy / generic")
	dstMAC := flag.String("dst-mac", "", tr("bench.flag.dst_mac"))
	src4 := flag.String("src4", "198.51.100.1", tr("bench.flag.src4"))
	src6 := flag.String("src6", "2001:db8:b::1", tr("bench.flag.src6"))
	start4 := flag.String("start4", "10.0.0.0/24", tr("bench.flag.start4"))
	start6 := flag.String("start6", "2001:db8:1000::/48", tr("bench.flag.start6"))
	port := flag.Uint("port", 7747, tr("bench.flag.port"))
	flag.Parse()
	if *txIf == "" || *rxIf == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := bench(*txIf, *rxIf, *family, *rate, *duration, *txWorkers, cores(*txCores), cores(*rxCores), *driver, *xdpMode, *dstMAC, *src4, *src6, *start4, *start6, uint16(*port)); err != nil {
		fmt.Fprintln(os.Stderr, tr("cli.error", "err", i18n.Localize(err, lang)))
		os.Exit(1)
	}
}

func bench(txIf, rxIf, family string, rate, duration, workers int, txc, rxc []int, driver, mode, dmac, src4, src6, start4, start6 string, port uint16) error {
	var specs []routegen.BlockSpec
	n4, n6 := 0, 0
	switch family {
	case "4":
		n4 = rate
	case "6":
		n6 = rate
	case "46":
		n4, n6 = rate/2, rate-rate/2
	default:
		return i18n.New("bench.bad_family")
	}
	if n4 > 0 {
		specs = append(specs, routegen.BlockSpec{Start: netip.MustParsePrefix(start4), Step: netip.MustParseAddr("0.0.1.0"), Count: n4})
	}
	if n6 > 0 {
		specs = append(specs, routegen.BlockSpec{Start: netip.MustParsePrefix(start6), Step: netip.MustParseAddr("0:0:1::"), Count: n6})
	}
	tbl, err := routegen.Generate(specs)
	if err != nil {
		return err
	}
	txi, err := net.InterfaceByName(txIf)
	if err != nil {
		return err
	}
	rxi, err := net.InterfaceByName(rxIf)
	if err != nil {
		return err
	}
	dst := rxi.HardwareAddr
	if dmac != "" {
		if dst, err = net.ParseMAC(dmac); err != nil {
			return err
		}
	}
	if len(dst) != 6 {
		dst = net.HardwareAddr{0, 0, 0, 0, 0, 0}
	}
	src := txi.HardwareAddr
	if len(src) != 6 {
		src = net.HardwareAddr{0, 0, 0, 0, 0, 0}
	}
	testID := uint32(time.Now().UnixNano()) | 1
	var t4, t6 *probe.Template
	if n4 > 0 {
		if t4, err = probe.NewTemplate(probe.TemplateConfig{SrcMAC: src, DstMAC: dst, Src: netip.MustParseAddr(src4), SrcPort: port, DstPort: port, TestID: testID}); err != nil {
			return err
		}
	}
	if n6 > 0 {
		if t6, err = probe.NewTemplate(probe.TemplateConfig{SrcMAC: src, DstMAC: dst, Src: netip.MustParseAddr(src6), SrcPort: port, DstPort: port, TestID: testID}); err != nil {
			return err
		}
	}
	if workers <= 0 {
		workers = max(len(txc), 1)
	}
	rx, err := probe.OpenRx(rxIf, probe.Options{Driver: driver, XDPMode: mode, UDPPort: port})
	if err != nil {
		return i18n.New("bench.rx_side", "err", err)
	}
	defer rx.Close()
	tx, err := probe.OpenTx(txIf, probe.Options{Driver: driver, XDPMode: mode, Queues: workers})
	if err != nil {
		return i18n.New("bench.tx_side", "err", err)
	}
	defer tx.Close()
	fmt.Println(tr("bench.ports", "rx", fmt.Sprintf("%+v", rx.Info()), "tx", fmt.Sprintf("%+v", tx.Info())))
	fmt.Println(tr("bench.start", "prefixes", tbl.Len(), "v4", n4, "v6", n6, "duration", duration))
	arr := probe.NewArrivals(tbl, port, 0)
	arr.Arm(testID, probe.PhaseMeasure)
	rcv := probe.StartReceiver(rx, arr, rxc)
	t0 := clock.Now()
	snd := probe.StartSender(tx.Queues(), probe.SendSpec{Table: tbl, T4: t4, T6: t6, Period: time.Second, Cycles: duration, Cores: txc}, t0)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastTx, lastRx uint64
	fmt.Printf("%6s %12s %12s %14s %14s %10s %6s\n", tr("bench.col.sec"), tr("bench.col.tx_pps"), tr("bench.col.rx_pps"),
		tr("bench.col.tx_total"), tr("bench.col.rx_total"), tr("bench.col.drops"), tr("bench.col.late"))
loop:
	for {
		select {
		case <-snd.Done():
			break loop
		case <-sig:
			snd.Stop()
			break loop
		case <-tick.C:
			txn, c := snd.Sent(), rcv.Counters()
			late, _ := snd.Late()
			fmt.Printf("%6.0f %12d %12d %14d %14d %10d %6d\n", float64(clock.Now()-t0)/1e9, txn-lastTx, c.Received-lastRx, txn, c.Received, rx.Drops(), late)
			lastTx, lastRx = txn, c.Received
		}
	}
	el := float64(clock.Now()-t0) / 1e9
	time.Sleep(time.Second) // in-flight packets
	rcv.Stop()
	c := rcv.Counters()
	late, lag := snd.Late()
	sent := snd.Sent()
	loss := int64(sent) - int64(c.Received)
	fmt.Println("\n" + tr("bench.result", "sent", sent, "received", c.Received, "loss", loss, "drops", rx.Drops(), "reached", arr.Reached(), "total", tbl.Len()))
	fmt.Println("  " + tr("bench.result2", "rate", float64(sent)/el, "late", late, "lag", float64(lag)/1e6, "stale", c.Stale, "invalid", c.Invalid))
	if err := snd.Err(); err != nil {
		return err
	}
	if loss == 0 && late == 0 && rx.Drops() == 0 {
		fmt.Println(tr("bench.pass"))
		return nil
	}
	fmt.Println(tr("bench.fail"))
	os.Exit(1)
	return nil
}
