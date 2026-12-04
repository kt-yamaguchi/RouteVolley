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
	"github.com/kt-yamaguchi/routevolley/internal/store"
)

func server(t *testing.T) *httptest.Server {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sys := &config.System{}
	sys.Ports.A.Ifname, sys.Ports.B.Ifname = "rvtestA", "rvtestB"
	sys.Defaults()
	srv := httptest.NewServer(New(engine.New(sys, st, "test"), st, nil).Handler())
	t.Cleanup(srv.Close)
	return srv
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
	if v.OK || !strings.Contains(v.Error, "eBGP") {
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
