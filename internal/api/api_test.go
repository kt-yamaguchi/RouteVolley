package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func server(t *testing.T) *httptest.Server {
	srv, _ := serverStore(t)
	return srv
}

func serverStore(t *testing.T) (*httptest.Server, *store.Store) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sys := &config.System{}
	sys.Ports.A.Ifname, sys.Ports.B.Ifname = "rvtestA", "rvtestB"
	sys.Defaults()
	eng := engine.New(sys, st, "test")
	srv := httptest.NewServer(New(eng, st, nil, Options{}).Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { eng.Wait() }) // a started test writes its result before the directory is removed
	return srv, st
}

func TestAPIBasics(t *testing.T) {
	srv := server(t)
	get := func(p string, v any) int {
		r, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if v != nil {
			json.NewDecoder(r.Body).Decode(v)
		}
		return r.StatusCode
	}
	var st engine.Status
	if get("/api/status", &st) != 200 || st.Progress.State != engine.Idle || st.Version != "test" {
		t.Fatalf("status %+v", st)
	}
	var c config.TestConfig
	if get("/api/config", &c) != 200 || len(c.Blocks) != 2 || !c.Test.Precheck {
		t.Fatalf("config %+v", c)
	}
	// an empty body must not overwrite the current configuration
	r, _ := http.Post(srv.URL+"/api/tests", "application/json", strings.NewReader("{}"))
	r.Body.Close()
	if get("/api/config", &c) != 200 || len(c.Blocks) != 2 {
		t.Fatal("current config was overwritten")
	}
	var v validationResult
	r, _ = http.Post(srv.URL+"/api/config/validate", "application/json", strings.NewReader(`{"bgp":{"local_as":1,"peer_as":1,"router_id":"192.0.2.1"},"blocks":[]}`))
	json.NewDecoder(r.Body).Decode(&v)
	r.Body.Close()
	if v.OK || v.ErrorID != "err.config.ebgp_only" || !strings.HasPrefix(v.Error, "Only eBGP") {
		t.Fatalf("validate %+v", v)
	}
	if get("/api/tests/../../etc", nil) == 200 || get("/api/nope", nil) != 404 {
		t.Fatal("bad paths accepted")
	}
	var list []store.Summary
	if get("/api/tests", &list) != 200 || list == nil {
		t.Fatal("list should be an empty array")
	}
}

func TestWebSocket(t *testing.T) {
	srv := server(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	typ, body, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageText {
		t.Fatalf("read %v %v", typ, err)
	}
	var m struct{ Type string }
	if json.Unmarshal(body, &m); m.Type != "status" {
		t.Fatalf("first message %s", body)
	}
	if err := c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Errorf("close: %v", err)
	}
}

// A page served from another origin must not be able to subscribe.
func TestWebSocketCrossOrigin(t *testing.T) {
	srv := server(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{"Origin": {"http://evil.example"}}
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/ws", &websocket.DialOptions{HTTPHeader: h})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("err=%v resp=%v", err, resp)
	}
}

// Errors are returned in the language of Accept-Language (English if none),
// with the message ID.
func TestAPILanguage(t *testing.T) {
	srv := server(t)
	do := func(method, path, lang, body string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if lang != "" {
			req.Header.Set("Accept-Language", lang)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		return r.StatusCode, m
	}
	cfg := `{"bgp":{"local_as":1,"peer_as":1,"router_id":"192.0.2.1"},"blocks":[]}`
	for lang, want := range map[string]string{
		"":               "Only eBGP is supported: the local AS and the DUT AS must differ",
		"en-US,en;q=0.9": "Only eBGP is supported: the local AS and the DUT AS must differ",
		"ja,en;q=0.8":    "eBGPのみ対応のため、自AS番号とDUTのAS番号は別の値にしてください",
	} {
		code, m := do("POST", "/api/tests", lang, cfg)
		if code != 400 || m["error"] != want || m["error_id"] != "err.config.ebgp_only" {
			t.Errorf("start %q: %d %v", lang, code, m)
		}
		_, m = do("POST", "/api/config/validate", lang, cfg)
		if m["error"] != want || m["error_id"] != "err.config.ebgp_only" {
			t.Errorf("validate %q: %v", lang, m)
		}
	}
	if code, m := do("GET", "/api/tests/20990101-000000-001/events", "ja", ""); code != 404 || m["error"] != "イベントログがありません" || m["error_id"] != "err.api.no_events" {
		t.Errorf("events: %d %v", code, m)
	}
	if code, m := do("GET", "/api/nope", "", ""); code != 404 || m["error"] != "API not found" {
		t.Errorf("not found: %d %v", code, m)
	}
}

func TestCatalog(t *testing.T) {
	srv := server(t)
	for _, l := range []string{"en", "ja"} {
		r, err := http.Get(srv.URL + "/api/i18n/" + l)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		json.NewDecoder(r.Body).Decode(&m)
		r.Body.Close()
		if r.StatusCode != 200 || m["state.idle"] == "" {
			t.Errorf("%s: %d %d messages", l, r.StatusCode, len(m))
		}
	}
	for _, l := range []string{"fr", "ja-JP", "..%2fen"} {
		r, _ := http.Get(srv.URL + "/api/i18n/" + l)
		r.Body.Close()
		if r.StatusCode != 404 {
			t.Errorf("%s: %d", l, r.StatusCode)
		}
	}
}

// Results saved before events had message IDs have only events.log; the
// JSON form returns their lines as they are.
func TestEventsJSON(t *testing.T) {
	srv, st := serverStore(t)
	id, err := st.NewID(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveEvents(id, []string{"2026-12-01T10:00:00.000000+09:00 試験を開始します", "line 2"}); err != nil {
		t.Fatal(err)
	}
	get := func() []engine.Event {
		r, err := http.Get(srv.URL + "/api/tests/" + id + "/events?format=json")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var evs []engine.Event
		json.NewDecoder(r.Body).Decode(&evs)
		return evs
	}
	if evs := get(); len(evs) != 2 || evs[0].Msg != nil || !strings.HasSuffix(evs[0].Line, "試験を開始します") {
		t.Fatalf("legacy events %+v", evs)
	}
	m := i18n.M("ev.test_end", "id", id)
	if err := store.SaveEventsJSON(st, id, []engine.Event{{At: time.Now(), Msg: &m, Line: m.String()}}); err != nil {
		t.Fatal(err)
	}
	if evs := get(); len(evs) != 1 || evs[0].Msg == nil || evs[0].Msg.ID != "ev.test_end" || evs[0].Msg.Text(i18n.JA) != "試験 "+id+" を終了しました" {
		t.Fatalf("events %+v", evs)
	}
}
