package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
)

const injectBody = `{"port_a":{"ipv4":"192.0.2.1/30","ipv6":"2001:db8:a::1/64"},
	"bgp":{"peer4":"192.0.2.2","peer6":"2001:db8:a::2","router_id":"192.0.2.1"},
	"attrs":{"as_path":"65001 65010","communities":"65001:100 no-export"}}`

func do(t *testing.T, method, url, body, acceptLang string, v any) int {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if acceptLang != "" {
		req.Header.Set("Accept-Language", acceptLang)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s %s: %v (%s)", method, url, err, b)
		}
	}
	return r.StatusCode
}

func TestInjectAPI(t *testing.T) {
	srv, st := serverStore(t)
	writePorts(t, st, testPorts)
	u := srv.URL + "/api/inject"

	var c config.InjectConfig
	if do(t, "GET", u+"/config", "", "", &c) != 200 || c.IPv4.Count != 100000 || c.Stop != config.StopWithdraw {
		t.Fatalf("defaults %+v", c)
	}
	var v injectValidation
	if do(t, "POST", u+"/validate", injectBody, "", &v) != 200 || !v.OK || v.Routes != 200000 || v.ASPath != "65001 65001 65010" {
		t.Fatalf("validate %+v", v)
	}
	if len(v.Plans) != 2 || v.Plans[0].First != "1.0.0.0" || v.Plans[0].Last != "2.134.159.255" ||
		v.Plans[1].First != "2400::" || v.Plans[0].Lengths["24"] != 100000 {
		t.Fatalf("plans %+v", v.Plans)
	}
	// Validation does not save.
	if st.LoadInject().BGP.RouterID != "" {
		t.Fatal("validate saved the settings")
	}
	// An address space error, in Japanese.
	bad := strings.Replace(injectBody, `"attrs"`, `"ipv4":{"start":"223.255.255.0","count":2},"attrs"`, 1)
	if do(t, "POST", u+"/validate", bad, "ja", &v) != 200 || v.OK || v.ErrorID != "err.routegen.inj_no_space_v4" || !strings.Contains(v.Error, "足りません") {
		t.Fatalf("no space %+v", v)
	}
	// PUT saves even settings that do not validate, and reports why.
	if do(t, "PUT", u+"/config", bad, "", &v) != 200 || v.OK || st.LoadInject().IPv4.Start != "223.255.255.0" {
		t.Fatalf("put %+v", v)
	}
	if do(t, "PUT", u+"/config", injectBody, "", &v) != 200 || !v.OK {
		t.Fatalf("put %+v", v)
	}
	if do(t, "PUT", u+"/config", `{"nope":1}`, "", nil) != 400 {
		t.Fatal("unknown key accepted")
	}

	// Port A (rvtestA) does not exist: the start fails with the reason,
	// which the status keeps.
	var e apiError
	if code := do(t, "POST", u+"/start", "", "", &e); code != 400 || e.ErrorID != "err.ports.no_interface" {
		t.Fatalf("start %d %+v", code, e)
	}
	var s engine.InjectStatus
	if do(t, "GET", u+"/status", "", "", &s) != 200 || s.State != engine.InjStopped || s.ErrorMsg == nil || s.ErrorMsg.ID != "err.ports.no_interface" {
		t.Fatalf("status %+v", s)
	}
	if code := do(t, "POST", u+"/stop", "", "", &e); code != 409 || e.ErrorID != "err.engine.inject_not_running" {
		t.Fatalf("stop %d %+v", code, e)
	}
	var all engine.Status
	if do(t, "GET", srv.URL+"/api/status", "", "", &all) != 200 || all.Inject.State != engine.InjStopped {
		t.Fatalf("status %+v", all.Inject)
	}
}
