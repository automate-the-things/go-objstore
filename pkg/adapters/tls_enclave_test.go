// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package adapters

import (
	"bytes"
	"crypto/tls"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-enclave"
)

func newKeyEnclave(t *testing.T, keyPEM []byte) enclave.ByteAccess {
	t.Helper()
	e, err := enclave.NewMemory(keyPEM)
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	return e
}

func TestTLSConfig_WithServerKeyEnclave(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}
	keyCopy := append([]byte(nil), keyPEM...)

	config := NewTLSConfig().WithServerKeyEnclave(certPEM, newKeyEnclave(t, keyPEM))
	defer config.Destroy()

	if config.Mode != TLSModeServer {
		t.Errorf("Mode = %v, want TLSModeServer", config.Mode)
	}
	if !bytes.Equal(config.ServerCertPEM, certPEM) {
		t.Error("ServerCertPEM not set")
	}
	if eq, err := config.ServerKeyEnclave().EqualTo(keyCopy); err != nil || !eq {
		t.Error("enclave does not hold the key")
	}
	// NewMemory takes ownership, so the caller's slice is wiped.
	if !bytes.Equal(keyPEM, make([]byte, len(keyPEM))) {
		t.Error("caller's key slice was not wiped")
	}
}

func TestTLSConfig_BuildFromEnclave(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	config := NewTLSConfig().WithServerKeyEnclave(certPEM, newKeyEnclave(t, keyPEM))
	defer config.Destroy()

	tlsConfig, err := config.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(tlsConfig.Certificates) != 1 {
		t.Fatalf("Certificates = %d, want 1", len(tlsConfig.Certificates))
	}
	if tlsConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %d, want %d", tlsConfig.MinVersion, tls.VersionTLS12)
	}
}

func TestTLSConfig_BuildFromEnclave_InvalidKey(t *testing.T) {
	certPEM, _, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	config := NewTLSConfig().WithServerKeyEnclave(certPEM, newKeyEnclave(t, []byte("not a key")))
	defer config.Destroy()

	if _, err := config.Build(); !errors.Is(err, ErrInvalidCertificate) {
		t.Errorf("Build err = %v, want ErrInvalidCertificate", err)
	}
}

func TestTLSConfig_WithServerKeyEnclave_ReplacesPrevious(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	first := newKeyEnclave(t, []byte("first-key"))
	config := NewTLSConfig().WithServerKeyEnclave(certPEM, first)
	config.WithServerKeyEnclave(certPEM, newKeyEnclave(t, keyPEM))
	defer config.Destroy()

	if first.IsAlive() {
		t.Error("the replaced enclave was not destroyed")
	}
	if _, err := config.Build(); err != nil {
		t.Fatalf("Build with the replacement key: %v", err)
	}

	// Re-setting the same enclave must not destroy it.
	current := config.ServerKeyEnclave()
	config.WithServerKeyEnclave(certPEM, current)
	if !current.IsAlive() {
		t.Error("re-setting the same enclave destroyed it")
	}
}

func TestTLSConfig_Destroy(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	keyEnclave := newKeyEnclave(t, keyPEM)
	config := NewTLSConfig().WithServerKeyEnclave(certPEM, keyEnclave)

	config.Destroy()
	config.Destroy() // idempotent

	if keyEnclave.IsAlive() {
		t.Error("enclave still alive after Destroy")
	}
	if config.ServerKeyEnclave() != nil {
		t.Error("ServerKeyEnclave not cleared after Destroy")
	}
	if !bytes.Equal(config.ServerCertPEM, certPEM) {
		t.Error("Destroy must not touch the public certificate")
	}
	if _, err := config.Build(); !errors.Is(err, ErrInvalidCertificate) {
		t.Errorf("Build after Destroy err = %v, want ErrInvalidCertificate", err)
	}
}

// TestTLSConfig_DestroyWithoutEnclave covers the nil ByteAccess paths: a
// config that never held an enclave destroys cleanly, and reading a key pair
// from a nil enclave fails closed instead of panicking.
func TestTLSConfig_DestroyWithoutEnclave(t *testing.T) {
	config := NewTLSConfig()
	if err := config.Destroy(); err != nil {
		t.Errorf("Destroy without enclave err = %v, want nil", err)
	}

	if _, err := keyPairFromEnclave(nil, nil); !errors.Is(err, enclave.ErrEnclaveDestroyed) {
		t.Errorf("keyPairFromEnclave(nil) err = %v, want ErrEnclaveDestroyed", err)
	}
}

func TestTLSConfig_BuildFromFiles_UsesProtectedLoader(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	config := NewTLSConfig().WithServerCertFiles(certFile, keyFile)
	tlsConfig, err := config.Build()
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(tlsConfig.Certificates) != 1 {
		t.Fatalf("Certificates = %d, want 1", len(tlsConfig.Certificates))
	}
}

func TestLoadKeyPairProtected_Errors(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	emptyKey := filepath.Join(dir, "empty.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.WriteFile(emptyKey, nil, 0o600); err != nil {
		t.Fatalf("write empty key: %v", err)
	}

	tests := []struct {
		name     string
		certFile string
		keyFile  string
		wantErr  error
	}{
		{"missing cert", filepath.Join(dir, "absent.crt"), keyFile, os.ErrNotExist},
		{"missing key", certFile, filepath.Join(dir, "absent.key"), os.ErrNotExist},
		{"empty key", certFile, emptyKey, enclave.ErrEmptyEnclave},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := loadKeyPairProtected(tt.certFile, tt.keyFile); !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}

			config := NewTLSConfig().WithServerCertFiles(tt.certFile, tt.keyFile)
			if _, err := config.Build(); !errors.Is(err, ErrInvalidCertificate) {
				t.Errorf("Build err = %v, want ErrInvalidCertificate", err)
			}
		})
	}
}

// TestTLSConfig_BuildDestroyedEnclaveDoesNotFallBack proves Build fails CLOSED
// on the key. The files here hold a VALID key pair for the same certificate, so
// a fallback would produce a working *tls.Config and the caller would never
// learn that the enclave it configured was gone.
func TestTLSConfig_BuildDestroyedEnclaveDoesNotFallBack(t *testing.T) {
	certPEM, keyPEM, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert: %v", err)
	}
	keyCopy := append([]byte(nil), keyPEM...)

	dir := t.TempDir()
	certFile := filepath.Join(dir, "server.crt")
	keyFile := filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, keyCopy, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	config := NewTLSConfig().WithServerKeyEnclave(certPEM, newKeyEnclave(t, keyPEM))
	config.ServerCertFile = certFile
	config.ServerKeyFile = keyFile

	// Sanity: with the enclave alive the pair builds, so a later failure is
	// the destroyed enclave and not a bad fixture.
	if _, err := config.Build(); err != nil {
		t.Fatalf("Build with a live enclave: %v", err)
	}

	config.ServerKeyEnclave().Destroy()

	tlsConfig, err := config.Build()
	if !errors.Is(err, enclave.ErrEnclaveDestroyed) {
		t.Fatalf("Build err = %v, want ErrEnclaveDestroyed", err)
	}
	if tlsConfig != nil {
		t.Error("Build returned a usable config from the certificate files")
	}
}

// TestTLSConfig_SourceTransitions covers reconfiguring a TLSConfig that already
// holds an enclave. Build ranks the enclave first, so a setter that leaves the
// old one attached serves the superseded key — a certificate rotation that
// looks like it happened and did not. Each case asserts on the certificate
// Build actually produces, so "the field was cleared" cannot pass for "the new
// credentials are in use".
func TestTLSConfig_SourceTransitions(t *testing.T) {
	// Two independent certificates, so the wrong one is detectable.
	certA, keyA, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert A: %v", err)
	}
	certB, keyB, _, err := generateTestCert(false)
	if err != nil {
		t.Fatalf("generateTestCert B: %v", err)
	}
	if bytes.Equal(certA, certB) {
		t.Fatal("fixtures are identical; the assertions below would be vacuous")
	}

	expected, err := tls.X509KeyPair(certB, keyB)
	if err != nil {
		t.Fatalf("X509KeyPair for the replacement: %v", err)
	}

	assertServesB := func(t *testing.T, config *TLSConfig) {
		t.Helper()
		built, err := config.Build()
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if len(built.Certificates) != 1 {
			t.Fatalf("got %d certificates, want 1", len(built.Certificates))
		}
		if !bytes.Equal(built.Certificates[0].Certificate[0], expected.Certificate[0]) {
			t.Error("Build served the superseded certificate, not the replacement")
		}
	}

	t.Run("enclave replaced by enclave", func(t *testing.T) {
		first := newKeyEnclave(t, append([]byte(nil), keyA...))
		config := NewTLSConfig().WithServerKeyEnclave(certA, first)

		config.WithServerKeyEnclave(certB, newKeyEnclave(t, append([]byte(nil), keyB...)))
		defer config.Destroy()

		if first.IsAlive() {
			t.Error("the superseded enclave was dropped without being destroyed")
		}
		assertServesB(t, config)
	})

	t.Run("enclave to files", func(t *testing.T) {
		dir := t.TempDir()
		certFile := filepath.Join(dir, "cert.pem")
		keyFile := filepath.Join(dir, "key.pem")
		if err := os.WriteFile(certFile, certB, 0o600); err != nil {
			t.Fatalf("write cert: %v", err)
		}
		if err := os.WriteFile(keyFile, keyB, 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}

		config := NewTLSConfig().WithServerKeyEnclave(certA, newKeyEnclave(t, append([]byte(nil), keyA...)))
		stale := config.ServerKeyEnclave()

		config.WithServerCertFiles(certFile, keyFile)
		defer config.Destroy()

		if config.ServerKeyEnclave() != nil {
			t.Error("the old enclave is still attached after selecting files")
		}
		if stale.IsAlive() {
			t.Error("the superseded enclave was dropped without being destroyed")
		}
		if config.ServerCertPEM != nil {
			t.Error("the superseded inline certificate is still set")
		}
		assertServesB(t, config)
	})

	t.Run("re-setting the same enclave does not destroy it", func(t *testing.T) {
		e := newKeyEnclave(t, append([]byte(nil), keyB...))
		config := NewTLSConfig().WithServerKeyEnclave(certB, e)
		config.WithServerKeyEnclave(certB, e)
		defer config.Destroy()

		if !e.IsAlive() {
			t.Fatal("re-setting the same enclave destroyed it")
		}
		assertServesB(t, config)
	})
}
