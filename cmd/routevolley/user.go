package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/auth"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
	"golang.org/x/term"
)

// osUser returns the user running the command: the user who ran sudo
// (SUDO_USER), or else the current user.
func osUser() string {
	if u := os.Getenv("SUDO_USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

// cliActor is who runs a CLI command, for meta.json and the operation log.
func cliActor() *store.Actor {
	u := osUser()
	return &store.Actor{User: u, Name: u, Via: store.ViaCLI}
}

// parseArgs parses flags placed before or after the positional arguments
// (routevolley user add NAME -admin as well as user add -admin NAME).
func parseArgs(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			return pos
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// userCmd manages the local accounts on the tester: the first admin, and
// recovery when an admin has forgotten the password. It needs no login.
func userCmd(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(os.Stderr, tr("cli.user.usage", "config", defaultConfig))
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("user "+sub, flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, tr("cli.flag.config"))
	fs.String("lang", "en", tr("cli.flag.lang"))
	var admin, mustChange, noMustChange *bool
	var display, expires *string
	switch sub {
	case "add":
		admin = fs.Bool("admin", false, tr("cli.user.flag.admin"))
		display = fs.String("name", "", tr("cli.user.flag.name"))
		expires = fs.String("expires", "", tr("cli.user.flag.expires"))
		fallthrough
	case "passwd":
		mustChange = fs.Bool("must-change", false, tr("cli.user.flag.must_change"))
		noMustChange = fs.Bool("no-must-change", false, tr("cli.user.flag.no_must_change"))
	case "list", "disable", "enable":
	default:
		fmt.Fprint(os.Stderr, tr("cli.user.usage", "config", defaultConfig))
		os.Exit(2)
	}
	pos := parseArgs(fs, args[1:])
	if sub == "list" && len(pos) != 0 || sub != "list" && len(pos) != 1 {
		fmt.Fprint(os.Stderr, tr("cli.user.usage", "config", defaultConfig))
		os.Exit(2)
	}
	if mustChange != nil && *mustChange && *noMustChange {
		return i18n.New("cli.user.must_change_both")
	}
	sys, err := config.LoadSystem(*cfgPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(sys.DataDir, 0o755); err != nil {
		return err
	}
	u, err := auth.OpenUsers(sys.DataDir)
	if err != nil {
		return err
	}
	svc := auth.NewService(u, time.Hour)
	al, err := audit.Open(sys.DataDir, time.Duration(sys.Auth.AuditRetentionDays)*24*time.Hour)
	if err != nil {
		return err
	}
	if sub == "list" {
		return listUsers(svc)
	}
	name := pos[0]
	record := func(op string, err error) {
		r := audit.Record{User: osUser(), Via: store.ViaCLI, Op: op, Target: name, OK: err == nil}
		if err != nil {
			m := i18n.Of(err)
			r.Detail = &m
		}
		al.Write(r)
	}
	// must returns whether the password must be changed at the next login:
	// by default not for an admin (who typed their own password on the
	// tester) and yes for a user (whose password an admin chose).
	must := func(isAdmin bool) bool {
		switch {
		case *mustChange:
			return true
		case *noMustChange:
			return false
		}
		return !isAdmin
	}
	switch sub {
	case "add":
		var exp *time.Time
		if *expires != "" {
			d, err := time.ParseInLocation(time.DateOnly, *expires, time.Local)
			if err != nil {
				return i18n.New("cli.user.bad_date", "value", *expires)
			}
			e := endOfDay(d)
			exp = &e
		}
		if !auth.ValidName(name) {
			return i18n.New("err.auth.bad_name", "name", name)
		}
		if _, ok, _ := u.Get(name); ok {
			return i18n.New("err.auth.exists", "name", name)
		}
		role := auth.RoleUser
		if *admin {
			role = auth.RoleAdmin
		}
		pw, err := readPassword(name)
		if err != nil {
			return err
		}
		err = svc.AddUser(auth.NewAccount{Name: name, DisplayName: *display, Role: role, Password: pw, ExpiresAt: exp, MustChange: must(*admin)})
		record(audit.OpUserAdd, err)
		if err != nil {
			return err
		}
		fmt.Println(tr("cli.user.added", "name", name, "role", roleMsg(role)))
	case "passwd":
		a, ok, err := u.Get(name)
		if err != nil {
			return err
		}
		if !ok {
			return i18n.New("err.auth.no_user", "name", name)
		}
		pw, err := readPassword(name)
		if err != nil {
			return err
		}
		m := must(a.Role == auth.RoleAdmin)
		err = svc.UpdateUser(name, auth.UserChange{Password: &pw, MustChange: &m})
		record(audit.OpPasswordReset, err)
		if err != nil {
			return err
		}
		fmt.Println(tr("cli.user.password_set", "name", name))
		if m {
			fmt.Println(tr("cli.user.must_change_next"))
		}
	case "disable", "enable":
		dis := sub == "disable"
		err := svc.UpdateUser(name, auth.UserChange{Disabled: &dis})
		if dis {
			record(audit.OpUserDisable, err)
		} else {
			record(audit.OpUserEnable, err)
		}
		if err != nil {
			return err
		}
		if dis {
			fmt.Println(tr("cli.user.disabled", "name", name))
		} else {
			fmt.Println(tr("cli.user.enabled", "name", name))
		}
	}
	return nil
}

func roleMsg(r auth.Role) i18n.Message {
	if r == auth.RoleAdmin {
		return i18n.M("ui.role.admin")
	}
	return i18n.M("ui.role.user")
}

// endOfDay returns the last second of day d: an account or token "valid
// until 2026-12-31" works through that whole day.
func endOfDay(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 23, 59, 59, 0, time.Local)
}

// readPassword reads a new password twice from the terminal without
// echoing it, or once from standard input when it is not a terminal.
func readPassword(name string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		pw := strings.TrimRight(line, "\r\n")
		return pw, auth.CheckPassword(pw)
	}
	for {
		fmt.Fprint(os.Stderr, tr("cli.user.prompt", "name", name, "min", auth.MinPasswordLen))
		a, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if err := auth.CheckPassword(string(a)); err != nil {
			fmt.Fprintln(os.Stderr, i18n.Localize(err, lang))
			continue
		}
		fmt.Fprint(os.Stderr, tr("cli.user.prompt_again"))
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if string(a) != string(b) {
			fmt.Fprintln(os.Stderr, tr("cli.user.mismatch"))
			continue
		}
		return string(a), nil
	}
}

func listUsers(svc *auth.Service) error {
	l, err := svc.ListUsers()
	if err != nil {
		return err
	}
	if len(l) == 0 {
		fmt.Println(tr("cli.user.none"))
		return nil
	}
	date := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.Local().Format("2006-01-02 15:04")
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, tr("cli.user.list_header"))
	for _, a := range l {
		state := tr("ui.users.state.enabled")
		switch {
		case a.Disabled:
			state = tr("ui.users.state.disabled")
		case a.Expired:
			state = tr("ui.users.state.expired")
		}
		if a.MustChange {
			state += ", " + tr("ui.users.state.must_change")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n", a.Name, a.DisplayName, roleMsg(a.Role).Text(lang), state, date(a.ExpiresAt), date(a.LastLogin), a.Tokens)
	}
	return w.Flush()
}
