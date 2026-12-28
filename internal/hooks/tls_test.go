package hooks

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"

	"github.com/SelfScriptKiddies/tweaker/internal/testutil"
)

func TestCertReloader(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := testutil.WriteSelfSignedCert(t, dir, "*.hooks.example.com")
	r, err := NewCertReloader(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := r.GetCertificate(nil)
	if err != nil || cert == nil || cert.Leaf.DNSNames[0] != "*.hooks.example.com" {
		t.Fatalf("GetCertificate = %v, %v", cert, err)
	}
	if r.TLSConfig().MinVersion != tls.VersionTLS12 {
		t.Fatal("MinVersion is not TLS 1.2")
	}

	testutil.WriteSelfSignedCert(t, dir, "other.example.com")
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if cert, _ = r.GetCertificate(nil); cert.Leaf.DNSNames[0] != "other.example.com" {
		t.Fatalf("certificate was not reloaded: %v", cert.Leaf.DNSNames)
	}

	os.Remove(keyPath)
	if err := r.Reload(); err == nil {
		t.Fatal("Reload succeeded without a key")
	}
	if cert, _ = r.GetCertificate(nil); cert.Leaf.DNSNames[0] != "other.example.com" {
		t.Fatal("a failed reload changed the served certificate")
	}
}

func TestNewCertReloaderRejectsMissingFiles(t *testing.T) {
	if _, err := NewCertReloader(filepath.Join(t.TempDir(), "nope.crt"), "nope.key"); err == nil {
		t.Fatal("missing files accepted")
	}
}
