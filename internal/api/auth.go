package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/auth"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

const (
	cookieName = "rv_session"
	// bgHeader marks requests the Web UI makes on its own (reloading the
	// status after a reconnect); they do not count as activity.
	bgHeader = "X-RV-Background"
	// clientHeader is sent by the Web UI, to tell web from api when
	// authentication is disabled.
	clientHeader = "X-RV-Client"
)

// principal is who makes a request.
type principal struct {
	id      *auth.Identity // nil when authentication is disabled
	session *auth.Session  // the login session (nil for API tokens)
	token   string         // the API token (for re-checking a WebSocket)
	via     string         // store.ViaWeb / store.ViaAPI
	ip      string
}

type ctxKey struct{}

func from(r *http.Request) *principal {
	p, _ := r.Context().Value(ctxKey{}).(*principal)
	if p == nil {
		return &principal{via: store.ViaAPI, ip: clientIP(r)}
	}
	return p
}

// actor returns who makes the request, for meta.json and the status.
func (p *principal) actor() *store.Actor {
	a := &store.Actor{IP: p.ip, Via: p.via}
	if p.id != nil {
		a.User, a.Name = p.id.Name, p.id.DisplayName
	}
	return a
}

func (p *principal) user() string {
	if p.id == nil {
		return ""
	}
	return p.id.Name
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// isPublic reports whether a request needs no login: the static files of
// the Web UI, the message catalogs and the login itself.
func isPublic(r *http.Request) bool {
	p := r.URL.Path
	return !strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/api/i18n/") || (r.Method == http.MethodPost && p == "/api/auth/login")
}

// adminOnly reports whether a path is for admins only.
func adminOnly(p string) bool {
	return p == "/api/users" || strings.HasPrefix(p, "/api/users/") || p == "/api/audit"
}

// allowedBeforeChange are the requests allowed while the user must change
// the password given by an admin.
func allowedBeforeChange(r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /api/auth/me", "PUT /api/auth/password", "POST /api/auth/logout":
		return true
	}
	return false
}

func unsafeMethod(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
}

// sameOrigin reports whether the Origin header names this site. Browsers
// send it with every POST/PUT/DELETE; a request from another site (CSRF)
// or without the header is refused when it relies on the session cookie.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return u.Scheme == scheme && strings.EqualFold(u.Host, r.Host)
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:]), true
	}
	return "", false
}

// authenticate is the one place where requests are authenticated: every
// handler behind it can rely on from(r). It answers 401 without a valid
// session or token, and 403 for admin-only APIs, for requests from another
// site, and while the password must be changed.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := &principal{via: store.ViaAPI, ip: clientIP(r)}
		if r.Header.Get(clientHeader) == "web" {
			p.via = store.ViaWeb
		}
		serve := func() { next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))) }
		if isPublic(r) {
			if unsafeMethod(r.Method) && !sameOrigin(r) {
				writeErr(w, r, http.StatusForbidden, i18n.New("err.auth.origin"))
				return
			}
			serve()
			return
		}
		if s.auth == nil { // auth.disabled: still refuse cross-site requests from browsers
			if unsafeMethod(r.Method) && r.Header.Get("Origin") != "" && !sameOrigin(r) {
				writeErr(w, r, http.StatusForbidden, i18n.New("err.auth.origin"))
				return
			}
			serve()
			return
		}
		if tok, ok := bearer(r); ok {
			id, _, err := s.auth.TokenAuth(tok)
			if err != nil {
				writeErr(w, r, http.StatusUnauthorized, err)
				return
			}
			p.id, p.token, p.via = id, tok, store.ViaAPI
		} else if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
			touch := r.Header.Get(bgHeader) == "" && r.URL.Path != "/api/ws"
			sess, id, err := s.auth.Session(c.Value, touch)
			if err != nil {
				clearCookie(w, r)
				writeErr(w, r, http.StatusUnauthorized, err)
				return
			}
			if unsafeMethod(r.Method) && !sameOrigin(r) {
				writeErr(w, r, http.StatusForbidden, i18n.New("err.auth.origin"))
				return
			}
			p.id, p.session, p.via = id, sess, store.ViaWeb
		} else {
			err := error(auth.ErrNoSession)
			if n, cerr := s.auth.Users.Count(); cerr == nil && n == 0 {
				err = auth.ErrNoAccounts
			}
			writeErr(w, r, http.StatusUnauthorized, err)
			return
		}
		if p.id.MustChange && !allowedBeforeChange(r) {
			writeErr(w, r, http.StatusForbidden, i18n.New("err.auth.must_change"))
			return
		}
		if adminOnly(r.URL.Path) && !p.id.IsAdmin() {
			writeErr(w, r, http.StatusForbidden, i18n.New("err.auth.admin_only"))
			return
		}
		serve()
	})
}

func setCookie(w http.ResponseWriter, r *http.Request, value string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/", HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode})
}

func clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode})
}

// stillValid reports whether the principal of a long-lived request (the
// WebSocket) may still use the API.
func (s *Server) stillValid(p *principal) bool {
	switch {
	case s.auth == nil || p.id == nil:
		return true
	case p.session != nil:
		_, _, err := s.auth.Session(p.session.ID, false)
		return err == nil
	default:
		_, _, err := s.auth.TokenAuth(p.token)
		return err == nil
	}
}

// ---- operation log -----------------------------------------------------------------

// record writes an operation of the request's user to the operation log.
func (s *Server) record(r *http.Request, op, target string, err error) {
	s.recordDetail(r, op, target, nil, err)
}

// recordDetail records an operation with what it changed (detail). When the
// operation failed, the reason replaces the detail.
func (s *Server) recordDetail(r *http.Request, op, target string, detail *i18n.Message, err error) {
	p := from(r)
	s.writeAudit(audit.Record{User: p.user(), IP: p.ip, Via: p.via, Op: op, Target: target, Detail: detail}, err)
}

func (s *Server) writeAudit(rec audit.Record, err error) {
	if s.audit == nil {
		return
	}
	rec.OK = err == nil
	if err != nil {
		m := i18n.Of(err)
		rec.Detail = &m
	}
	s.audit.Write(rec)
}

// loginFailures are the reasons of failed logins written to the operation
// log (the client is told only ErrBadCredentials or the lock).
var loginFailures = map[auth.LoginFailure]string{
	auth.FailUnknownUser: "ui.audit.why.unknown_user",
	auth.FailBadPassword: "ui.audit.why.bad_password",
	auth.FailDisabled:    "ui.audit.why.disabled",
	auth.FailExpired:     "ui.audit.why.expired",
	auth.FailLocked:      "ui.audit.why.locked",
	auth.FailNoAccounts:  "ui.audit.why.no_accounts",
}

// ---- /api/auth ---------------------------------------------------------------------

// meResponse is the response of GET /api/auth/me and of a login.
type meResponse struct {
	AuthDisabled bool           `json:"auth_disabled"`
	User         *auth.Identity `json:"user,omitempty"`
	Via          string         `json:"via"`
	IdleMinutes  int            `json:"idle_minutes,omitempty"`
}

func (s *Server) me(r *http.Request, p *principal) meResponse {
	return meResponse{AuthDisabled: s.auth == nil, User: p.id, Via: p.via, IdleMinutes: s.idleMinutes}
}

func decode(r *http.Request, v any) error {
	b, err := readBody(r)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return i18n.New("err.api.bad_json", "err", err)
	}
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		writeErr(w, r, http.StatusBadRequest, i18n.New("err.auth.disabled_mode"))
		return
	}
	var req struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	req.User = strings.TrimSpace(req.User)
	sess, id, why, err := s.auth.Login(r.Context(), req.User, req.Password, clientIP(r))
	rec := audit.Record{User: truncate(req.User, 64), IP: clientIP(r), Via: store.ViaWeb, Op: audit.OpLogin}
	if err != nil {
		var detail error = err
		if m, ok := loginFailures[why]; ok {
			detail = i18n.New(m)
		}
		s.writeAudit(rec, detail)
		code := http.StatusUnauthorized
		var le *auth.LockedError
		if errors.As(err, &le) {
			code = http.StatusTooManyRequests
		} else if !errors.Is(err, auth.ErrBadCredentials) && !errors.Is(err, auth.ErrNoAccounts) {
			code = http.StatusInternalServerError
		}
		writeErr(w, r, code, err)
		return
	}
	s.writeAudit(rec, nil)
	setCookie(w, r, sess.ID)
	writeJSON(w, http.StatusOK, s.me(r, &principal{id: id, session: sess, via: store.ViaWeb}))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	p := from(r)
	if s.auth != nil && p.session != nil {
		s.auth.Logout(p.session.ID)
		s.record(r, audit.OpLogout, "", nil)
	}
	clearCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.me(r, from(r)))
}

// account returns the logged-in user, or answers 400 when authentication is
// disabled (there are no accounts to manage then).
func (s *Server) account(w http.ResponseWriter, r *http.Request) (*principal, bool) {
	p := from(r)
	if s.auth == nil || p.id == nil {
		writeErr(w, r, http.StatusBadRequest, i18n.New("err.auth.disabled_mode"))
		return nil, false
	}
	return p, true
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	p, ok := s.account(w, r)
	if !ok {
		return
	}
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	keep := ""
	if p.session != nil {
		keep = p.session.ID
	}
	err := s.auth.ChangePassword(p.id.Name, req.Current, req.New, keep)
	s.record(r, audit.OpPasswordChange, p.id.Name, err)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// parseTime parses an expiry date sent by a client (RFC 3339; empty or
// null for none).
func parseTime(s *string) (*time.Time, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, *s)
	if err != nil {
		return nil, i18n.New("err.auth.bad_time", "value", *s)
	}
	return &t, nil
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	p, ok := s.account(w, r)
	if !ok {
		return
	}
	l, err := s.auth.Tokens(p.id.Name)
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.account(w, r)
	if !ok {
		return
	}
	var req struct {
		Name      string  `json:"name"`
		ExpiresAt *string `json:"expires_at"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	exp, err := parseTime(req.ExpiresAt)
	var secret string
	var info auth.TokenInfo
	if err == nil {
		secret, info, err = s.auth.CreateToken(p.id.Name, req.Name, exp)
	}
	target := strings.TrimSpace(req.Name)
	if info.ID != "" {
		target += " (" + info.ID + ")"
	}
	s.record(r, audit.OpTokenAdd, target, err)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		auth.TokenInfo
		Token string `json:"token"`
	}{info, secret})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.account(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	name, err := s.auth.DeleteToken(p.id.Name, id)
	s.record(r, audit.OpTokenDelete, strings.TrimSpace(name+" ("+id+")"), err)
	if err != nil {
		writeErr(w, r, http.StatusNotFound, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- /api/users (admins) -------------------------------------------------------------

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.account(w, r); !ok {
		return
	}
	l, err := s.auth.ListUsers()
	if err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) addUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.account(w, r); !ok {
		return
	}
	var req struct {
		Name        string  `json:"name"`
		DisplayName string  `json:"display_name"`
		Role        string  `json:"role"`
		Password    string  `json:"password"`
		ExpiresAt   *string `json:"expires_at"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	exp, err := parseTime(req.ExpiresAt)
	if err == nil {
		// An account made by an admin changes its password at the first login.
		err = s.auth.AddUser(auth.NewAccount{Name: req.Name, DisplayName: strings.TrimSpace(req.DisplayName), Role: auth.Role(req.Role),
			Password: req.Password, ExpiresAt: exp, MustChange: true})
	}
	s.record(r, audit.OpUserAdd, truncate(req.Name, 64), err)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Name})
}

// updateUser changes an account: any of display_name, role, disabled,
// expires_at (null or "" for none) and password (a reset: the user must
// change it at the next login).
func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.account(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	var raw map[string]json.RawMessage
	if err := decode(r, &raw); err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	var req struct {
		DisplayName *string `json:"display_name"`
		Role        *string `json:"role"`
		Disabled    *bool   `json:"disabled"`
		ExpiresAt   *string `json:"expires_at"`
		Password    *string `json:"password"`
	}
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, &req); err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.New("err.api.bad_json", "err", err))
		return
	}
	c := auth.UserChange{DisplayName: req.DisplayName, Disabled: req.Disabled, Password: req.Password}
	if req.DisplayName != nil {
		v := strings.TrimSpace(*req.DisplayName)
		c.DisplayName = &v
	}
	if req.Role != nil {
		role := auth.Role(*req.Role)
		c.Role = &role
	}
	var err error
	if _, ok := raw["expires_at"]; ok {
		c.SetExpiry = true
		c.ExpiresAt, err = parseTime(req.ExpiresAt)
	}
	if req.Password != nil {
		yes := true
		c.MustChange = &yes
	}
	var before *auth.Account
	if err == nil {
		before, _, _ = s.auth.Users.Get(name)
		err = s.auth.UpdateUser(name, c)
	}
	// One record per kind of change.
	var ops []string
	if req.Disabled != nil && (before == nil || before.Disabled != *req.Disabled) {
		ops = append(ops, map[bool]string{true: audit.OpUserDisable, false: audit.OpUserEnable}[*req.Disabled])
	}
	if req.Password != nil {
		ops = append(ops, audit.OpPasswordReset)
	}
	if req.DisplayName != nil || req.Role != nil || c.SetExpiry || len(ops) == 0 {
		ops = append(ops, audit.OpUserUpdate)
	}
	for _, op := range ops {
		s.record(r, op, name, err)
	}
	if err != nil {
		code := http.StatusBadRequest
		if before == nil {
			code = http.StatusNotFound
		}
		writeErr(w, r, code, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.account(w, r); !ok {
		return
	}
	name := r.PathValue("name")
	err := s.auth.DeleteUser(name)
	s.record(r, audit.OpUserDelete, name, err)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, auth.ErrLastAdmin) {
			code = http.StatusConflict
		} else if i18n.ID(err) == "err.auth.no_user" {
			code = http.StatusNotFound
		}
		writeErr(w, r, code, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- /api/audit (admins) -------------------------------------------------------------

const auditLimit = 5000

// getAudit returns the operation log between from and to (YYYY-MM-DD,
// local time, both days included; by default the last 7 days), of user
// when given, newest first.
func (s *Server) getAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	day := func(v string, def time.Time) (time.Time, error) {
		if v == "" {
			return def, nil
		}
		t, err := time.ParseInLocation(time.DateOnly, v, time.Local)
		if err != nil {
			return t, i18n.New("err.api.bad_date", "value", v)
		}
		return t, nil
	}
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	to, err := day(q.Get("to"), today)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	from, err := day(q.Get("from"), to.AddDate(0, 0, -6))
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	resp := struct {
		Records   []audit.Record `json:"records"`
		Truncated bool           `json:"truncated"`
		Limit     int            `json:"limit"`
	}{Records: []audit.Record{}, Limit: auditLimit}
	if s.audit != nil {
		resp.Records, resp.Truncated, err = s.audit.Query(from, to.AddDate(0, 0, 1), strings.TrimSpace(q.Get("user")), auditLimit)
		if err != nil {
			writeErr(w, r, http.StatusInternalServerError, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- stopping what another user started --------------------------------------------

// mayStop reports whether the request may stop a test or route injection
// started by by without ?force=1: when it is the same user, or when there
// is no login.
func (s *Server) mayStop(r *http.Request, by *store.Actor) bool {
	return s.auth == nil || by.User == from(r).user() || r.URL.Query().Get("force") == "1"
}

// startedByError is the 409 answer to stopping what another user started.
type startedByError struct {
	apiError
	StartedBy *store.Actor `json:"started_by"`
}

func otherStarter(r *http.Request, id string, by *store.Actor) startedByError {
	name := by.Name
	if name == "" {
		name = by.Label()
	}
	at := by.At.Local().Format(time.DateTime)
	return startedByError{apiError: newAPIError(r, i18n.New(id, "name", name, "at", at)), StartedBy: by}
}
