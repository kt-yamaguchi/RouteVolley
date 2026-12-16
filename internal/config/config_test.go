package config

import (
	"encoding/json"
	"errors"
	"net/netip"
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

// testPorts are the port addresses of the address plan example (design ch.3).
var testPorts = PortAddrs{
	A4: netip.MustParsePrefix("192.0.2.1/30"), A6: netip.MustParsePrefix("2001:db8:a::1/64"),
	B4: netip.MustParsePrefix("198.51.100.1/30"), B6: netip.MustParsePrefix("2001:db8:b::1/64"),
}

func TestResolvePorts(t *testing.T) {
	c := DefaultTest()
	// a family without a port address cannot run
	p := testPorts
	p.B6 = netip.Prefix{}
	_, err := c.Resolve(p)
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.ID != "err.config.need_port" || e.Msg.Args["port"] != "B" || e.Msg.Args["family"] != "IPv6" {
		t.Errorf("no port B IPv6: %v", err)
	}
	// IPv4 only blocks do not need IPv6 addresses
	c.Blocks = c.Blocks[:1]
	if _, err := c.Resolve(PortAddrs{A4: testPorts.A4, B4: testPorts.B4}); err != nil {
		t.Errorf("IPv4 only: %v", err)
	}
	// the gateway must be on port B's subnet
	c = DefaultTest()
	c.PortB.Gateway4 = "198.51.100.9"
	if _, err := c.Resolve(testPorts); i18n.ID(err) != "err.config.gw_subnet" {
		t.Errorf("gateway outside: %v", err)
	}
	// a BGP peer outside port A's subnet is a warning
	c = DefaultTest()
	c.BGP.Peer6 = "2001:db8:ff::2"
	r, err := c.Resolve(testPorts)
	if err != nil || len(r.Warnings) != 1 || r.Warnings[0].ID != "warn.config.peer_subnet" {
		t.Errorf("peer outside: %v %v", err, r)
	}
}

// Port addresses of older versions are accepted and dropped.
func TestParseTestLegacy(t *testing.T) {
	c, err := ParseTest([]byte(`{"port_a":{"ipv4":"192.0.2.1/30","ipv6":""},"port_b":{"ipv4":"198.51.100.1/30","ipv6":"2001:db8:b::1/64","gateway4":"198.51.100.2"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.PortA != (LegacyAddrs{}) || c.PortB.LegacyIPv4 != "" || c.PortB.LegacyIPv6 != "" || c.PortB.Gateway4 != "198.51.100.2" {
		t.Fatalf("%+v", c)
	}
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "port_a") || strings.Contains(string(b), `"ipv4"`) {
		t.Errorf("legacy keys written: %s", b)
	}
	i, err := ParseInject([]byte(`{"port_a":{"ipv4":"192.0.2.1/30","ipv6":"2001:db8:a::1/64"}}`))
	if err != nil || i.PortA != (LegacyAddrs{}) {
		t.Fatalf("%+v %v", i, err)
	}
}

func TestResolveDefault(t *testing.T) {
	c := DefaultTest()
	r, err := c.Resolve(testPorts)
	if err != nil {
		t.Fatal(err)
	}
	if !r.HasV4 || !r.HasV6 || r.RouterID.String() != "192.0.2.1" || len(r.Specs) != 2 {
		t.Fatalf("%+v", r)
	}
	c.BGP.PeerAS = c.BGP.LocalAS
	if _, err := c.Resolve(testPorts); i18n.ID(err) != "err.config.ebgp_only" {
		t.Errorf("iBGP must be rejected: %v", err)
	}
	c = DefaultTest()
	c.PortB.Gateway6 = ""
	_, err = c.Resolve(testPorts)
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.ID != "err.config.need" || e.Msg.Args["what"].(i18n.Message).ID != "field.port_b_gateway6_dut" {
		t.Errorf("err=%v", err)
	}
	c = DefaultTest()
	c.Blocks[1].ASPath = "65001 x"
	_, err = c.Resolve(testPorts)
	if !errors.As(err, &e) || e.Msg.ID != "err.config.block" || e.Msg.Args["n"] != 2 || i18n.ID(errors.Unwrap(err)) != "err.config.as_path" {
		t.Errorf("err=%v", err)
	}
	c = DefaultTest()
	c.Blocks[0].Communities = "65001:100, 65001:200"
	c.Blocks[0].ASPath = "65001 65010"
	c.Blocks[0].Origin = "incomplete"
	r, err = c.Resolve(testPorts)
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

// HTTP and auth.disabled are allowed only on loopback; HTTPS is the default
// elsewhere.
func TestWebSecurity(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		listen   string
		tls      *bool
		cert     string
		disabled bool
		useTLS   bool
		err      string
	}{
		{listen: "0.0.0.0:8080", useTLS: true},
		{listen: "10.1.2.3:443", useTLS: true},
		{listen: ":8080", useTLS: true},
		{listen: "127.0.0.1:8080", useTLS: false},
		{listen: "[::1]:8080", useTLS: false},
		{listen: "localhost:8080", useTLS: false},
		{listen: "127.0.0.1:8080", tls: &yes, useTLS: true},
		{listen: "127.0.0.1:8443", cert: "/c.pem", useTLS: true},
		{listen: "127.0.0.1:8080", disabled: true, useTLS: false},
		{listen: "0.0.0.0:8080", tls: &no, err: "err.config.http_loopback"},
		{listen: "[::]:8080", tls: &no, err: "err.config.http_loopback"},
		{listen: "0.0.0.0:8080", disabled: true, err: "err.config.auth_disabled_loopback"},
		{listen: "127.0.0.1:8080", tls: &no, cert: "/c.pem", err: "err.config.tls_conflict"},
		{listen: "8080", err: "err.config.listen"},
	} {
		s := &System{}
		s.Ports.A.Ifname, s.Ports.B.Ifname = "a", "b"
		s.Web.Listen, s.Web.TLS, s.Web.TLSCert, s.Auth.Disabled = tc.listen, tc.tls, tc.cert, tc.disabled
		if tc.cert != "" {
			s.Web.TLSKey = "/k.pem"
		}
		s.Defaults()
		err := s.Validate()
		if tc.err != "" {
			if i18n.ID(err) != tc.err {
				t.Errorf("%+v: got %v, want %s", tc, err, tc.err)
			}
			continue
		}
		if err != nil || s.UseTLS() != tc.useTLS {
			t.Errorf("%+v: err %v, tls %v", tc, err, s.UseTLS())
		}
	}
	s := &System{}
	s.Ports.A.Ifname, s.Ports.B.Ifname = "a", "b"
	s.Web.TLSCert = "/c.pem"
	s.Defaults()
	if i18n.ID(s.Validate()) != "err.config.tls_pair" {
		t.Error("cert without key accepted")
	}
	if s.Auth.SessionIdleMinutes != 480 || s.Auth.AuditRetentionDays != 90 {
		t.Errorf("defaults %+v", s.Auth)
	}
}
