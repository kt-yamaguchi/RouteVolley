// Package config defines the system configuration (YAML file read at start)
// and the test configuration (edited on the Web UI, saved as profiles).
package config

import (
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/routegen"
)

// ---- System configuration --------------------------------------------------

// Port is the system configuration of one tester port.
type Port struct {
	Ifname  string `json:"ifname" yaml:"ifname"`
	Driver  string `json:"driver,omitempty" yaml:"driver"`     // auto (default) / afxdp / afpacket
	XDPMode string `json:"xdp_mode,omitempty" yaml:"xdp_mode"` // auto (default) / zerocopy / copy / generic
	Queues  int    `json:"queues,omitempty" yaml:"queues"`     // 0 = all queues (RX) / one per TX core (TX)
}

// System is the system configuration (/etc/routevolley/config.yaml).
type System struct {
	Web struct {
		Listen string `json:"listen" yaml:"listen"`
		// TLS chooses HTTPS (true) or HTTP (false). Unset: HTTPS, except on a
		// loopback address without tls_cert. HTTP is allowed only on loopback.
		TLS     *bool  `json:"tls,omitempty" yaml:"tls"`
		TLSCert string `json:"tls_cert,omitempty" yaml:"tls_cert"` // PEM; a self-signed certificate is made when empty
		TLSKey  string `json:"tls_key,omitempty" yaml:"tls_key"`
	} `json:"web" yaml:"web"`
	Auth struct {
		SessionIdleMinutes int  `json:"session_idle_minutes" yaml:"session_idle_minutes"`
		AuditRetentionDays int  `json:"audit_retention_days" yaml:"audit_retention_days"`
		Disabled           bool `json:"disabled" yaml:"disabled"` // no login (loopback only)
	} `json:"auth" yaml:"auth"`
	DataDir string `json:"data_dir" yaml:"data_dir"`
	Ports   struct {
		A Port `json:"a" yaml:"a"`
		B Port `json:"b" yaml:"b"`
	} `json:"ports" yaml:"ports"`
	CPU struct {
		TxCores []int `json:"tx_cores" yaml:"tx_cores"`
		RxCores []int `json:"rx_cores" yaml:"rx_cores"`
	} `json:"cpu" yaml:"cpu"`
}

// LoadSystem reads and validates a system configuration file.
func LoadSystem(path string) (*System, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, i18n.New("err.config.read_system", "path", path, "err", err)
	}
	var s System
	if err := UnmarshalYAML(b, &s); err != nil {
		return nil, i18n.New("err.with_path", "path", path, "err", err)
	}
	s.Defaults()
	return &s, s.Validate()
}

// Defaults fills unset values.
func (s *System) Defaults() {
	if s.Web.Listen == "" {
		s.Web.Listen = "0.0.0.0:8080"
	}
	if s.Auth.SessionIdleMinutes == 0 {
		s.Auth.SessionIdleMinutes = 480
	}
	if s.Auth.AuditRetentionDays == 0 {
		s.Auth.AuditRetentionDays = 90
	}
	if s.DataDir == "" {
		s.DataDir = "/var/lib/routevolley"
	}
	for _, p := range []*Port{&s.Ports.A, &s.Ports.B} {
		if p.Driver == "" {
			p.Driver = "auto"
		}
		if p.XDPMode == "" {
			p.XDPMode = "auto"
		}
	}
}

// Validate checks the system configuration.
func (s *System) Validate() error {
	if s.Ports.A.Ifname == "" || s.Ports.B.Ifname == "" {
		return i18n.New("err.config.ports_required")
	}
	for _, p := range []Port{s.Ports.A, s.Ports.B} {
		switch p.Driver {
		case "auto", "afxdp", "afpacket":
		default:
			return i18n.New("err.config.driver", "value", p.Driver)
		}
		switch p.XDPMode {
		case "auto", "zerocopy", "copy", "generic":
		default:
			return i18n.New("err.config.xdp_mode", "value", p.XDPMode)
		}
	}
	return s.validateWeb()
}

// validateWeb checks the Web UI settings: plain HTTP and running without
// login are allowed only on a loopback address.
func (s *System) validateWeb() error {
	if _, _, err := net.SplitHostPort(s.Web.Listen); err != nil {
		return i18n.New("err.config.listen", "value", s.Web.Listen)
	}
	if (s.Web.TLSCert == "") != (s.Web.TLSKey == "") {
		return i18n.New("err.config.tls_pair")
	}
	if s.Web.TLSCert != "" && s.Web.TLS != nil && !*s.Web.TLS {
		return i18n.New("err.config.tls_conflict")
	}
	if !s.UseTLS() && !s.LoopbackListen() {
		return i18n.New("err.config.http_loopback", "listen", s.Web.Listen)
	}
	if s.Auth.Disabled && !s.LoopbackListen() {
		return i18n.New("err.config.auth_disabled_loopback", "listen", s.Web.Listen)
	}
	if s.Auth.SessionIdleMinutes < 0 || s.Auth.AuditRetentionDays < 0 {
		return i18n.New("err.config.auth_positive")
	}
	return nil
}

// LoopbackListen reports whether the Web UI listens on a loopback address
// only (127.0.0.0/8, ::1 or localhost).
func (s *System) LoopbackListen() bool {
	host, _, err := net.SplitHostPort(s.Web.Listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// UseTLS reports whether the Web UI is served over HTTPS.
func (s *System) UseTLS() bool {
	if s.Web.TLSCert != "" {
		return true
	}
	if s.Web.TLS != nil {
		return *s.Web.TLS
	}
	return !s.LoopbackListen()
}

// TxWorkers returns the number of probe transmit workers (queues).
func (s *System) TxWorkers() int {
	if s.Ports.B.Queues > 0 {
		return s.Ports.B.Queues
	}
	if len(s.CPU.TxCores) > 0 {
		return len(s.CPU.TxCores)
	}
	return 1
}

// ---- Test configuration ----------------------------------------------------

// TestConfig is one test's settings (a "profile" when saved with a name).
type TestConfig struct {
	// PortA holds port addresses of older versions (see LegacyAddrs).
	PortA LegacyAddrs `json:"port_a,omitzero"`
	PortB struct {
		LegacyIPv4 string `json:"ipv4,omitempty"` // older versions, see LegacyAddrs
		LegacyIPv6 string `json:"ipv6,omitempty"`
		Gateway4   string `json:"gateway4"` // DUT address on port B side
		Gateway6   string `json:"gateway6"`
	} `json:"port_b"`
	BGP    BGP     `json:"bgp"`
	Blocks []Block `json:"blocks"`
	Probe  struct {
		PeriodMs int    `json:"period_ms"`
		DstPort  uint16 `json:"dst_port"`
		SrcPort  uint16 `json:"src_port"`
	} `json:"probe"`
	Test struct {
		TimeoutSec  int  `json:"timeout_sec"`
		Precheck    bool `json:"precheck"`
		Withdraw    bool `json:"withdraw"`
		CooldownSec int  `json:"cooldown_sec"`
	} `json:"test"`
	Note string `json:"note,omitempty"`
}

// LegacyAddrs are the port addresses that older versions kept in the test
// and route injection settings. Since F-20 the addresses come from the port
// settings (internal/netcfg): these keys are accepted and dropped when
// settings are read (ParseTest, ParseInject), and only stay in the meta.json
// of older results, where the Web UI still shows them.
type LegacyAddrs struct {
	IPv4 string `json:"ipv4,omitempty"`
	IPv6 string `json:"ipv6,omitempty"`
}

// DropLegacy removes the port addresses of older versions.
func (c *TestConfig) DropLegacy() {
	c.PortA = LegacyAddrs{}
	c.PortB.LegacyIPv4, c.PortB.LegacyIPv6 = "", ""
}

// PortAddrs are the addresses of ports A and B (from the port settings).
// A zero prefix means the family is not used on the port.
type PortAddrs struct {
	A4, A6, B4, B6 netip.Prefix
}

// BGP is the BGP part of the test and route injection configurations.
type BGP struct {
	LocalAS         uint32 `json:"local_as"`
	PeerAS          uint32 `json:"peer_as"`
	Peer4           string `json:"peer4"` // DUT address on port A side
	Peer6           string `json:"peer6"`
	RouterID        string `json:"router_id"`
	Mode            string `json:"mode"` // active / passive
	HoldTime        int    `json:"hold_time"`
	Keepalive       int    `json:"keepalive"`
	ExtendedMessage string `json:"extended_message"` // auto / on / off
	Combined        bool   `json:"combined"`         // carry IPv4 and IPv6 in one session
}

// defaults fills unset BGP values with the design defaults.
func (b *BGP) defaults() {
	if b.Mode == "" {
		b.Mode = "active"
	}
	if b.HoldTime == 0 {
		b.HoldTime = 90
	}
	if b.Keepalive == 0 {
		b.Keepalive = 30
	}
	if b.ExtendedMessage == "" {
		b.ExtendedMessage = "auto"
	}
}

// check validates the BGP values common to both configurations.
func (b *BGP) check() error {
	if b.LocalAS == 0 || b.PeerAS == 0 {
		return i18n.New("err.config.as_required")
	}
	if b.LocalAS == b.PeerAS {
		return i18n.New("err.config.ebgp_only")
	}
	switch b.Mode {
	case "active", "passive":
	default:
		return i18n.New("err.config.mode")
	}
	switch b.ExtendedMessage {
	case "auto", "on", "off":
	default:
		return i18n.New("err.config.extended_message")
	}
	if b.HoldTime != 0 && b.HoldTime < 3 {
		return i18n.New("err.config.hold_time")
	}
	return nil
}

// Block is one route block of the test configuration.
type Block struct {
	Start       string  `json:"start"` // first prefix
	Step        string  `json:"step"`  // increment
	Count       int     `json:"count"`
	ASPath      string  `json:"as_path,omitempty"`     // space separated, empty = local AS
	Origin      string  `json:"origin,omitempty"`      // igp / egp / incomplete
	MED         *uint32 `json:"med,omitempty"`         // nil = not sent
	Communities string  `json:"communities,omitempty"` // "65001:100 65001:200"
	NextHop     string  `json:"next_hop,omitempty"`    // empty = port A address
}

// DefaultTest returns a test configuration with the design's default values
// and the DUT addresses of the address plan example of design ch.3 (the
// port addresses are in the port settings).
func DefaultTest() TestConfig {
	var c TestConfig
	c.PortB.Gateway4 = "198.51.100.2"
	c.PortB.Gateway6 = "2001:db8:b::2"
	c.BGP.LocalAS = 65001
	c.BGP.PeerAS = 65000
	c.BGP.Peer4 = "192.0.2.2"
	c.BGP.Peer6 = "2001:db8:a::2"
	c.BGP.RouterID = "192.0.2.1"
	c.Blocks = []Block{
		{Start: "10.100.0.0/24", Step: "0.0.1.0", Count: 100000},
		{Start: "2001:db8:100::/48", Step: "0:0:1::", Count: 100000},
	}
	c.Defaults()
	return c
}

// Defaults fills unset values with the design defaults (ch.13).
func (c *TestConfig) Defaults() {
	if c.Blocks == nil {
		c.Blocks = []Block{}
	}
	c.BGP.defaults()
	if c.Probe.PeriodMs == 0 {
		c.Probe.PeriodMs = 1000
	}
	if c.Probe.DstPort == 0 {
		c.Probe.DstPort = 7747
	}
	if c.Probe.SrcPort == 0 {
		c.Probe.SrcPort = 7747
	}
	if c.Test.TimeoutSec == 0 {
		c.Test.TimeoutSec = 300
	}
	if c.Test.CooldownSec == 0 {
		c.Test.CooldownSec = 30
	}
}

// ParseTest decodes a JSON test configuration, applying defaults.
func ParseTest(b []byte) (*TestConfig, error) {
	c := TestConfig{}
	c.Test.Precheck, c.Test.Withdraw = true, true
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, i18n.New("err.config.test_json", "err", err)
	}
	c.DropLegacy()
	c.Defaults()
	return &c, nil
}

// Resolved holds parsed, validated values of a test configuration.
type Resolved struct {
	A4, A6       netip.Prefix // port A addresses (port settings)
	B4, B6       netip.Prefix // port B addresses (port settings)
	GW4, GW6     netip.Addr
	Peer4, Peer6 netip.Addr
	RouterID     netip.Addr
	Specs        []routegen.BlockSpec
	HasV4, HasV6 bool
	// Warnings are problems that do not prevent the test, such as a BGP
	// peer outside the subnet of port A.
	Warnings []i18n.Message
}

func optPrefix(s, what string) (netip.Prefix, error) {
	if strings.TrimSpace(s) == "" {
		return netip.Prefix{}, nil
	}
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil {
		return p, i18n.New("err.config.prefix_format", "what", i18n.M(what), "value", s)
	}
	return p, nil
}

func optAddr(s, what string) (netip.Addr, error) {
	if strings.TrimSpace(s) == "" {
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return a, i18n.New("err.config.addr_invalid", "what", i18n.M(what), "value", s)
	}
	return a, nil
}

// Resolve validates the configuration with the addresses of the port
// settings and returns parsed values.
func (c *TestConfig) Resolve(ports PortAddrs) (*Resolved, error) {
	r := &Resolved{A4: ports.A4, A6: ports.A6, B4: ports.B4, B6: ports.B6}
	var err error
	if r.GW4, err = optAddr(c.PortB.Gateway4, "field.port_b_gateway4"); err != nil {
		return nil, err
	}
	if r.GW6, err = optAddr(c.PortB.Gateway6, "field.port_b_gateway6"); err != nil {
		return nil, err
	}
	if r.Peer4, err = optAddr(c.BGP.Peer4, "field.peer4"); err != nil {
		return nil, err
	}
	if r.Peer6, err = optAddr(c.BGP.Peer6, "field.peer6"); err != nil {
		return nil, err
	}
	if r.RouterID, err = optAddr(c.BGP.RouterID, "field.router_id"); err != nil {
		return nil, err
	}
	if !r.RouterID.IsValid() && r.A4.IsValid() {
		r.RouterID = r.A4.Addr()
	}
	if !r.RouterID.Is4() {
		return nil, i18n.New("err.config.router_id_ipv4")
	}
	if err := c.BGP.check(); err != nil {
		return nil, err
	}
	if c.Probe.PeriodMs != 1000 {
		return nil, i18n.New("err.config.period")
	}
	if c.Test.TimeoutSec < 1 {
		return nil, i18n.New("err.config.timeout")
	}
	if len(c.Blocks) == 0 {
		return nil, i18n.New("err.config.blocks_required")
	}
	if r.Specs, err = c.Specs(); err != nil {
		return nil, err
	}
	for _, s := range r.Specs {
		if s.Start.Addr().Is6() {
			r.HasV6 = true
		} else {
			r.HasV4 = true
		}
	}
	if r.HasV4 {
		if err := needPort(r.A4, false, "A"); err != nil {
			return nil, err
		}
		if err := needPort(r.B4, false, "B"); err != nil {
			return nil, err
		}
	}
	if r.HasV6 {
		if err := needPort(r.A6, true, "A"); err != nil {
			return nil, err
		}
		if err := needPort(r.B6, true, "B"); err != nil {
			return nil, err
		}
	}
	type need struct {
		ok     bool
		family string
		what   string // field.* message ID
	}
	checks := []need{}
	if r.HasV4 {
		checks = append(checks, need{r.GW4.Is4(), "IPv4", "field.port_b_gateway4_dut"})
		if !c.BGP.Combined || !r.Peer6.IsValid() {
			checks = append(checks, need{r.Peer4.Is4(), "IPv4", "field.peer4"})
		}
	}
	if r.HasV6 {
		checks = append(checks, need{r.GW6.Is6(), "IPv6", "field.port_b_gateway6_dut"})
		if !c.BGP.Combined || !r.Peer4.IsValid() {
			checks = append(checks, need{r.Peer6.Is6(), "IPv6", "field.peer6"})
		}
	}
	for _, n := range checks {
		if !n.ok {
			return nil, i18n.New("err.config.need", "family", n.family, "what", i18n.M(n.what))
		}
	}
	// the gateway must be on port B's subnet; a BGP peer outside port A's
	// subnet may be reachable some other way (multihop), so only warn
	if r.HasV4 && !r.B4.Contains(r.GW4) {
		return nil, i18n.New("err.config.gw_subnet", "gw", r.GW4.String(), "prefix", r.B4.Masked().String())
	}
	if r.HasV6 && !r.B6.Contains(r.GW6) {
		return nil, i18n.New("err.config.gw_subnet", "gw", r.GW6.String(), "prefix", r.B6.Masked().String())
	}
	r.Warnings = peerWarnings(r.Peer4, r.Peer6, r.A4, r.A6)
	return r, nil
}

// needPort returns an error when the port settings have no address of the
// family used by the configuration.
func needPort(p netip.Prefix, v6 bool, port string) error {
	if p.IsValid() && p.Addr().Is6() == v6 {
		return nil
	}
	fam := "IPv4"
	if v6 {
		fam = "IPv6"
	}
	return i18n.New("err.config.need_port", "port", port, "family", fam)
}

// peerWarnings warns about BGP peers outside the subnet of port A.
func peerWarnings(peer4, peer6 netip.Addr, a4, a6 netip.Prefix) []i18n.Message {
	var w []i18n.Message
	for _, x := range []struct {
		peer netip.Addr
		p    netip.Prefix
	}{{peer4, a4}, {peer6, a6}} {
		if x.peer.IsValid() && x.p.IsValid() && x.peer.Is6() == x.p.Addr().Is6() && !x.p.Contains(x.peer) {
			w = append(w, i18n.M("warn.config.peer_subnet", "peer", x.peer.String(), "prefix", x.p.Masked().String()))
		}
	}
	return w
}

// Specs parses the route blocks (also of a saved result, whose port
// addresses are not needed to rebuild its route table).
func (c *TestConfig) Specs() ([]routegen.BlockSpec, error) {
	var out []routegen.BlockSpec
	for i, b := range c.Blocks {
		s, err := b.spec()
		if err != nil {
			return nil, i18n.New("err.config.block", "n", i+1, "err", err)
		}
		out = append(out, s)
	}
	return out, nil
}

func (b Block) spec() (routegen.BlockSpec, error) {
	var s routegen.BlockSpec
	p, err := netip.ParsePrefix(strings.TrimSpace(b.Start))
	if err != nil {
		return s, i18n.New("err.config.start_prefix", "value", b.Start)
	}
	st, err := netip.ParseAddr(strings.TrimSpace(b.Step))
	if err != nil {
		return s, i18n.New("err.config.step", "value", b.Step)
	}
	s.Start, s.Step, s.Count = p, st, b.Count
	for _, f := range strings.Fields(b.ASPath) {
		as, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return s, i18n.New("err.config.as_path", "value", b.ASPath)
		}
		s.Attrs.ASPath = append(s.Attrs.ASPath, uint32(as))
	}
	switch strings.ToLower(b.Origin) {
	case "", "igp":
		s.Attrs.Origin = routegen.OriginIGP
	case "egp":
		s.Attrs.Origin = routegen.OriginEGP
	case "incomplete":
		s.Attrs.Origin = routegen.OriginIncomplete
	default:
		return s, i18n.New("err.config.origin", "value", b.Origin)
	}
	s.Attrs.MED = b.MED
	for _, f := range strings.FieldsFunc(b.Communities, func(r rune) bool { return r == ' ' || r == ',' }) {
		c, err := routegen.ParseCommunity(f)
		if err != nil {
			return s, err
		}
		s.Attrs.Communities = append(s.Attrs.Communities, c)
	}
	if b.NextHop != "" {
		nh, err := netip.ParseAddr(strings.TrimSpace(b.NextHop))
		if err != nil {
			return s, i18n.New("err.config.next_hop", "value", b.NextHop)
		}
		s.Attrs.NextHop = nh
	}
	return s, nil
}
