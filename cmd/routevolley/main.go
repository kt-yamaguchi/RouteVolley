// Command routevolley is the BGP convergence tester: Web UI + test engine.
//
//	routevolley serve [-c /etc/routevolley/config.yaml]
//	routevolley run   [-c config.yaml] [-t test.json | -profile NAME]
//	routevolley version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/api"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/store"
	"github.com/kt-yamaguchi/routevolley/web"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

const defaultConfig = "/etc/routevolley/config.yaml"

func usage() {
	fmt.Fprintf(os.Stderr, `RouteVolley %s — BGP収束性能試験ツール

使い方:
  routevolley serve   [-c システム設定]                  Web画面とAPIを起動する
  routevolley run     [-c システム設定] [-t 試験設定.json | -profile 名前]
                                                     コマンドラインで試験を1回実行する
  routevolley version                                バージョンを表示する

システム設定の既定値: %s
`, version, defaultConfig)
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println("RouteVolley", version)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "エラー:", err)
		os.Exit(1)
	}
}

func load(path string) (*config.System, *store.Store, *engine.Engine, error) {
	sys, err := config.LoadSystem(path)
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(sys.DataDir)
	if err != nil {
		return nil, nil, nil, err
	}
	return sys, st, engine.New(sys, st, version), nil
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, "システム設定ファイル")
	fs.Parse(args)
	sys, st, eng, err := load(*cfgPath)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: sys.Web.Listen, Handler: api.New(eng, st, web.FS()).Handler(), ReadHeaderTimeout: 10 * time.Second}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("RouteVolley %s: http://%s/ （ポートA=%s、ポートB=%s、データ=%s）", version, sys.Web.Listen, sys.Ports.A.Ifname, sys.Ports.B.Ifname, sys.DataDir)
	select {
	case err := <-errc:
		return err
	case s := <-sig:
		log.Printf("%v を受信しました。終了処理をしています", s)
	}
	if eng.Stop("") == nil {
		log.Printf("実行中の試験を中止しています（BGPセッションを閉じ、XDPプログラムを外します）")
		eng.Wait()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, "システム設定ファイル")
	testPath := fs.String("t", "", "試験設定（JSON）。省略時はWeb画面で保存した現在の設定")
	profile := fs.String("profile", "", "保存済みプロファイル名")
	fs.Parse(args)
	_, st, eng, err := load(*cfgPath)
	if err != nil {
		return err
	}
	var tc *config.TestConfig
	switch {
	case *testPath != "":
		b, err := os.ReadFile(*testPath)
		if err != nil {
			return err
		}
		if tc, err = config.ParseTest(b); err != nil {
			return err
		}
	case *profile != "":
		if tc, err = st.LoadProfile(*profile); err != nil {
			return err
		}
	default:
		tc = st.LoadCurrent()
	}
	ch, cancelSub := eng.Subscribe()
	defer cancelSub()
	id, err := eng.Start(*tc)
	if err != nil {
		return err
	}
	fmt.Printf("試験 %s を開始しました（Ctrl-Cで中止）\n", id)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan *store.Meta, 1)
	go func() { done <- eng.Wait() }()
	lastState := engine.State("")
	for {
		select {
		case <-sig:
			fmt.Println("\n中止しています…")
			eng.Stop("")
		case m := <-ch:
			switch m.Type {
			case "event":
				fmt.Println("  ", m.Data)
			case "progress":
				p := m.Data.(engine.Progress)
				if p.State == engine.Measuring && p.ElapsedMs > 0 {
					fmt.Printf("  T0+%6.1fs  到達 %d / %d (%.2f%%)  送信 %d  受信 %d  取りこぼし %d\n",
						float64(p.ElapsedMs)/1000, p.Reached, p.Total, 100*float64(p.Reached)/float64(max(p.Total, 1)), p.TxProbes, p.RxProbes, p.Drops)
				}
				lastState = p.State
			}
		case meta := <-done:
			_ = lastState
			return report(st, meta)
		}
	}
}

func report(st *store.Store, m *store.Meta) error {
	if m == nil {
		return errors.New("試験結果がありません")
	}
	f := func(v *float64) string {
		if v == nil {
			return "—"
		}
		return fmt.Sprintf("%.3f ms", *v)
	}
	fmt.Printf("\n試験 %s: %s %s\n", m.ID, m.EndReason, m.EndDetail)
	x := m.Metrics
	if m.EndReason == store.EndPrecheckFailed {
		// Measurement never started, so the metrics are all empty.
		fmt.Println("  計測は行っていません（事前チェックで停止）")
	} else {
		fmt.Printf("  到達 %d / %d、最初 %s、50%% %s、90%% %s、99%% %s、100%% %s\n", x.Reached, x.Total, f(x.FirstMs), f(x.P50Ms), f(x.P90Ms), f(x.P99Ms), f(x.P100Ms))
	}
	for _, s := range m.Sessions {
		fmt.Printf("  BGP %s: UPDATE送信完了 %s（%d経路、%dメッセージ）\n", s.Peer, f(s.UpdateDoneMs), s.Prefixes, s.Messages)
	}
	for _, w := range m.Warnings {
		fmt.Println("  警告:", w)
	}
	fmt.Printf("  結果: %s/results/%s/\n", st.Dir(), m.ID)
	return endError(m.EndReason)
}

// endError returns the error that makes `run` exit with status 1, worded
// for each end reason, or nil when every prefix was reached.
func endError(reason string) error {
	var msg string
	switch reason {
	case store.EndAllReached:
		return nil
	case store.EndPrecheckFailed:
		msg = "事前チェックでDUTの既存経路を検出したため、計測を開始しませんでした"
	case store.EndTimeout:
		msg = "タイムアウトまでに全プレフィックスに到達しませんでした"
	case store.EndAborted:
		msg = "試験を中止しました"
	case store.EndSessionDown:
		msg = "BGPセッションが切断されたため、試験を終了しました"
	case store.EndError:
		msg = "エラーのため、試験を終了しました"
	default:
		msg = "全プレフィックスに到達しませんでした"
	}
	return fmt.Errorf("%s（%s）", msg, reason)
}
