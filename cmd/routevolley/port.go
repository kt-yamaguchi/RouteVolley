package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// startPorts prepares the port settings when serve, run or inject start:
// ports.json is created from the current addresses on the first start, and
// applied again otherwise (only what differs). A port that must not be
// managed stops the command; a failure to apply is only a warning. The
// engine uses the same manager.
func startPorts(sys *config.System, st *store.Store, eng *engine.Engine, print func(string)) (*netcfg.Manager, error) {
	m := netcfg.NewManager(st.Dir(), sys.Ports.A.Ifname, sys.Ports.B.Ifname, sys.Web.Listen)
	changes, warns, err := m.Startup()
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		print(tr("cli.ports.change", "change", c))
	}
	for _, w := range warns {
		print(tr("cli.ports.warning", "message", w))
	}
	eng.SetPorts(m)
	return m, nil
}

func logPrint(s string) { log.Print(s) }

func stdoutPrint(s string) { fmt.Println(s) }

// portCmd shows and changes the port settings on the tester (also to
// recover when the Web UI cannot be reached).
func portCmd(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(os.Stderr, tr("cli.port.usage", "config", defaultConfig))
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("port "+sub, flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, tr("cli.flag.config"))
	fs.String("lang", "en", tr("cli.flag.lang"))
	vlan := fs.String("vlan", "", tr("cli.port.flag.vlan"))
	ipv4 := fs.String("ipv4", "", tr("cli.port.flag.ipv4"))
	ipv6 := fs.String("ipv6", "", tr("cli.port.flag.ipv6"))
	pos := parseArgs(fs, args[1:])
	sys, err := config.LoadSystem(*cfgPath)
	if err != nil {
		return err
	}
	st, err := store.Open(sys.DataDir)
	if err != nil {
		return err
	}
	m := netcfg.NewManager(st.Dir(), sys.Ports.A.Ifname, sys.Ports.B.Ifname, sys.Web.Listen)
	switch sub {
	case "show":
		if len(pos) != 0 {
			return i18n.New("cli.port.args")
		}
		showPorts(m)
		return nil
	case "set":
	default:
		fmt.Fprint(os.Stderr, tr("cli.port.usage", "config", defaultConfig))
		os.Exit(2)
	}
	if len(pos) != 1 || !netcfg.ValidPort(strings.ToLower(pos[0])) {
		return i18n.New("cli.port.args")
	}
	port := strings.ToLower(pos[0])
	warns, err := m.Init()
	if err != nil {
		writeCLIAudit(st, audit.OpPortSet, netcfg.PortLabel(port), err)
		return err
	}
	for _, w := range warns {
		fmt.Println(tr("cli.ports.warning", "message", w))
	}
	f, _, err := m.Store().Load()
	if err != nil {
		return err
	}
	old := f.Get(port)
	s := old
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["vlan"] {
		switch v := strings.ToLower(strings.TrimSpace(*vlan)); v {
		case "none", "0", "":
			s.VLAN = 0
		default:
			n, err := strconv.Atoi(v)
			if err != nil {
				return i18n.New("err.ports.vlan_range", "value", *vlan)
			}
			s.VLAN = n
		}
	}
	none := func(v string) string {
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			return ""
		}
		return strings.TrimSpace(v)
	}
	if set["ipv4"] {
		s.IPv4 = none(*ipv4)
	}
	if set["ipv6"] {
		s.IPv6 = none(*ipv6)
	}
	changes, err := m.Set(port, s)
	detail := i18n.M("ui.audit.detail.port_set", "old", netcfg.DescribeSettings(old), "new", netcfg.DescribeSettings(s))
	writeCLIAuditDetail(st, audit.OpPortSet, netcfg.PortLabel(port), &detail, err)
	for _, c := range changes {
		fmt.Println(tr("cli.ports.change", "change", c))
	}
	if err != nil {
		return err
	}
	if !m.Status().Supported {
		fmt.Println(tr("cli.port.saved_only"))
	} else if len(changes) == 0 {
		fmt.Println(tr("cli.port.no_change"))
	}
	fmt.Println()
	showPorts(m)
	return nil
}

// showPorts prints the settings and the kernel state of both ports.
func showPorts(m *netcfg.Manager) {
	if _, exists, err := m.Store().Load(); err == nil && !exists {
		fmt.Println(tr("cli.port.no_file", "path", m.Store().Path()))
	}
	st := m.Status()
	if !st.Supported {
		fmt.Println(tr("err.ports.unsupported"))
	}
	if st.Error != nil {
		fmt.Println(tr("cli.error", "err", *st.Error))
	}
	for _, p := range st.Ports {
		fmt.Println(tr("cli.port.header", "port", netcfg.PortLabel(p.Port), "ifname", p.Ifname, "settings", netcfg.DescribeSettings(p.Settings)))
		for _, l := range []*netcfg.Link{p.Physical, p.VLANLink} {
			if l == nil {
				continue
			}
			var addrs []string
			for _, a := range l.Addrs {
				addrs = append(addrs, a.Prefix.String())
			}
			admin := "down"
			if l.Up {
				admin = "up"
			}
			fmt.Println("  " + tr("cli.port.link", "ifname", l.Name, "admin", admin, "oper", l.Oper, "speed", orDash(l.Speed),
				"mac", orDash(l.MAC), "addrs", orDash(strings.Join(addrs, ", "))))
		}
		if p.RxVLANOffload != nil {
			v := "off"
			if *p.RxVLANOffload {
				v = "on"
			}
			fmt.Println("  " + tr("cli.port.offload", "value", v))
		}
		if p.Networkd {
			fmt.Println("  " + tr("cli.ports.warning", "message", i18n.M("warn.ports.networkd", "ifname", p.Ifname)))
		}
		if st.Supported && st.Error == nil && len(p.Diff) == 0 {
			fmt.Println("  " + tr("cli.port.in_sync"))
		}
		for _, d := range p.Diff {
			fmt.Println("  " + tr("cli.port.diff", "message", d))
		}
	}
	for _, w := range st.Warnings {
		fmt.Println(tr("cli.ports.warning", "message", w))
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
