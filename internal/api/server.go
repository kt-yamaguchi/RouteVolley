// Package api implements the REST API, the WebSocket progress feed and
// serves the embedded Web UI (design ch.11).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/auth"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

// Server bundles the HTTP handlers.
type Server struct {
	eng         *engine.Engine
	st          *store.Store
	ui          fs.FS
	auth        *auth.Service
	audit       *audit.Log
	ports       *netcfg.Manager
	idleMinutes int
}

// Options are the security settings of the server.
type Options struct {
	Auth        *auth.Service // nil: no login (auth.disabled, loopback only)
	Audit       *audit.Log    // nil: no operation log
	IdleMinutes int           // session idle timeout, shown to the Web UI
	// Ports is the port settings manager that serve started with (and gave
	// to the engine). nil: a new one for the system configuration.
	Ports *netcfg.Manager
}

// New creates the API server. ui is the static Web UI file system.
func New(eng *engine.Engine, st *store.Store, ui fs.FS, opt Options) *Server {
	if opt.Ports == nil {
		sys := eng.System()
		opt.Ports = netcfg.NewManager(st.Dir(), sys.Ports.A.Ifname, sys.Ports.B.Ifname, sys.Web.Listen)
	}
	return &Server{eng: eng, st: st, ui: ui, auth: opt.Auth, audit: opt.Audit, ports: opt.Ports, idleMinutes: opt.IdleMinutes}
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/status", s.status)
	m.HandleFunc("GET /api/system", s.system)
	m.HandleFunc("GET /api/config", s.getConfig)
	m.HandleFunc("PUT /api/config", s.putConfig)
	m.HandleFunc("GET /api/config/default", s.defaultConfig)
	m.HandleFunc("POST /api/config/validate", s.validate)
	m.HandleFunc("GET /api/profiles", s.listProfiles)
	m.HandleFunc("GET /api/profiles/{name}", s.getProfile)
	m.HandleFunc("POST /api/profiles", s.saveProfile)
	m.HandleFunc("DELETE /api/profiles/{name}", s.deleteProfile)
	m.HandleFunc("POST /api/tests", s.startTest)
	m.HandleFunc("POST /api/tests/{id}/stop", s.stopTest)
	m.HandleFunc("GET /api/tests", s.listTests)
	m.HandleFunc("GET /api/tests/{id}", s.getTest)
	m.HandleFunc("DELETE /api/tests/{id}", s.deleteTest)
	m.HandleFunc("GET /api/tests/{id}/curve", s.curve)
	m.HandleFunc("GET /api/tests/{id}/unreached", s.unreached)
	m.HandleFunc("GET /api/tests/{id}/events", s.events)
	m.HandleFunc("GET /api/tests/{id}/export", s.export)
	m.HandleFunc("GET /api/inject/config", s.getInjectConfig)
	m.HandleFunc("PUT /api/inject/config", s.putInjectConfig)
	m.HandleFunc("POST /api/inject/validate", s.validateInject)
	m.HandleFunc("POST /api/inject/start", s.startInject)
	m.HandleFunc("POST /api/inject/stop", s.stopInject)
	m.HandleFunc("GET /api/inject/status", s.injectStatus)
	m.HandleFunc("GET /api/ports", s.getPorts)
	m.HandleFunc("PUT /api/ports/{port}", s.putPort)
	m.HandleFunc("GET /api/ws", s.ws)
	m.HandleFunc("GET /api/i18n/{lang}", s.catalog)
	m.HandleFunc("POST /api/auth/login", s.login)
	m.HandleFunc("POST /api/auth/logout", s.logout)
	m.HandleFunc("GET /api/auth/me", s.getMe)
	m.HandleFunc("PUT /api/auth/password", s.changePassword)
	m.HandleFunc("GET /api/auth/tokens", s.listTokens)
	m.HandleFunc("POST /api/auth/tokens", s.createToken)
	m.HandleFunc("DELETE /api/auth/tokens/{id}", s.deleteToken)
	m.HandleFunc("GET /api/users", s.listUsers)
	m.HandleFunc("POST /api/users", s.addUser)
	m.HandleFunc("PUT /api/users/{name}", s.updateUser)
	m.HandleFunc("DELETE /api/users/{name}", s.deleteUser)
	m.HandleFunc("GET /api/audit", s.getAudit)
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, r, http.StatusNotFound, i18n.New("err.api.not_found"))
	})
	if s.ui != nil {
		m.Handle("/", http.FileServerFS(s.ui))
	}
	return securityHeaders(s.authenticate(m))
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	e.Encode(v)
}

// lang returns the language the client asked for with Accept-Language.
func lang(r *http.Request) i18n.Lang { return i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")) }

// apiError is the body of an error response: the text in the language of
// the request and the message ID (stable, for programs and tests).
type apiError struct {
	Error   string `json:"error"`
	ErrorID string `json:"error_id"`
}

func newAPIError(r *http.Request, err error) apiError {
	return apiError{Error: i18n.Localize(err, lang(r)), ErrorID: i18n.ID(err)}
}

func writeErr(w http.ResponseWriter, r *http.Request, code int, err error) {
	writeJSON(w, code, newAPIError(r, err))
}

// catalog serves the message catalog of a language to the Web UI.
func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	l, ok := i18n.Parse(r.PathValue("lang"))
	if !ok || string(l) != r.PathValue("lang") {
		writeErr(w, r, http.StatusNotFound, i18n.New("err.api.lang", "lang", r.PathValue("lang")))
		return
	}
	b, err := i18n.CatalogJSON(l)
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func readBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, 4<<20))
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.eng.Status())
}

func (s *Server) system(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{"system": s.eng.System(), "hostname": host, "version": s.eng.Status().Version, "max_routes": routegen.MaxRoutes})
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.st.LoadCurrent())
}

func (s *Server) defaultConfig(w http.ResponseWriter, r *http.Request) {
	c := config.DefaultTest()
	c.Test.Precheck, c.Test.Withdraw = true, true
	writeJSON(w, http.StatusOK, c)
}

// validationResult reports whether a configuration can be run.
type validationResult struct {
	OK       bool               `json:"ok"`
	Error    string             `json:"error,omitempty"`    // in the language of the request
	ErrorID  string             `json:"error_id,omitempty"` // message ID of Error
	Config   *config.TestConfig `json:"config,omitempty"`
	Routes   int                `json:"routes,omitempty"`
	Warnings []i18n.Message     `json:"warnings,omitempty"` // e.g. a BGP peer outside port A's subnet
}

// checkCfg returns the number of routes and the warnings, or why the
// configuration cannot run with the current port settings.
func checkCfg(c *config.TestConfig, ports config.PortAddrs) (int, []i18n.Message, error) {
	res, err := c.Resolve(ports)
	if err != nil {
		return 0, nil, err
	}
	if _, err := routegen.Generate(res.Specs); err != nil {
		return 0, nil, err
	}
	n := 0
	for _, b := range res.Specs {
		n += b.Count
	}
	return n, res.Warnings, nil
}

func (s *Server) validateCfg(r *http.Request, c *config.TestConfig) validationResult {
	addrs, err := s.eng.PortAddrs()
	var n int
	var warns []i18n.Message
	if err == nil {
		n, warns, err = checkCfg(c, addrs)
	}
	if err != nil {
		e := newAPIError(r, err)
		return validationResult{Error: e.Error, ErrorID: e.ErrorID, Config: c}
	}
	return validationResult{OK: true, Config: c, Routes: n, Warnings: warns}
}

func (s *Server) putConfig(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c, err := config.ParseTest(b)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	err = s.st.SaveCurrent(c)
	s.record(r, audit.OpConfigSave, "", err)
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.validateCfg(r, c))
}

func (s *Server) validate(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c, err := config.ParseTest(b)
	if err != nil {
		e := newAPIError(r, err)
		writeJSON(w, http.StatusOK, validationResult{Error: e.Error, ErrorID: e.ErrorID})
		return
	}
	writeJSON(w, http.StatusOK, s.validateCfg(r, c))
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	names, err := s.st.Profiles()
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, names)
}

func (s *Server) getProfile(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.LoadProfile(r.PathValue("name"))
	if err != nil {
		writeErr(w, r, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) saveProfile(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	var req struct {
		Name   string          `json:"name"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(b, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c, err := config.ParseTest(req.Config)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	err = s.st.SaveProfile(strings.TrimSpace(req.Name), c)
	s.record(r, audit.OpProfileSave, truncate(strings.TrimSpace(req.Name), 128), err)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": strings.TrimSpace(req.Name)})
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	err := s.st.DeleteProfile(r.PathValue("name"))
	s.record(r, audit.OpProfileDelete, truncate(r.PathValue("name"), 128), err)
	if err != nil {
		writeErr(w, r, http.StatusNotFound, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// startTest starts a test with the body's configuration, or the current
// configuration when the body is empty. The configuration used is saved as
// the current one.
func (s *Server) startTest(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c := s.st.LoadCurrent()
	explicit := false
	switch strings.TrimSpace(string(b)) {
	case "", "{}", "null":
	default:
		if c, err = config.ParseTest(b); err != nil {
			writeErr(w, r, http.StatusBadRequest, err)
			return
		}
		explicit = true
	}
	addrs, err := s.eng.PortAddrs()
	if err == nil {
		_, _, err = checkCfg(c, addrs)
	}
	if err != nil {
		s.record(r, audit.OpTestStart, "", err)
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	if explicit {
		_ = s.st.SaveCurrent(c) // only a configuration that passed validation
	}
	id, err := s.eng.Start(*c, from(r).actor())
	s.record(r, audit.OpTestStart, id, err)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, engine.ErrBusy) || errors.Is(err, engine.ErrInjectRunning) {
			code = http.StatusConflict
		}
		writeErr(w, r, code, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

// stopTest aborts the running test. A test started by another user is
// aborted only with ?force=1 (the Web UI asks first); otherwise the answer
// is 409 with who started it.
func (s *Server) stopTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "current" {
		id = ""
	}
	p := from(r)
	if by := s.eng.StartedBy(); by != nil && !s.mayStop(r, by) {
		writeJSON(w, http.StatusConflict, otherStarter(r, "err.api.started_by_other", by))
		return
	}
	target := id
	if target == "" {
		target = s.eng.Status().Progress.TestID
	}
	err := s.eng.Stop(id, p.actor())
	s.record(r, audit.OpTestStop, target, err)
	if err != nil {
		writeErr(w, r, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "stopping"})
}

func (s *Server) listTests(w http.ResponseWriter, r *http.Request) {
	l, err := s.st.List()
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	if l == nil {
		l = []store.Summary{}
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) (*store.Meta, bool) {
	m, err := s.st.LoadMeta(r.PathValue("id"))
	if err != nil {
		writeErr(w, r, http.StatusNotFound, err)
		return nil, false
	}
	return m, true
}

func (s *Server) getTest(w http.ResponseWriter, r *http.Request) {
	if m, ok := s.meta(w, r); ok {
		writeJSON(w, http.StatusOK, m)
	}
}

func (s *Server) deleteTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if st := s.eng.Status().Progress; st.State != engine.Idle && st.TestID == id {
		writeErr(w, r, http.StatusConflict, i18n.New("err.api.running_delete"))
		return
	}
	if _, ok := s.meta(w, r); !ok {
		return
	}
	err := s.st.Delete(id)
	s.record(r, audit.OpResultDelete, id, err)
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) curve(w http.ResponseWriter, r *http.Request) {
	m, ok := s.meta(w, r)
	if !ok {
		return
	}
	c, err := s.st.LoadCurve(m.ID, m)
	if err != nil {
		writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_curve"))
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) table(m *store.Meta) (*routegen.Table, error) {
	specs, err := m.Config.Specs()
	if err != nil {
		return nil, err
	}
	return routegen.Generate(specs)
}

func (s *Server) unreached(w http.ResponseWriter, r *http.Request) {
	m, ok := s.meta(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100000 {
		limit = 1000
	}
	recs, err := s.st.LoadArrivals(m.ID)
	if err != nil {
		writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_arrivals"))
		return
	}
	tbl, err := s.table(m)
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	list, total := store.Unreached(tbl, recs, limit)
	if list == nil {
		list = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "prefixes": list})
}

// events returns the event log of a test: events.log (English text) by
// default, or with ?format=json the events with message IDs (engine.Event)
// for display in the language of the Web UI. Results saved before events had
// message IDs have only events.log; their lines are returned as events with
// only "line" set.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p, err := s.st.EventsPath(id)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	running := s.eng.Status().Progress.TestID == id
	if r.URL.Query().Get("format") == "json" {
		evs, err := s.loadEvents(id, p)
		if err != nil {
			if !running {
				writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_events"))
				return
			}
			evs = s.eng.Events()
		}
		writeJSON(w, http.StatusOK, evs)
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if !running {
			writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_events"))
			return
		}
		b = []byte(strings.Join(engine.EventLines(s.eng.Events()), "\n") + "\n")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(b)
}

// loadEvents reads events.jsonl, or the lines of events.log (logPath) when
// the result has no events.jsonl.
func (s *Server) loadEvents(id, logPath string) ([]engine.Event, error) {
	evs := []engine.Event{}
	if jp, err := s.st.EventsJSONPath(id); err == nil {
		if b, err := os.ReadFile(jp); err == nil {
			dec := json.NewDecoder(bytes.NewReader(b))
			for {
				var ev engine.Event
				if err := dec.Decode(&ev); err == io.EOF {
					return evs, nil
				} else if err != nil {
					return nil, err
				}
				evs = append(evs, ev)
			}
		}
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l != "" {
			evs = append(evs, engine.Event{Line: l})
		}
	}
	return evs, nil
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	m, ok := s.meta(w, r)
	if !ok {
		return
	}
	format := r.URL.Query().Get("format")
	attach := func(name, ctype string) {
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="routevolley-%s-%s"`, m.ID, name))
	}
	switch format {
	case "", "csv", "curve_csv":
		c, err := s.st.LoadCurve(m.ID, m)
		if err != nil {
			writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_curve"))
			return
		}
		attach("curve.csv", "text/csv; charset=utf-8")
		store.WriteCurveCSV(w, c)
	case "prefix_csv":
		recs, err := s.st.LoadArrivals(m.ID)
		if err != nil {
			writeErr(w, r, http.StatusNotFound, i18n.New("err.api.no_arrivals"))
			return
		}
		tbl, err := s.table(m)
		if err != nil {
			writeErr(w, r, http.StatusInternalServerError, err)
			return
		}
		attach("prefixes.csv", "text/csv; charset=utf-8")
		store.WritePrefixCSV(w, tbl, recs)
	case "json":
		attach("result.json", "application/json")
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		e.Encode(m)
	default:
		writeErr(w, r, http.StatusBadRequest, i18n.New("err.api.format", "format", format))
	}
}

// wsUnauthorized closes a WebSocket whose session or token is no longer
// valid; the Web UI then shows the login page.
const wsUnauthorized websocket.StatusCode = 4001

// ws pushes engine messages (status, progress, events) to the browser. The
// client never sends data; CloseRead answers pings and notices the close.
// websocket.Accept rejects cross-origin requests by default. The connection
// is closed as soon as its session ends (logout, password change, account
// disabled) and when a periodic check finds it no longer valid (idle
// timeout, expiry).
func (s *Server) ws(w http.ResponseWriter, r *http.Request) {
	p := from(r)
	var ended <-chan struct{}
	if p.session != nil {
		ended = p.session.Done()
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := c.CloseRead(r.Context())
	ch, cancel := s.eng.Subscribe()
	defer cancel()
	send := func(v any) error {
		b, _ := json.Marshal(v)
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	if err := send(engine.Message{Type: "status", Data: s.eng.Status()}); err != nil {
		return
	}
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	check := time.NewTicker(5 * time.Second)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ended:
			c.Close(wsUnauthorized, "session ended")
			return
		case <-check.C:
			if !s.stillValid(p) {
				c.Close(wsUnauthorized, "session ended")
				return
			}
		case m, ok := <-ch:
			if !ok {
				c.Close(websocket.StatusGoingAway, "")
				return
			}
			if err := send(m); err != nil {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
