// Package audit keeps the operation log (design ch.18): who did what, from
// where, and whether it succeeded. Records are appended as JSON lines to
// <data_dir>/audit/YYYY-MM.jsonl (one file per month, local time) and
// deleted after the retention period.
package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/auth"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Operations (message IDs, shown in the language of the Web UI). Route
// injection is deliberately not recorded.
const (
	OpLogin          = "ui.audit.op.login"
	OpLogout         = "ui.audit.op.logout"
	OpUserAdd        = "ui.audit.op.user_add"
	OpUserUpdate     = "ui.audit.op.user_update"
	OpUserDisable    = "ui.audit.op.user_disable"
	OpUserEnable     = "ui.audit.op.user_enable"
	OpUserDelete     = "ui.audit.op.user_delete"
	OpPasswordChange = "ui.audit.op.password_change"
	OpPasswordReset  = "ui.audit.op.password_reset"
	OpTokenAdd       = "ui.audit.op.token_add"
	OpTokenDelete    = "ui.audit.op.token_delete"
	OpTestStart      = "ui.audit.op.test_start"
	OpTestStop       = "ui.audit.op.test_stop"
	OpConfigSave     = "ui.audit.op.config_save"
	OpProfileSave    = "ui.audit.op.profile_save"
	OpProfileDelete  = "ui.audit.op.profile_delete"
	OpResultDelete   = "ui.audit.op.result_delete"
	OpPortSet        = "ui.audit.op.port_set"
)

// Record is one entry of the operation log.
type Record struct {
	At     time.Time     `json:"at"`
	User   string        `json:"user"`             // user name (as typed, for failed logins)
	IP     string        `json:"ip,omitempty"`     // client address (empty for the CLI)
	Via    string        `json:"via,omitempty"`    // web / api / cli
	Op     string        `json:"op"`               // message ID of the operation
	Target string        `json:"target,omitempty"` // test ID, user name, profile name...
	OK     bool          `json:"ok"`
	Detail *i18n.Message `json:"detail,omitempty"` // why it failed, or what changed
}

// Log is the operation log in a data directory.
type Log struct {
	dir       string
	retention time.Duration
	mu        sync.Mutex
	now       func() time.Time
}

// Open opens the operation log of a data directory. Records older than
// retention are deleted by Prune.
func Open(dataDir string, retention time.Duration) (*Log, error) {
	dir := filepath.Join(dataDir, "audit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Log{dir: dir, retention: retention, now: time.Now}, nil
}

// SetClock replaces the clock (for tests).
func (l *Log) SetClock(now func() time.Time) { l.now = now }

func (l *Log) file(t time.Time) string {
	return filepath.Join(l.dir, t.Local().Format("2006-01")+".jsonl")
}

// lock serializes writers of this process and of other processes (the
// server and the CLI write to the same files).
func (l *Log) lock() (func(), error) {
	l.mu.Lock()
	unlock, err := auth.LockFile(filepath.Join(l.dir, ".lock"))
	if err != nil {
		l.mu.Unlock()
		return nil, err
	}
	return func() { unlock(); l.mu.Unlock() }, nil
}

// Write appends a record; At is set to now when zero.
func (l *Log) Write(r Record) error {
	if r.At.IsZero() {
		r.At = l.now()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	unlock, err := l.lock()
	if err != nil {
		return err
	}
	defer unlock()
	f, err := os.OpenFile(l.file(r.At), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Query returns the records from from (inclusive) to to (exclusive), of
// user when not empty, newest first, at most limit of them. truncated is
// set when there were more.
func (l *Log) Query(from, to time.Time, user string, limit int) (recs []Record, truncated bool, err error) {
	files, err := l.files()
	if err != nil {
		return nil, false, err
	}
	recs = []Record{}
	for _, name := range files {
		month, err := time.ParseInLocation("2006-01", strings.TrimSuffix(name, ".jsonl"), time.Local)
		if err != nil || !month.Before(to) || !month.AddDate(0, 1, 0).After(from) {
			continue
		}
		err = readFile(filepath.Join(l.dir, name), func(r Record) {
			if !r.At.Before(from) && r.At.Before(to) && (user == "" || r.User == user) {
				recs = append(recs, r)
			}
		})
		if err != nil {
			return nil, false, err
		}
	}
	slices.SortStableFunc(recs, func(a, b Record) int { return b.At.Compare(a.At) })
	if limit > 0 && len(recs) > limit {
		return recs[:limit], true, nil
	}
	return recs, false, nil
}

func (l *Log) files() ([]string, error) {
	ents, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") && len(e.Name()) == len("2006-01.jsonl") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func readFile(path string, f func(Record)) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			f(r)
		}
	}
	return sc.Err()
}

// Prune deletes the records older than the retention period: whole files
// of months that ended before it, and old lines of the month it falls in.
func (l *Log) Prune() error {
	cutoff := l.now().Add(-l.retention)
	unlock, err := l.lock()
	if err != nil {
		return err
	}
	defer unlock()
	files, err := l.files()
	if err != nil {
		return err
	}
	for _, name := range files {
		month, err := time.ParseInLocation("2006-01", strings.TrimSuffix(name, ".jsonl"), time.Local)
		if err != nil {
			continue
		}
		path := filepath.Join(l.dir, name)
		switch {
		case !month.AddDate(0, 1, 0).After(cutoff):
			if err := os.Remove(path); err != nil {
				return err
			}
		case month.Before(cutoff):
			if err := rewrite(path, cutoff); err != nil {
				return err
			}
		}
	}
	return nil
}

// rewrite keeps the lines of path at or after cutoff.
func rewrite(path string, cutoff time.Time) error {
	var buf bytes.Buffer
	dropped := false
	err := readFile(path, func(r Record) {
		if r.At.Before(cutoff) {
			dropped = true
			return
		}
		b, _ := json.Marshal(r)
		buf.Write(append(b, '\n'))
	})
	if err != nil || !dropped {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
