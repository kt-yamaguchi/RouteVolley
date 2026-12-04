// Command probe-bench is the phase 1 AF_XDP performance check (design ch.14):
// it sends probes from port B at a given rate (every prefix once per second)
// and receives and counts them on port A, without BGP.
//
// Example (ports connected back to back, IPv4 and IPv6, 2 Mpps each, 60 s):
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
	"github.com/kt-yamaguchi/routevolley/internal/probe"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

func cores(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		v, err := strconv.Atoi(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "CPU番号 %q が不正です\n", f)
			os.Exit(2)
		}
		out = append(out, v)
	}
	return out
}

func main() {
	txIf := flag.String("tx", "", "送信インターフェース（ポートB）")
	rxIf := flag.String("rx", "", "受信インターフェース（ポートA）")
	family := flag.String("family", "4", "アドレスファミリ: 4 / 6 / 46（両方を半分ずつ）")
	rate := flag.Int("rate", 2_000_000, "送信レート（パケット/秒）= プレフィックス数（1秒周期）")
	duration := flag.Int("duration", 60, "送信する秒数")
	txWorkers := flag.Int("tx-workers", 0, "送信ワーカー（キュー）数。0 = -tx-cores の数、未指定なら1")
	txCores := flag.String("tx-cores", "", "送信に使うCPU（例: 2,3）")
	rxCores := flag.String("rx-cores", "", "受信に使うCPU（例: 4,5）")
	driver := flag.String("driver", "auto", "auto / afxdp / afpacket")
	xdpMode := flag.String("xdp-mode", "auto", "auto / zerocopy / copy / generic")
	dstMAC := flag.String("dst-mac", "", "宛先MAC（省略時は受信インターフェースのMAC＝直結を想定）")
	src4 := flag.String("src4", "198.51.100.1", "IPv4送信元アドレス")
	src6 := flag.String("src6", "2001:db8:b::1", "IPv6送信元アドレス")
	start4 := flag.String("start4", "10.0.0.0/24", "IPv4宛先プレフィックスの開始")
	start6 := flag.String("start6", "2001:db8:1000::/48", "IPv6宛先プレフィックスの開始")
	port := flag.Uint("port", 7747, "UDPポート")
	flag.Parse()
	if *txIf == "" || *rxIf == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := bench(*txIf, *rxIf, *family, *rate, *duration, *txWorkers, cores(*txCores), cores(*rxCores), *driver, *xdpMode, *dstMAC, *src4, *src6, *start4, *start6, uint16(*port)); err != nil {
		fmt.Fprintln(os.Stderr, "エラー:", err)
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
		return fmt.Errorf("-family は 4 / 6 / 46 のいずれかです")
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
		return fmt.Errorf("受信側: %w", err)
	}
	defer rx.Close()
	tx, err := probe.OpenTx(txIf, probe.Options{Driver: driver, XDPMode: mode, Queues: workers})
	if err != nil {
		return fmt.Errorf("送信側: %w", err)
	}
	defer tx.Close()
	fmt.Printf("受信 %+v\n送信 %+v\n", rx.Info(), tx.Info())
	fmt.Printf("プレフィックス %d（IPv4 %d、IPv6 %d）、1秒周期で %d 秒送信します\n", tbl.Len(), n4, n6, duration)
	arr := probe.NewArrivals(tbl, port)
	arr.Arm(testID, probe.PhaseMeasure)
	rcv := probe.StartReceiver(rx, arr, rxc)
	t0 := clock.Now()
	snd := probe.StartSender(tx.Queues(), probe.SendSpec{Table: tbl, T4: t4, T6: t6, Period: time.Second, Cycles: duration, Cores: txc}, t0)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var lastTx, lastRx uint64
	fmt.Printf("%6s %12s %12s %14s %14s %10s %6s\n", "秒", "送信pps", "受信pps", "送信累計", "受信累計", "取りこぼし", "遅延")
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
	fmt.Printf("\n結果: 送信 %d、受信 %d、差 %d、カーネル/NICでの取りこぼし %d、到達プレフィックス %d / %d\n", sent, c.Received, loss, rx.Drops(), arr.Reached(), tbl.Len())
	fmt.Printf("      平均送信レート %.0f pps、送信が遅れた周期 %d（最大 %.1f ms）、破棄 %d（不正 %d）\n", float64(sent)/el, late, float64(lag)/1e6, c.Stale, c.Invalid)
	if err := snd.Err(); err != nil {
		return err
	}
	if loss == 0 && late == 0 && rx.Drops() == 0 {
		fmt.Println("判定: 合格（取りこぼしなし、送信遅延なし）")
		return nil
	}
	fmt.Println("判定: 不合格")
	os.Exit(1)
	return nil
}
