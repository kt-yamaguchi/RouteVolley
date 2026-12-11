package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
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

// The shipped example files must load as they are.
func TestShippedSystemConfigs(t *testing.T) {
	for _, p := range []string{"../../deploy/config.example.yaml", "../../testenv/fakedut/config.yaml"} {
		s, err := LoadSystem(p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if s.Ports.A.Ifname == "" || s.Ports.B.Ifname == "" || s.Web.Listen == "" {
			t.Errorf("%s: %+v", p, s)
		}
	}
}

func TestYAMLErrors(t *testing.T) {
	for _, tc := range []struct{ src, want, id string }{
		{"webb:\n  listen: x\n", "webb", "err.config.yaml"},                      // unknown key
		{"ports:\n  a: { ifname: x, queuez: 1 }\n", "queuez", "err.config.yaml"}, // unknown key in a flow mapping
		{"web:\n  listen: a\nweb:\n  listen: b\n", "already", "err.config.yaml"}, // duplicate key
		{"cpu:\n  tx_cores: [1, 2\n", "line", "err.config.yaml"},                 // unterminated flow sequence
		{"cpu:\n  tx_cores: [a]\n", "line 2", "err.config.yaml"},                 // wrong type, with line number
		{"web:\n\tlisten: x\n", "line 2", "err.config.yaml_tab"},                 // tab indentation
	} {
		var s System
		err := UnmarshalYAML([]byte(tc.src), &s)
		if err == nil || i18n.ID(err) != tc.id || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err=%v (%s), want %s mentioning %q", tc.src, err, i18n.ID(err), tc.id, tc.want)
		}
	}
	var s System
	if err := UnmarshalYAML(nil, &s); err != nil {
		t.Errorf("empty file: %v", err)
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
	if _, err := c.Resolve(); i18n.ID(err) != "err.config.ebgp_only" {
		t.Errorf("iBGP must be rejected: %v", err)
	}
	c = DefaultTest()
	c.PortB.Gateway6 = ""
	_, err = c.Resolve()
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.ID != "err.config.need" || e.Msg.Args["what"].(i18n.Message).ID != "field.port_b_gateway6_dut" {
		t.Errorf("err=%v", err)
	}
	c = DefaultTest()
	c.Blocks[1].ASPath = "65001 x"
	_, err = c.Resolve()
	if !errors.As(err, &e) || e.Msg.ID != "err.config.block" || e.Msg.Args["n"] != 2 || i18n.ID(errors.Unwrap(err)) != "err.config.as_path" {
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
	if _, err := ParseTest([]byte(`{"bogus":1}`)); i18n.ID(err) != "err.config.test_json" {
		t.Errorf("unknown field accepted: %v", err)
	}
}
