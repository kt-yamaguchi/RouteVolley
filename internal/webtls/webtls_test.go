package webtls

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSelfSigned(t *testing.T) {
	dir := t.TempDir()
	cfg, info, err := Load("", "", dir, "0.0.0.0:8080")
	if err != nil {
		t.Fatal(err)
	}
	if !info.SelfSigned || !info.Generated || len(info.Fingerprint) != 95 || !slices.Contains(info.Names, "127.0.0.1") || !slices.Contains(info.Names, "localhost") {
		t.Fatalf("info %+v", info)
	}
	leaf, _ := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if d := time.Until(leaf.NotAfter); d < 824*24*time.Hour || d > 826*24*time.Hour {
		t.Fatalf("validity %v", d)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "tls", "key.pem")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	// The next start uses the same certificate.
	_, again, err := Load("", "", dir, "0.0.0.0:8080")
	if err != nil || again.Generated || again.Fingerprint != info.Fingerprint {
		t.Fatalf("reload %+v %v", again, err)
	}
	// A listen address the certificate does not cover makes a new one.
	_, other, err := Load("", "", dir, "192.0.2.77:8443")
	if err != nil || !other.Generated || other.Fingerprint == info.Fingerprint || !slices.Contains(other.Names, "192.0.2.77") {
		t.Fatalf("new address %+v %v", other, err)
	}
	// A configured certificate is used as is.
	_, given, err := Load(filepath.Join(dir, "tls", "cert.pem"), filepath.Join(dir, "tls", "key.pem"), t.TempDir(), "0.0.0.0:1")
	if err != nil || given.SelfSigned || given.Generated || given.Fingerprint != other.Fingerprint {
		t.Fatalf("given %+v %v", given, err)
	}
	if _, _, err := Load("/nonexistent/c.pem", "/nonexistent/k.pem", dir, ":1"); err == nil {
		t.Fatal("missing certificate accepted")
	}
}

func TestRenewSoon(t *testing.T) {
	dir := t.TempDir()
	c, k := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := generate(c, k, "0.0.0.0:1", time.Now().Add(-validity+20*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if usable(c, k, "0.0.0.0:1", time.Now()) {
		t.Fatal("certificate expiring in 20 days not renewed")
	}
	if !usable(c, k, "0.0.0.0:1", time.Now().Add(-30*24*time.Hour)) {
		t.Fatal("valid certificate not usable")
	}
}
