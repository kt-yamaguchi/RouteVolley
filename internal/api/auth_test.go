package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/auth"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func TestMain(m *testing.M) {
	auth.PasswordParams = auth.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}
	auth.TokenParams = auth.PasswordParams
	os.Exit(m.Run())
}

const testPW = "correct horse battery"

type authEnv struct {
	t     *testing.T
	srv   *httptest.Server
	svc   *auth.Service
	audit *audit.Log
}

func newAuthEnv(t *testing.T, tlsServer bool) *authEnv {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := auth.OpenUsers(dir)
	svc := auth.NewService(u, 480*time.Minute)
	al, _ := audit.Open(dir, 90*24*time.Hour)
	sys := &config.System{}
	sys.Ports.A.Ifname, sys.Ports.B.Ifname = "rvtestA", "rvtestB"
	sys.Defaults()
	ui := fstest.MapFS{"index.html": {Data: []byte("<!DOCTYPE html>")}, "app.js": {Data: []byte("//")}}
	eng := engine.New(sys, st, "test")
	t.Cleanup(func() { eng.Wait(); eng.InjectWait() })
	h := New(eng, st, ui, Options{Auth: svc, Audit: al, IdleMinutes: 480}).Handler()
	var srv *httptest.Server
	if tlsServer {
		srv = httptest.NewTLSServer(h)
	} else {
		srv = httptest.NewServer(h)
	}
	t.Cleanup(srv.Close)
	return &authEnv{t, srv, svc, al}
}

type req struct {
	method, path, body string
	cookie, token      string
	origin             string // "self" for the server's own origin
	bg                 bool
}

func (e *authEnv) do(q req, v any) (int, apiError, *http.Response) {
	e.t.Helper()
	r, _ := http.NewRequest(q.method, e.srv.URL+q.path, strings.NewReader(q.body))
	if q.body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if q.cookie != "" {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: q.cookie})
	}
	if q.token != "" {
		r.Header.Set("Authorization", "Bearer "+q.token)
	}
	switch q.origin {
	case "":
	case "self":
		r.Header.Set("Origin", e.srv.URL)
	default:
		r.Header.Set("Origin", q.origin)
	}
	if q.bg {
		r.Header.Set(bgHeader, "1")
	}
	resp, err := e.srv.Client().Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var ae apiError
	json.Unmarshal(b, &ae)
	if v != nil {
		json.Unmarshal(b, v)
	}
	return resp.StatusCode, ae, resp
}

// login returns the session cookie value.
func (e *authEnv) login(user, pw string) string {
	e.t.Helper()
	code, ae, resp := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"` + user + `","password":"` + pw + `"}`, origin: "self"}, nil)
	if code != 200 {
		e.t.Fatalf("login %s: %d %+v", user, code, ae)
	}
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie")
	return ""
}

func (e *authEnv) records() []audit.Record {
	recs, _, err := e.audit.Query(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return recs
}

func TestAuthMiddleware(t *testing.T) {
	e := newAuthEnv(t, false)
	// Without accounts: the static files and the catalogs work; the rest
	// is 401 with the instructions for creating the first admin.
	if c, _, _ := e.do(req{method: "GET", path: "/"}, nil); c != 200 {
		t.Fatalf("static %d", c)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/i18n/ja"}, nil); c != 200 {
		t.Fatalf("i18n %d", c)
	}
	if c, ae, _ := e.do(req{method: "GET", path: "/api/status"}, nil); c != 401 || ae.ErrorID != "err.auth.no_accounts" {
		t.Fatalf("no accounts %d %+v", c, ae)
	}
	if c, ae, _ := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"x","password":"y"}`, origin: "self"}, nil); c != 401 || ae.ErrorID != "err.auth.no_accounts" {
		t.Fatalf("login without accounts %d %+v", c, ae)
	}
	e.svc.AddUser(auth.NewAccount{Name: "admin", DisplayName: "Admin", Role: auth.RoleAdmin, Password: testPW})
	e.svc.AddUser(auth.NewAccount{Name: "alice", DisplayName: "Alice", Role: auth.RoleUser, Password: testPW})
	for _, p := range []string{"/api/status", "/api/tests", "/api/config", "/api/inject/status", "/api/auth/me", "/api/users", "/api/audit", "/api/ws", "/api/ports"} {
		if c, ae, _ := e.do(req{method: "GET", path: p}, nil); c != 401 || ae.ErrorID != "err.auth.required" {
			t.Errorf("GET %s without login: %d %+v", p, c, ae)
		}
	}
	if c, _, _ := e.do(req{method: "POST", path: "/api/tests", body: "{}", origin: "self"}, nil); c != 401 {
		t.Fatalf("start without login %d", c)
	}
	if c, _, _ := e.do(req{method: "PUT", path: "/api/ports/a", body: "{}", origin: "self"}, nil); c != 401 {
		t.Fatalf("port settings without login %d", c)
	}
	// Login needs this site's Origin.
	body := `{"user":"alice","password":"` + testPW + `"}`
	if c, ae, _ := e.do(req{method: "POST", path: "/api/auth/login", body: body}, nil); c != 403 || ae.ErrorID != "err.auth.origin" {
		t.Fatalf("login without Origin %d %+v", c, ae)
	}
	if c, _, _ := e.do(req{method: "POST", path: "/api/auth/login", body: body, origin: "http://evil.example"}, nil); c != 403 {
		t.Fatalf("login from another site %d", c)
	}
	if c, ae, _ := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"alice","password":"wrong password!"}`, origin: "self"}, nil); c != 401 || ae.ErrorID != "err.auth.bad_credentials" {
		t.Fatalf("bad password %d %+v", c, ae)
	}
	// Unknown users get the same message.
	if _, ae, _ := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"bob","password":"wrong password!"}`, origin: "self"}, nil); ae.ErrorID != "err.auth.bad_credentials" {
		t.Fatalf("unknown user %+v", ae)
	}
	_, _, resp := e.do(req{method: "POST", path: "/api/auth/login", body: body, origin: "self"}, nil)
	var ck *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			ck = c
		}
	}
	if ck == nil || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Secure || ck.Path != "/" {
		t.Fatalf("cookie %+v", ck)
	}
	alice := ck.Value
	var me meResponse
	if c, _, _ := e.do(req{method: "GET", path: "/api/auth/me", cookie: alice}, &me); c != 200 || me.User.Name != "alice" || me.User.DisplayName != "Alice" || me.Via != "web" || me.AuthDisabled {
		t.Fatalf("me %d %+v", c, me)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: alice}, nil); c != 200 {
		t.Fatalf("status %d", c)
	}
	// POST/PUT/DELETE with the cookie need this site's Origin.
	cfg := `{"bgp":{"local_as":65001,"peer_as":65002,"router_id":"192.0.2.1"},"blocks":[]}`
	if c, ae, _ := e.do(req{method: "PUT", path: "/api/config", body: cfg, cookie: alice}, nil); c != 403 || ae.ErrorID != "err.auth.origin" {
		t.Fatalf("PUT without Origin %d %+v", c, ae)
	}
	if c, _, _ := e.do(req{method: "PUT", path: "/api/config", body: cfg, cookie: alice, origin: "https://evil.example"}, nil); c != 403 {
		t.Fatalf("PUT from another site %d", c)
	}
	if c, _, _ := e.do(req{method: "PUT", path: "/api/config", body: cfg, cookie: alice, origin: "self"}, nil); c != 200 {
		t.Fatalf("PUT %d", c)
	}
	// Admin-only APIs.
	for _, q := range []req{{method: "GET", path: "/api/users"}, {method: "POST", path: "/api/users", body: "{}"}, {method: "PUT", path: "/api/users/alice", body: "{}"},
		{method: "DELETE", path: "/api/users/admin"}, {method: "GET", path: "/api/audit"}} {
		q.cookie, q.origin = alice, "self"
		if c, ae, _ := e.do(q, nil); c != 403 || ae.ErrorID != "err.auth.admin_only" {
			t.Errorf("%s %s as user: %d %+v", q.method, q.path, c, ae)
		}
	}
	admin := e.login("admin", testPW)
	var users []auth.UserInfo
	if c, _, _ := e.do(req{method: "GET", path: "/api/users", cookie: admin}, &users); c != 200 || len(users) != 2 {
		t.Fatalf("users %d %+v", c, users)
	}
	// Logout ends the session.
	if c, _, _ := e.do(req{method: "POST", path: "/api/auth/logout", cookie: alice, origin: "self"}, nil); c != 204 {
		t.Fatalf("logout %d", c)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: alice}, nil); c != 401 {
		t.Fatalf("after logout %d", c)
	}
}

func TestSecureCookieOverTLS(t *testing.T) {
	e := newAuthEnv(t, true)
	e.svc.AddUser(auth.NewAccount{Name: "admin", Role: auth.RoleAdmin, Password: testPW})
	_, _, resp := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"admin","password":"` + testPW + `"}`, origin: "self"}, nil)
	if c := resp.Cookies(); len(c) != 1 || !c[0].Secure || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie %+v", c)
	}
	if resp.Header.Get("Strict-Transport-Security") == "" {
		t.Fatal("no HSTS")
	}
}

func TestAccountsAndTokensAPI(t *testing.T) {
	e := newAuthEnv(t, false)
	e.svc.AddUser(auth.NewAccount{Name: "admin", Role: auth.RoleAdmin, Password: testPW})
	admin := e.login("admin", testPW)
	post := func(cookie, path, body string) (int, apiError) {
		c, ae, _ := e.do(req{method: "POST", path: path, body: body, cookie: cookie, origin: "self"}, nil)
		return c, ae
	}
	put := func(cookie, path, body string) (int, apiError) {
		c, ae, _ := e.do(req{method: "PUT", path: path, body: body, cookie: cookie, origin: "self"}, nil)
		return c, ae
	}
	exp := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if c, ae := post(admin, "/api/users", `{"name":"vendor","display_name":"Vendor X","role":"user","password":"initial password 1","expires_at":"`+exp+`"}`); c != 201 {
		t.Fatalf("add %d %+v", c, ae)
	}
	if c, ae := post(admin, "/api/users", `{"name":"short","role":"user","password":"short"}`); c != 400 || ae.ErrorID != "err.auth.password_short" {
		t.Fatalf("short %d %+v", c, ae)
	}
	// The new account must change its password first.
	vendor := e.login("vendor", "initial password 1")
	if c, ae, _ := e.do(req{method: "GET", path: "/api/status", cookie: vendor}, nil); c != 403 || ae.ErrorID != "err.auth.must_change" {
		t.Fatalf("before change %d %+v", c, ae)
	}
	var me meResponse
	if e.do(req{method: "GET", path: "/api/auth/me", cookie: vendor}, &me); !me.User.MustChange {
		t.Fatal("must_change not shown")
	}
	if c, ae := put(vendor, "/api/auth/password", `{"current":"initial password 1","new":"my own password"}`); c != 204 {
		t.Fatalf("change %d %+v", c, ae)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: vendor}, nil); c != 200 {
		t.Fatalf("after change %d", c)
	}
	// API tokens: shown once, used with Bearer, without Origin.
	var tok struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	c, ae, _ := e.do(req{method: "POST", path: "/api/auth/tokens", body: `{"name":"ci"}`, cookie: vendor, origin: "self"}, &tok)
	if c != 201 || !strings.HasPrefix(tok.Token, "rv_") {
		t.Fatalf("token %d %+v", c, ae)
	}
	var list []auth.TokenInfo
	if e.do(req{method: "GET", path: "/api/auth/tokens", token: tok.Token}, &list); len(list) != 1 || list[0].Name != "ci" {
		t.Fatalf("list %+v", list)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), "argon2") || strings.Contains(string(b), tok.Token) {
		t.Fatal("secret listed")
	}
	if c, _, _ := e.do(req{method: "PUT", path: "/api/config", body: `{"blocks":[]}`, token: tok.Token}, nil); c != 200 {
		t.Fatalf("PUT with token %d", c)
	}
	if e.do(req{method: "GET", path: "/api/auth/me", token: tok.Token}, &me); me.Via != "api" || me.User.Name != "vendor" {
		t.Fatalf("token me %+v", me)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/users", token: tok.Token}, nil); c != 403 {
		t.Fatal("user token reached admin API")
	}
	if c, ae, _ := e.do(req{method: "GET", path: "/api/status", token: tok.Token + "x"}, nil); c != 401 || ae.ErrorID != "err.auth.bad_token" {
		t.Fatalf("bad token %d %+v", c, ae)
	}
	// Disabling the account ends its session and its tokens.
	if c, ae := put(admin, "/api/users/vendor", `{"disabled":true}`); c != 204 {
		t.Fatalf("disable %d %+v", c, ae)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: vendor}, nil); c != 401 {
		t.Fatal("session of disabled account valid")
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", token: tok.Token}, nil); c != 401 {
		t.Fatal("token of disabled account valid")
	}
	// Re-enable, clear the expiry, reset the password.
	if c, ae := put(admin, "/api/users/vendor", `{"disabled":false,"expires_at":null,"password":"reset password 12"}`); c != 204 {
		t.Fatalf("update %d %+v", c, ae)
	}
	var users []auth.UserInfo
	e.do(req{method: "GET", path: "/api/users", cookie: admin}, &users)
	if users[1].ExpiresAt != nil || users[1].Disabled || !users[1].MustChange {
		t.Fatalf("after update %+v", users[1])
	}
	// The last admin is protected.
	if c, ae := put(admin, "/api/users/admin", `{"role":"user"}`); c != 400 || ae.ErrorID != "err.auth.last_admin" {
		t.Fatalf("demote last admin %d %+v", c, ae)
	}
	if c, ae, _ := e.do(req{method: "DELETE", path: "/api/users/admin", cookie: admin, origin: "self"}, nil); c != 409 || ae.ErrorID != "err.auth.last_admin" {
		t.Fatalf("delete last admin %d %+v", c, ae)
	}
	if c, _, _ := e.do(req{method: "DELETE", path: "/api/users/nobody", cookie: admin, origin: "self"}, nil); c != 404 {
		t.Fatal("delete unknown user")
	}
	if c, _, _ := e.do(req{method: "DELETE", path: "/api/users/vendor", cookie: admin, origin: "self"}, nil); c != 204 {
		t.Fatal("delete")
	}
	// The operation log has all of it.
	ops := map[string]int{}
	for _, r := range e.records() {
		ops[r.Op]++
		if r.Op == audit.OpUserDisable && (r.User != "admin" || r.Target != "vendor" || !r.OK || r.Via != "web" || r.IP != "127.0.0.1") {
			t.Errorf("disable record %+v", r)
		}
		if r.Op == audit.OpConfigSave && r.Via != "api" {
			t.Errorf("token record %+v", r)
		}
	}
	for op, n := range map[string]int{audit.OpLogin: 2, audit.OpUserAdd: 2, audit.OpPasswordChange: 1, audit.OpTokenAdd: 1, audit.OpConfigSave: 1,
		audit.OpUserDisable: 1, audit.OpUserEnable: 1, audit.OpPasswordReset: 1, audit.OpUserUpdate: 2, audit.OpUserDelete: 3} {
		if ops[op] != n {
			t.Errorf("%s: %d records, want %d (%v)", op, ops[op], n, ops)
		}
	}
	var res struct {
		Records []audit.Record `json:"records"`
	}
	today := time.Now().Format(time.DateOnly)
	if c, _, _ := e.do(req{method: "GET", path: "/api/audit?from=" + today + "&to=" + today + "&user=vendor", cookie: admin}, &res); c != 200 || len(res.Records) != 4 {
		t.Fatalf("audit query %d %+v", c, res.Records)
	}
	if c, _, _ := e.do(req{method: "GET", path: "/api/audit?from=12/01", cookie: admin}, nil); c != 400 {
		t.Fatal("bad date accepted")
	}
}

func TestFailedLoginRecorded(t *testing.T) {
	e := newAuthEnv(t, false)
	e.svc.AddUser(auth.NewAccount{Name: "admin", Role: auth.RoleAdmin, Password: testPW})
	for range 5 {
		e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"admin","password":"wrong password!"}`, origin: "self"}, nil)
	}
	c, ae, _ := e.do(req{method: "POST", path: "/api/auth/login", body: `{"user":"admin","password":"` + testPW + `"}`, origin: "self"}, nil)
	if c != 429 || ae.ErrorID != "err.auth.locked" {
		t.Fatalf("locked %d %+v", c, ae)
	}
	recs := e.records()
	if len(recs) != 6 || recs[0].OK || recs[0].Detail == nil || recs[0].Detail.ID != "ui.audit.why.locked" ||
		recs[5].Detail.ID != "ui.audit.why.bad_password" || recs[5].User != "admin" {
		t.Fatalf("records %+v", recs)
	}
}

// Route injection is shown with who started it but never written to the
// operation log.
func TestInjectNotAudited(t *testing.T) {
	e := newAuthEnv(t, false)
	e.svc.AddUser(auth.NewAccount{Name: "alice", Role: auth.RoleUser, Password: testPW})
	alice := e.login("alice", testPW)
	n := len(e.records())
	for _, q := range []req{
		{method: "PUT", path: "/api/inject/config", body: injectBody},
		{method: "POST", path: "/api/inject/validate", body: injectBody},
		{method: "POST", path: "/api/inject/start", body: injectBody},
		{method: "POST", path: "/api/inject/stop"},
		{method: "POST", path: "/api/inject/stop?force=1"},
	} {
		q.cookie, q.origin = alice, "self"
		if c, ae, _ := e.do(q, nil); c == 401 || c == 403 {
			t.Fatalf("%s %s: %d %+v", q.method, q.path, c, ae)
		}
	}
	if recs := e.records(); len(recs) != n {
		t.Fatalf("route injection recorded: %+v", recs[:len(recs)-n])
	}
}

func TestStopOthers(t *testing.T) {
	e := newAuthEnv(t, false)
	s := &Server{auth: e.svc}
	by := &store.Actor{User: "alice", Name: "Alice", Via: "web", At: time.Date(2026, 12, 12, 9, 30, 5, 0, time.Local)}
	r := func(user, query string) *http.Request {
		q := httptest.NewRequest("POST", "/api/tests/current/stop"+query, nil)
		p := &principal{id: &auth.Identity{Name: user}, via: "web"}
		return q.WithContext(context.WithValue(q.Context(), ctxKey{}, p))
	}
	if !s.mayStop(r("alice", ""), by) || s.mayStop(r("bob", ""), by) || !s.mayStop(r("bob", "?force=1"), by) {
		t.Fatal("mayStop")
	}
	if !(&Server{}).mayStop(r("", ""), by) {
		t.Fatal("no login: anyone stops")
	}
	q := r("bob", "")
	q.Header.Set("Accept-Language", "ja")
	o := otherStarter(q, "err.api.started_by_other", by)
	if o.ErrorID != "err.api.started_by_other" || !strings.Contains(o.Error, "Alice さんが 2026-12-12 09:30:05 に開始") || o.StartedBy.User != "alice" {
		t.Fatalf("%+v", o)
	}
}

// The WebSocket closes when its session ends.
func TestWebSocketSessionEnd(t *testing.T) {
	e := newAuthEnv(t, false)
	e.svc.AddUser(auth.NewAccount{Name: "alice", Role: auth.RoleUser, Password: testPW})
	alice := e.login("alice", testPW)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/api/ws"
	if _, resp, err := websocket.Dial(ctx, wsURL, nil); err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatalf("WebSocket without login: %v", err)
	}
	h := http.Header{}
	h.Set("Cookie", cookieName+"="+alice)
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if _, _, err := c.Read(ctx); err != nil { // the status
		t.Fatal(err)
	}
	e.do(req{method: "POST", path: "/api/auth/logout", cookie: alice, origin: "self"}, nil)
	for {
		if _, _, err := c.Read(ctx); err != nil {
			if websocket.CloseStatus(err) != wsUnauthorized {
				t.Fatalf("closed with %v", err)
			}
			break
		}
	}
}

// Background requests of the Web UI do not keep a session alive.
func TestBackgroundRequests(t *testing.T) {
	e := newAuthEnv(t, false)
	now := time.Now()
	e.svc.SetClock(func() time.Time { return now })
	e.svc.AddUser(auth.NewAccount{Name: "alice", Role: auth.RoleUser, Password: testPW})
	alice := e.login("alice", testPW)
	// 200 + 200 minutes of background requests only: still within 480.
	for range 2 {
		now = now.Add(200 * time.Minute)
		if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: alice, bg: true}, nil); c != 200 {
			t.Fatalf("background request %d", c)
		}
	}
	// 600 minutes since the last real activity.
	now = now.Add(200 * time.Minute)
	if c, _, _ := e.do(req{method: "GET", path: "/api/status", cookie: alice}, nil); c != 401 {
		t.Fatalf("session kept alive by background requests: %d", c)
	}
}
