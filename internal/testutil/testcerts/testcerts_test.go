package testcerts

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteChainsToCA(t *testing.T) {
	p := WriteT(t)
	if _, err := tls.LoadX509KeyPair(p.ServerCert, p.ServerKey); err != nil {
		t.Fatalf("server pair: %v", err)
	}
	if _, err := tls.LoadX509KeyPair(p.ClientCert, p.ClientKey); err != nil {
		t.Fatalf("client pair: %v", err)
	}
	pemBytes, err := os.ReadFile(p.CACert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		t.Fatal("CA not parsed")
	}
	pair, _ := tls.LoadX509KeyPair(p.ServerCert, p.ServerKey)
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "quic-server"}); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

// TestWriteKeysAreOwnerOnly verifies no other local user can read a generated
// private key, the CA key among them.
func TestWriteKeysAreOwnerOnly(t *testing.T) {
	p := WriteT(t)
	for _, key := range []string{p.CAKey, p.ServerKey, p.ClientKey} {
		info, err := os.Stat(key)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("%s mode = %#o, want 0600", filepath.Base(key), mode)
		}
	}
}

// TestWriteReplacesReadableKeys verifies that keys left by an earlier run with a
// wider mode are replaced, content and mode, and that no other file stays behind.
func TestWriteReplacesReadableKeys(t *testing.T) {
	dir := t.TempDir()
	old := []byte("old key")
	keys := []string{"server.key", "ca.key"}
	for _, name := range keys {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, old, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Write(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range keys {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Errorf("%s mode = %#o, want 0600", name, mode)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(got, old) {
			t.Errorf("%s still has the old content", name)
		}
	}
	if _, err := tls.LoadX509KeyPair(p.ServerCert, p.ServerKey); err != nil {
		t.Errorf("server pair: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 6 {
		t.Errorf("directory has %d files, want the 6 of Paths", len(entries))
	}
}
