// Command routevolley is the BGP convergence tester: Web UI + test engine.
//
//	routevolley serve [-c /etc/routevolley/config.yaml]
//	routevolley run   [-c config.yaml] [-t test.json | -profile NAME]
//	routevolley inject [-c config.yaml] [-f inject.json]
//	routevolley version
//
// Every command takes -lang en|ja for the language of its output (English
// by default).
package main

import (
	"context"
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
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
	"github.com/kt-yamaguchi/routevolley/web"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "0.1.0-dev"

const defaultConfig = "/etc/routevolley/config.yaml"

// lang is the language of the output, chosen with -lang (default English).
var lang = i18n.EN

// tr returns the text of a message in the output language.
func tr(id string, kv ...any) string { return i18n.M(id, kv...).Text(lang) }

func usage() {
	fmt.Fprint(os.Stderr, tr("cli.usage", "version", version, "config", defaultConfig))
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	l, err := i18n.FromArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("cli.error", "err", err))
		os.Exit(2)
	}
	lang = l
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	case "inject":
		err = inject(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println("RouteVolley", version)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, tr("cli.error", "err", i18n.Localize(err, lang)))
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
	cfgPath := fs.String("c", defaultConfig, tr("cli.flag.config"))
	fs.String("lang", "en", tr("cli.flag.lang"))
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
	log.Print(tr("cli.serve.started", "version", version, "listen", sys.Web.Listen, "a", sys.Ports.A.Ifname, "b", sys.Ports.B.Ifname, "data", sys.DataDir))
	select {
	case err := <-errc:
		return err
	case s := <-sig:
		log.Print(tr("cli.serve.signal", "signal", s.String()))
	}
	if eng.Stop("") == nil {
		log.Print(tr("cli.serve.aborting"))
		eng.Wait()
	}
	if eng.InjectStop() == nil {
		log.Print(tr("cli.serve.inject_stopping"))
		eng.InjectWait()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, tr("cli.flag.config"))
	testPath := fs.String("t", "", tr("cli.flag.test"))
	profile := fs.String("profile", "", tr("cli.flag.profile"))
	fs.String("lang", "en", tr("cli.flag.lang"))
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
	fmt.Println(tr("cli.run.started", "id", id))
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan *store.Meta, 1)
	go func() { done <- eng.Wait() }()
	lastState := engine.State("")
	for {
		select {
		case <-sig:
			fmt.Println("\n" + tr("cli.run.aborting"))
			eng.Stop("")
		case m := <-ch:
			switch m.Type {
			case "event":
				fmt.Println("  ", m.Data.(engine.Event).Text(lang))
			case "progress":
				p := m.Data.(engine.Progress)
				if p.State == engine.Measuring && p.ElapsedMs > 0 {
					fmt.Println("  " + tr("cli.run.progress", "sec", float64(p.ElapsedMs)/1000, "reached", p.Reached, "total", p.Total,
						"pct", 100*float64(p.Reached)/float64(max(p.Total, 1)), "tx", p.TxProbes, "rx", p.RxProbes, "drops", p.Drops))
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
		return i18n.New("cli.run.no_result")
	}
	f := func(v *float64) string {
		if v == nil {
			return "—"
		}
		return i18n.FormatNumber(*v, 3) + " ms"
	}
	var detail i18n.Message
	if m.EndDetailMsg != nil {
		detail = *m.EndDetailMsg
	} else if m.EndDetail != "" {
		detail = i18n.Raw(m.EndDetail)
	}
	fmt.Println("\n" + tr("cli.run.summary", "id", m.ID, "reason", i18n.WithDetail(i18n.M("end."+m.EndReason), detail)))
	x := m.Metrics
	if m.EndReason == store.EndPrecheckFailed {
		// Measurement never started, so the metrics are all empty.
		fmt.Println("  " + tr("cli.run.no_measure"))
	} else {
		fmt.Println("  " + tr("cli.run.metrics", "reached", x.Reached, "total", x.Total, "first", f(x.FirstMs),
			"p50", f(x.P50Ms), "p90", f(x.P90Ms), "p99", f(x.P99Ms), "p100", f(x.P100Ms)))
	}
	for _, s := range m.Sessions {
		fmt.Println("  " + tr("cli.run.session", "peer", s.Peer, "done", f(s.UpdateDoneMs), "prefixes", s.Prefixes, "messages", s.Messages))
	}
	for i, w := range m.Warnings {
		if i < len(m.WarningsMsg) {
			w = m.WarningsMsg[i].Text(lang)
		}
		fmt.Println("  " + tr("cli.run.warning", "message", w))
	}
	fmt.Println("  " + tr("cli.run.results", "dir", fmt.Sprintf("%s/results/%s/", st.Dir(), m.ID)))
	return endError(m.EndReason)
}

// endError returns the error that makes `run` exit with status 1, worded
// for each end reason, or nil when every prefix was reached.
func endError(reason string) error {
	id := "cli.end.other"
	switch reason {
	case store.EndAllReached:
		return nil
	case store.EndPrecheckFailed, store.EndTimeout, store.EndAborted, store.EndSessionDown, store.EndError:
		id = "cli.end." + reason
	}
	return i18n.New(id, "reason", reason)
}
