// Package webtls provides the TLS certificate of the Web UI: the one given
// with web.tls_cert / web.tls_key, or a self-signed certificate made once
// and kept in <data_dir>/tls/ so that its fingerprint stays the same.
package webtls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Validity of a self-signed certificate. 825 days is the longest that macOS
// and iOS accept for a certificate a user chooses to trust; it is renewed
// at start when less than renewBefore is left.
const (
	validity    = 825 * 24 * time.Hour
	renewBefore = 30 * 24 * time.Hour
)

// Info describes the certificate in use.
type Info struct {
	CertFile    string
	SelfSigned  bool
	Generated   bool   // made at this start
	Fingerprint string // SHA-256 of the certificate (AA:BB:...)
	NotAfter    time.Time
	Names       []string // DNS names and IP addresses
}

// Load returns the TLS configuration for the Web UI. certFile and keyFile
// are web.tls_cert and web.tls_key; when they are empty a self-signed
// certificate in dataDir/tls is used (made, or remade when it is about to
// expire or does not cover the listen address).
func Load(certFile, keyFile, dataDir, listen string) (*tls.Config, Info, error) {
	info := Info{CertFile: certFile}
	if certFile == "" {
		dir := filepath.Join(dataDir, "tls")
		info.CertFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
		info.SelfSigned = true
		if !usable(info.CertFile, keyFile, listen, time.Now()) {
			if err := generate(info.CertFile, keyFile, listen, time.Now()); err != nil {
				return nil, info, i18n.New("err.tls.generate", "dir", dir, "err", err)
			}
			info.Generated = true
		}
	}
	cert, err := tls.LoadX509KeyPair(info.CertFile, keyFile)
	if err != nil {
		return nil, info, i18n.New("err.tls.load", "cert", info.CertFile, "key", keyFile, "err", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, info, i18n.New("err.tls.load", "cert", info.CertFile, "key", keyFile, "err", err)
	}
	info.Fingerprint = Fingerprint(leaf.Raw)
	info.NotAfter = leaf.NotAfter
	info.Names = slices.Clone(leaf.DNSNames)
	for _, ip := range leaf.IPAddresses {
		info.Names = append(info.Names, ip.String())
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, info, nil
}

// Fingerprint returns the SHA-256 fingerprint of a DER certificate.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// usable reports whether the saved self-signed certificate can be used.
func usable(certFile, keyFile, listen string, now time.Time) bool {
	if _, err := os.Stat(keyFile); err != nil {
		return false
	}
	b, err := os.ReadFile(certFile)
	if err != nil {
		return false
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return false
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil || now.Add(renewBefore).After(c.NotAfter) {
		return false
	}
	if ip := listenIP(listen); ip.IsValid() {
		return slices.ContainsFunc(c.IPAddresses, func(x net.IP) bool { return x.Equal(ip.AsSlice()) })
	}
	return true
}

// listenIP returns the address of listen when it names one specific
// address (not 0.0.0.0, ::, or a host name).
func listenIP(listen string) netip.Addr {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return netip.Addr{}
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.IsUnspecified() {
		return netip.Addr{}
	}
	return a.Unmap()
}

// names returns the DNS names and addresses the certificate covers: the
// host name, localhost, the loopback addresses, and the listen address (or
// every address of the host when listening on all of them).
func names(listen string) ([]string, []net.IP) {
	dns := []string{"localhost"}
	if h, err := os.Hostname(); err == nil && h != "" && h != "localhost" {
		dns = append(dns, h)
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	add := func(a netip.Addr) {
		ip := net.IP(a.AsSlice())
		if !slices.ContainsFunc(ips, func(x net.IP) bool { return x.Equal(ip) }) {
			ips = append(ips, ip)
		}
	}
	if a := listenIP(listen); a.IsValid() {
		add(a)
	} else if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, x := range addrs {
			if p, err := netip.ParsePrefix(x.String()); err == nil && !p.Addr().IsLinkLocalUnicast() {
				add(p.Addr().Unmap())
			}
		}
	}
	return dns, ips
}

func generate(certFile, keyFile, listen string, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(certFile), 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	dns, ips := names(listen)
	host := dns[len(dns)-1]
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host, Organization: []string{"RouteVolley (self-signed)"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	var cb, kpem bytes.Buffer
	pem.Encode(&cb, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	pem.Encode(&kpem, &pem.Block{Type: "PRIVATE KEY", Bytes: kb})
	if err := writeFile(keyFile, kpem.Bytes(), 0o600); err != nil {
		return err
	}
	return writeFile(certFile, cb.Bytes(), 0o644)
}

func writeFile(path string, b []byte, mode fs.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return nil
}
