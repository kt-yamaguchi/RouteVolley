package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const sample = `
# RouteVolley system configuration
web:
  listen: "0.0.0.0:8080"
data_dir: "/var/lib/routevolley"
ports:
  a: { ifname: "ens1f0", xdp_mode: "auto", queues: 0 }   # 0 = all queues
  b: { ifname: "ens1f1", xdp_mode: "auto", queues: 0 }
cpu:
  tx_cores: [2, 3]
  rx_cores: [4, 5]
`

func TestLoadSystem(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(p, []byte(sample), 0o644)
	s, err := LoadSystem(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Web.Listen != "0.0.0.0:8080" || s.Ports.A.Ifname != "ens1f0" || s.Ports.B.XDPMode != "auto" ||
		!reflect.DeepEqual(s.CPU.TxCores, []int{2, 3}) || s.Ports.A.Driver != "auto" || s.TxWorkers() != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestYAMLSubset(t *testing.T) {
	v, err := parseYAML(`
a:
  - 1
  - "two # not a comment"
  - { x: 'y', z: [1, 2, {q: r}] }
b:
  c: true
  d: ~
e:
- name: one
  val: 1
- name: two
f: "x: y"
`)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	a := m["a"].([]any)
	if a[0] != int64(1) || a[1] != "two # not a comment" {
		t.Errorf("a=%v", a)
	}
	if a[2].(map[string]any)["z"].([]any)[2].(map[string]any)["q"] != "r" {
		t.Errorf("flow=%v", a[2])
	}
	if m["b"].(map[string]any)["c"] != true || m["b"].(map[string]any)["d"] != nil {
		t.Errorf("b=%v", m["b"])
	}
	e := m["e"].([]any)
	if len(e) != 2 || e[0].(map[string]any)["val"] != int64(1) || e[1].(map[string]any)["name"] != "two" {
		t.Errorf("e=%v", e)
	}
	if m["f"] != "x: y" {
		t.Errorf("f=%v", m["f"])
	}
	for _, bad := range []string{"a: [1, 2", "a: 1\n  b: 2", "a: 1\na: 2"} {
		if _, err := parseYAML(bad); err == nil {
			t.Errorf("want error for %q", bad)
		}
	}
}

func TestUnknownKey(t *testing.T) {
	var s System
	if err := UnmarshalYAML([]byte("webb:\n  listen: x\n"), &s); err == nil || !strings.Contains(err.Error(), "webb") {
		t.Fatalf("err=%v", err)
	}
}

func TestResolveDefault(t *testing.T) {
	c := DefaultTest()
	r, err := c.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if !r.HasV4 || !r.HasV6 || r.RouterID.String() != "192.0.2.1" || len(r.Specs) != 2 {
		t.Fatalf("%+v", r)
	}
	c.BGP.PeerAS = c.BGP.LocalAS
	if _, err := c.Resolve(); err == nil {
		t.Error("iBGP must be rejected")
	}
	c = DefaultTest()
	c.PortB.Gateway6 = ""
	if _, err := c.Resolve(); err == nil || !strings.Contains(err.Error(), "IPv6ゲートウェイ") {
		t.Errorf("err=%v", err)
	}
	c = DefaultTest()
	c.Blocks[0].Communities = "65001:100, 65001:200"
	c.Blocks[0].ASPath = "65001 65010"
	c.Blocks[0].Origin = "incomplete"
	r, err = c.Resolve()
	if err != nil || len(r.Specs[0].Attrs.Communities) != 2 || len(r.Specs[0].Attrs.ASPath) != 2 || r.Specs[0].Attrs.Origin != 2 {
		t.Errorf("attrs %v %+v", err, r.Specs[0].Attrs)
	}
}

func TestParseTestDefaults(t *testing.T) {
	c, err := ParseTest([]byte(`{"bgp":{"local_as":65001,"peer_as":65000},"blocks":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Test.Precheck || !c.Test.Withdraw || c.Probe.DstPort != 7747 || c.Test.TimeoutSec != 300 || c.BGP.HoldTime != 90 {
		t.Fatalf("%+v", c)
	}
	if _, err := ParseTest([]byte(`{"bogus":1}`)); err == nil {
		t.Error("unknown field accepted")
	}
}
