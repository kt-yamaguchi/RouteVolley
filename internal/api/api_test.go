package api

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("GET /api/ws HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("handshake %v %+v", err, resp)
	}
	h := make([]byte, 4)
	if _, err := br.Read(h[:2]); err != nil || h[0] != 0x81 {
		t.Fatalf("frame header %x %v", h, err)
	}
	n := int(h[1] & 0x7f)
	if n == 126 {
		br.Read(h[2:4])
		n = int(h[2])<<8 | int(h[3])
	}
	body := make([]byte, n)
	if _, err := readFull(br, body); err != nil {
		t.Fatal(err)
	}
	var m struct{ Type string }
	if json.Unmarshal(body, &m); m.Type != "status" {
		t.Fatalf("first message %s", body)
	}
}

func readFull(r *bufio.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		k, err := r.Read(b[n:])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
