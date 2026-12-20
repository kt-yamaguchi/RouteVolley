// Package store saves and loads test results (design ch.12).
//
// Each test is stored in <data_dir>/results/<test ID>/:
//
//	meta.json     conditions, environment, metrics, end reason
//	arrivals.bin  per prefix: first/last arrival (ns from T0) and count
//	curve.csv     10 ms cumulative curve
//	events.log    BGP events, state changes and warnings (English text)
//	events.jsonl  the same events with message IDs, for display in any language
//
// The list of tests is built from the meta.json files (see
// docs/development.md for why SQLite is not used in this version).
package store

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/probe"
)

// End reasons.
const (
	EndAllReached     = "all_reached"
	EndTimeout        = "timeout"
	EndAborted        = "aborted"
	EndSessionDown    = "session_down"
	EndPrecheckFailed = "precheck_failed"
	EndError          = "error"
)

// SessionResult describes one BGP session of a test.
type SessionResult struct {
	Peer         string        `json:"peer"`
	Families     []string      `json:"families"`
	Prefixes     int           `json:"prefixes"`
	Messages     int           `json:"messages"`
	Bytes        int           `json:"bytes"`
	MaxMsgLen    int           `json:"max_msg_len"`
	FourOctetAS  bool          `json:"four_octet_as"`
	ExtendedMsg  bool          `json:"extended_msg"`
	HoldTime     int           `json:"hold_time"`
	UpdateDoneMs *float64      `json:"update_done_ms"` // T0 -> all UPDATEs written
	RxUpdates    int64         `json:"rx_updates"`     // UPDATEs received from the DUT
	Down         string        `json:"down,omitempty"` // reason if the session went down (English text)
	DownMsg      *i18n.Message `json:"down_msg,omitempty"`
}

// ProbeStats are probe counters of a test.
type ProbeStats struct {
	Sent        uint64  `json:"sent"`
	Received    uint64  `json:"received"`
	Duplicate   uint64  `json:"duplicate"`
	Stale       uint64  `json:"stale"`
	Invalid     uint64  `json:"invalid"`
	NotProbe    uint64  `json:"not_probe"`
	Drops       uint64  `json:"drops"`
	LatePeriods int64   `json:"late_periods"`
	MaxLagMs    float64 `json:"max_lag_ms"`
}

// Precheck is the result of the pre-test check (F-08).
type Precheck struct {
	Sent    uint64   `json:"sent"`
	Hits    int64    `json:"hits"`
	Samples []string `json:"samples,omitempty"`
}

// Ways a test was started or stopped.
const (
	ViaWeb = "web" // Web UI (session cookie)
	ViaAPI = "api" // API token
	ViaCLI = "cli" // routevolley run on the tester
)

// Actor is who started or stopped a test (or started route injection).
// Results saved before accounts existed have none.
type Actor struct {
	User string    `json:"user,omitempty"` // user name (the OS user for the CLI); empty without login (auth.disabled)
	Name string    `json:"name,omitempty"` // display name
	IP   string    `json:"ip,omitempty"`   // client address (empty for the CLI)
	Via  string    `json:"via"`            // web / api / cli
	At   time.Time `json:"at,omitzero"`
}

// Label returns the user name, or "(<via>)" when there is none.
func (a *Actor) Label() string {
	if a.User != "" {
		return a.User
	}
	return "(" + a.Via + ")"
}

// PortRecord is the port settings of one port used by a test.
type PortRecord struct {
	Ifname   string `json:"ifname"`
	VLAN     int    `json:"vlan,omitempty"`
	L3Ifname string `json:"l3_ifname,omitempty"` // VLAN subinterface
	IPv4     string `json:"ipv4,omitempty"`
	IPv6     string `json:"ipv6,omitempty"`
	// RxVLANOffload tells what the test did to rx-vlan-offload of the port
	// (port A with a VLAN): RxVLANTurnedOff or RxVLANAlreadyOff.
	RxVLANOffload string `json:"rx_vlan_offload,omitempty"`
}

// What the test did to rx-vlan-offload.
const (
	RxVLANTurnedOff  = "turned_off"
	RxVLANAlreadyOff = "already_off"
)

// PortsRecord is the port settings used by a test.
type PortsRecord struct {
	A PortRecord `json:"a"`
	B PortRecord `json:"b"`
}

// Meta is the content of meta.json.
type Meta struct {
	ID           string            `json:"id"`
	TestID       uint32            `json:"test_id"`
	Version      string            `json:"version"`
	StartedAt    time.Time         `json:"started_at"`
	T0At         *time.Time        `json:"t0_at,omitempty"`
	EndedAt      time.Time         `json:"ended_at"`
	EndReason    string            `json:"end_reason"`
	EndDetail    string            `json:"end_detail,omitempty"` // English text of EndDetailMsg
	EndDetailMsg *i18n.Message     `json:"end_detail_msg,omitempty"`
	Config       config.TestConfig `json:"config"`
	PortA        probe.PortInfo    `json:"port_a"`
	PortB        probe.PortInfo    `json:"port_b"`
	Ports        *PortsRecord      `json:"ports,omitempty"` // port settings in use (F-20); absent in older results
	Metrics      Metrics           `json:"metrics"`
	MetricsV4    *Metrics          `json:"metrics_v4,omitempty"`
	MetricsV6    *Metrics          `json:"metrics_v6,omitempty"`
	Sessions     []SessionResult   `json:"sessions"`
	Probe        ProbeStats        `json:"probe"`
	Precheck     *Precheck         `json:"precheck,omitempty"`
	Warnings     []string          `json:"warnings,omitempty"` // English texts of WarningsMsg
	WarningsMsg  []i18n.Message    `json:"warnings_msg,omitempty"`
	HasArrivals  bool              `json:"has_arrivals"`
	StartedBy    *Actor            `json:"started_by,omitempty"`
	StoppedBy    *Actor            `json:"stopped_by,omitempty"` // who aborted the test
}

// Summary is a row of the result list.
type Summary struct {
	ID        string    `json:"id"`
	StartedAt time.Time `json:"started_at"`
	EndReason string    `json:"end_reason"`
	Note      string    `json:"note,omitempty"`
	Metrics   Metrics   `json:"metrics"`
	V4        int       `json:"v4"`
	V6        int       `json:"v6"`
	StartedBy *Actor    `json:"started_by,omitempty"`
	StoppedBy *Actor    `json:"stopped_by,omitempty"`
}

// Store manages the data directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

// Open prepares the data directory.
func Open(dir string) (*Store, error) {
	for _, d := range []string{"results", "profiles"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, i18n.New("err.store.data_dir", "dir", dir, "err", err)
		}
	}
	return &Store{dir: dir}, nil
}

// Dir returns the data directory.
func (s *Store) Dir() string { return s.dir }

var idRe = regexp.MustCompile(`^\d{8}-\d{6}-\d{3}$`)

// NewID allocates a test ID "YYYYMMDD-hhmmss-NNN" and creates its directory.
func (s *Store) NewID(now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := now.Format("20060102-150405")
	for n := 1; n < 1000; n++ {
		id := fmt.Sprintf("%s-%03d", base, n)
		err := os.Mkdir(filepath.Join(s.dir, "results", id), 0o755)
		if err == nil {
			return id, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", i18n.New("err.store.no_id")
}

func (s *Store) path(id string, f string) (string, error) {
	if !idRe.MatchString(id) {
		return "", i18n.New("err.store.bad_id", "id", id)
	}
	return filepath.Join(s.dir, "results", id, f), nil
}

func writeFileAtomic(path string, write func(w io.Writer) error) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	if err := write(bw); err != nil {
		f.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// SaveMeta writes meta.json.
func (s *Store) SaveMeta(m *Meta) error {
	p, err := s.path(m.ID, "meta.json")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, func(w io.Writer) error {
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		return e.Encode(m)
	})
}

// LoadMeta reads meta.json.
func (s *Store) LoadMeta(id string) (*Meta, error) {
	p, err := s.path(id, "meta.json")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, i18n.New("err.store.not_found", "id", id)
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

const arrivalsMagic = "RVA1"

// SaveArrivals writes arrivals.bin: header "RVA1", uint32 count, then per
// prefix ID {int64 first_ns, int64 last_ns, uint32 count} relative to T0,
// little endian; -1 marks "not reached".
func (s *Store) SaveArrivals(id string, first, last []int64, count []uint32, t0 int64) error {
	p, err := s.path(id, "arrivals.bin")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, func(w io.Writer) error {
		var rec [20]byte
		copy(rec[:4], arrivalsMagic)
		binary.LittleEndian.PutUint32(rec[4:], uint32(len(first)))
		if _, err := w.Write(rec[:8]); err != nil {
			return err
		}
		for i := range first {
			f, l := int64(-1), int64(-1)
			if first[i] != 0 {
				f, l = first[i]-t0, last[i]-t0
			}
			binary.LittleEndian.PutUint64(rec[0:], uint64(f))
			binary.LittleEndian.PutUint64(rec[8:], uint64(l))
			binary.LittleEndian.PutUint32(rec[16:], count[i])
			if _, err := w.Write(rec[:]); err != nil {
				return err
			}
		}
		return nil
	})
}

// ArrivalRecord is one prefix's arrival data relative to T0 (-1: none).
type ArrivalRecord struct {
	FirstNs, LastNs int64
	Count           uint32
}

// LoadArrivals reads arrivals.bin.
func (s *Store) LoadArrivals(id string) ([]ArrivalRecord, error) {
	p, err := s.path(id, "arrivals.bin")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if len(b) < 8 || string(b[:4]) != arrivalsMagic {
		return nil, i18n.New("err.store.arrivals_format")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	if len(b) != 8+20*n {
		return nil, i18n.New("err.store.arrivals_length")
	}
	out := make([]ArrivalRecord, n)
	for i := range out {
		r := b[8+20*i:]
		out[i] = ArrivalRecord{int64(binary.LittleEndian.Uint64(r)), int64(binary.LittleEndian.Uint64(r[8:])), binary.LittleEndian.Uint32(r[16:])}
	}
	return out, nil
}

// SaveCurve writes curve.csv.
func (s *Store) SaveCurve(id string, c *Curve) error {
	p, err := s.path(id, "curve.csv")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, func(w io.Writer) error { return WriteCurveCSV(w, c) })
}

// WriteCurveCSV writes the curve in the export format of design ch.12.
func WriteCurveCSV(w io.Writer, c *Curve) error {
	if _, err := fmt.Fprintf(w, "elapsed_ms,reached,reached_ratio,reached_v4,reached_ratio_v4,reached_v6,reached_ratio_v6\n"); err != nil {
		return err
	}
	ratio := func(a, b int) string {
		if b == 0 {
			return ""
		}
		return strconv.FormatFloat(float64(a)/float64(b), 'f', 6, 64)
	}
	for _, p := range c.Points {
		if _, err := fmt.Fprintf(w, "%d,%d,%s,%d,%s,%d,%s\n", p.Ms, p.Reached, ratio(p.Reached, c.Total),
			p.V4, ratio(p.V4, c.TotalV4), p.V6, ratio(p.V6, c.TotalV6)); err != nil {
			return err
		}
	}
	return nil
}

// LoadCurve reads curve.csv.
func (s *Store) LoadCurve(id string, m *Meta) (*Curve, error) {
	p, err := s.path(id, "curve.csv")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c := &Curve{BucketMs: BucketMs, Total: m.Metrics.Total}
	if m.MetricsV4 != nil {
		c.TotalV4 = m.MetricsV4.Total
	}
	if m.MetricsV6 != nil {
		c.TotalV6 = m.MetricsV6.Total
	}
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fs := strings.Split(sc.Text(), ",")
		if len(fs) < 6 {
			continue
		}
		ms, _ := strconv.ParseInt(fs[0], 10, 64)
		r, _ := strconv.Atoi(fs[1])
		v4, _ := strconv.Atoi(fs[3])
		v6, _ := strconv.Atoi(fs[5])
		c.Points = append(c.Points, Point{ms, r, v4, v6})
	}
	return c, sc.Err()
}

// SaveEvents writes events.log.
func (s *Store) SaveEvents(id string, lines []string) error {
	p, err := s.path(id, "events.log")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, func(w io.Writer) error {
		for _, l := range lines {
			if _, err := io.WriteString(w, l+"\n"); err != nil {
				return err
			}
		}
		return nil
	})
}

// EventsPath returns the path of events.log.
func (s *Store) EventsPath(id string) (string, error) { return s.path(id, "events.log") }

// SaveEventsJSON writes events.jsonl: one JSON value per line.
func SaveEventsJSON[T any](s *Store, id string, events []T) error {
	p, err := s.path(id, "events.jsonl")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		for _, ev := range events {
			if err := enc.Encode(ev); err != nil {
				return err
			}
		}
		return nil
	})
}

// EventsJSONPath returns the path of events.jsonl (missing for results saved
// before events had message IDs).
func (s *Store) EventsJSONPath(id string) (string, error) { return s.path(id, "events.jsonl") }

// List returns all test summaries, newest first.
func (s *Store) List() ([]Summary, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "results"))
	if err != nil {
		return nil, err
	}
	var out []Summary
	for _, e := range ents {
		if !e.IsDir() || !idRe.MatchString(e.Name()) {
			continue
		}
		m, err := s.LoadMeta(e.Name())
		if err != nil {
			continue
		}
		sm := Summary{ID: m.ID, StartedAt: m.StartedAt, EndReason: m.EndReason, Note: m.Config.Note, Metrics: m.Metrics, StartedBy: m.StartedBy, StoppedBy: m.StoppedBy}
		if m.MetricsV4 != nil {
			sm.V4 = m.MetricsV4.Total
		}
		if m.MetricsV6 != nil {
			sm.V6 = m.MetricsV6.Total
		}
		out = append(out, sm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Delete removes a test result.
func (s *Store) Delete(id string) error {
	p, err := s.path(id, "")
	if err != nil {
		return err
	}
	return os.RemoveAll(p)
}

// ---- profiles ----

var profRe = regexp.MustCompile(`^[\p{L}\p{N}_.\- ]{1,64}$`)

func (s *Store) profPath(name string) (string, error) {
	if !profRe.MatchString(name) || strings.HasPrefix(name, ".") {
		return "", i18n.New("err.store.profile_name", "name", name)
	}
	return filepath.Join(s.dir, "profiles", name+".json"), nil
}

// Profiles lists saved profile names.
func (s *Store) Profiles() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.dir, "profiles"))
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			out = append(out, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(out)
	return out, nil
}

// LoadProfile reads a profile.
func (s *Store) LoadProfile(name string) (*config.TestConfig, error) {
	p, err := s.profPath(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, i18n.New("err.store.profile_not_found", "name", name)
	}
	return config.ParseTest(b)
}

// SaveProfile writes a profile.
func (s *Store) SaveProfile(name string, c *config.TestConfig) error {
	p, err := s.profPath(name)
	if err != nil {
		return err
	}
	return writeJSON(p, c)
}

// DeleteProfile removes a profile.
func (s *Store) DeleteProfile(name string) error {
	p, err := s.profPath(name)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

func writeJSON(p string, v any) error {
	return writeFileAtomic(p, func(w io.Writer) error {
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		return e.Encode(v)
	})
}

// LoadCurrent returns the current test configuration (or the default).
func (s *Store) LoadCurrent() *config.TestConfig {
	b, err := os.ReadFile(filepath.Join(s.dir, "current.json"))
	if err == nil {
		if c, err := config.ParseTest(b); err == nil {
			return c
		}
	}
	c := config.DefaultTest()
	c.Test.Precheck, c.Test.Withdraw = true, true
	return &c
}

// SaveCurrent stores the current test configuration.
func (s *Store) SaveCurrent(c *config.TestConfig) error {
	return writeJSON(filepath.Join(s.dir, "current.json"), c)
}

// LoadInject returns the current route injection settings (or the
// defaults when none are saved).
func (s *Store) LoadInject() *config.InjectConfig {
	b, err := os.ReadFile(filepath.Join(s.dir, "inject.json"))
	if err == nil {
		if c, err := config.ParseInject(b); err == nil {
			return c
		}
	}
	c := config.DefaultInject()
	return &c
}

// SaveInject stores the current route injection settings.
func (s *Store) SaveInject(c *config.InjectConfig) error {
	return writeJSON(filepath.Join(s.dir, "inject.json"), c)
}
