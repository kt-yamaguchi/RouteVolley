package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// inject runs route injection (F-18) until Ctrl-C, then applies the stop
// action of the settings (withdraw, then Cease; or Cease right away).
func inject(args []string) error {
	fs := flag.NewFlagSet("inject", flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, tr("cli.flag.config"))
	file := fs.String("f", "", tr("cli.flag.inject"))
	fs.String("lang", "en", tr("cli.flag.lang"))
	fs.Parse(args)
	sys, st, eng, err := load(*cfgPath)
	if err != nil {
		return err
	}
	if _, err := startPorts(sys, st, eng, stdoutPrint); err != nil {
		return err
	}
	c := st.LoadInject()
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		if c, err = config.ParseInject(b); err != nil {
			return err
		}
	}
	addrs, err := eng.PortAddrs()
	if err != nil {
		return err
	}
	plan, err := engine.PlanInject(*c, addrs)
	if err != nil {
		return err
	}
	for _, p := range plan.Plans {
		fmt.Println(tr("cli.inject.plan", "family", p.Family, "count", p.Count, "method", i18n.M("cli.inject.method."+p.Method),
			"first", p.First, "last", p.Last, "pct", p.SpanPct))
	}
	fmt.Println(tr("cli.inject.as_path", "path", config.FormatASPath(plan.ASPath)))
	fmt.Println(tr("cli.inject.caution"))

	ch, cancelSub := eng.Subscribe()
	defer cancelSub()
	if err := eng.InjectStart(*c, cliActor()); err != nil {
		return err
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	done := make(chan struct{})
	go func() { eng.InjectWait(); close(done) }()
	stopping := false
	for {
		select {
		case <-sig:
			if stopping {
				return i18n.New("cli.inject.forced")
			}
			stopping = true
			fmt.Println("\n" + tr("cli.inject.stopping"))
			eng.InjectStop()
		case m := <-ch:
			if m.Type == "inject_event" {
				fmt.Println("  ", m.Data.(engine.Event).Text(lang))
			}
		case <-done:
			// Print the events still queued (the last state change).
			for drained := false; !drained; {
				select {
				case m := <-ch:
					if m.Type == "inject_event" {
						fmt.Println("  ", m.Data.(engine.Event).Text(lang))
					}
				default:
					drained = true
				}
			}
			s := eng.InjectStatus()
			fmt.Println(tr("cli.inject.summary", "advertised", s.Advertised, "total", s.Total, "rx", s.RxUpdates))
			if s.ErrorMsg != nil {
				return i18n.New("cli.inject.ended_error", "err", *s.ErrorMsg)
			}
			return nil
		}
	}
}
