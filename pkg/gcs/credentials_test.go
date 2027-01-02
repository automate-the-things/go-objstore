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

//go:build gcpstorage

package gcs

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// A credential never travels in the settings map.
func TestConfigureRejectsCredentialInSettings(t *testing.T) {
	for _, k := range []string{"accessKey", "secretKey", "accountKey", "sasToken", "secret_access_key"} {
		settings := map[string]string{"bucket": "b", "project": "p", "skip_client": "true", k: "v"}
		if err := New().Configure(settings, noCreds); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("Configure with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
		if _, err := NewManager(settings, noCreds); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("NewManager with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
	}
}

func credHandle(t *testing.T, material []byte) enclave.ByteAccess {
	t.Helper()
	h, err := enclave.NewMemory(material)
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	t.Cleanup(func() { _ = h.Destroy() })
	return h
}

// clientCalls records which SDK constructor was called.
type clientCalls struct {
	chain int
	keys  []string
}

func stubClients(t *testing.T, err error) *clientCalls {
	t.Helper()
	calls := &clientCalls{}
	oldChain, oldKey := gcsNewClient, gcsNewClientWithKey
	gcsNewClient = func(context.Context) (*storage.Client, error) {
		calls.chain++
		return &storage.Client{}, err
	}
	gcsNewClientWithKey = func(_ context.Context, key []byte) (*storage.Client, error) {
		calls.keys = append(calls.keys, string(key))
		return &storage.Client{}, err
	}
	t.Cleanup(func() { gcsNewClient, gcsNewClientWithKey = oldChain, oldKey })
	return calls
}

// configurations are the two ways to build a backend.
var configurations = map[string]func(common.Credentials) (*GCS, error){
	"Configure": func(creds common.Credentials) (*GCS, error) {
		g := &GCS{}
		return g, g.Configure(map[string]string{"bucket": "b"}, creds)
	},
	"NewManager": func(creds common.Credentials) (*GCS, error) {
		return NewManager(map[string]string{"project": "p"}, creds)
	},
}

func TestCredentialPaths(t *testing.T) {
	for name, configure := range configurations {
		t.Run(name, func(t *testing.T) {
			calls := stubClients(t, nil)
			if g, err := configure(common.Credentials{Secret: credHandle(t, []byte("the key"))}); err != nil || g.client == nil {
				t.Fatalf("with a key: %v", err)
			}
			if calls.chain != 0 || len(calls.keys) != 1 || calls.keys[0] != "the key" {
				t.Errorf("with a key: calls = %+v", calls)
			}
			if g, err := configure(noCreds); err != nil || g.client == nil {
				t.Fatalf("without a key: %v", err)
			}
			if calls.chain != 1 || len(calls.keys) != 1 {
				t.Errorf("without a key: calls = %+v", calls)
			}
		})
	}
}

func TestCredentialFailuresDoNotFallBack(t *testing.T) {
	destroyed := credHandle(t, []byte("the key"))
	if err := destroyed.Destroy(); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	for name, configure := range configurations {
		t.Run(name, func(t *testing.T) {
			calls := stubClients(t, errBoom)
			for field, creds := range map[string]common.Credentials{"secret": {Secret: destroyed}, "key": {Key: destroyed}} {
				_, err := configure(creds)
				var unavailable *common.CredentialUnavailableError
				if !errors.As(err, &unavailable) || !errors.Is(err, enclave.ErrEnclaveDestroyed) {
					t.Errorf("destroyed %s: err = %v", field, err)
				}
			}
			if _, err := configure(common.Credentials{Secret: credHandle(t, []byte("the key"))}); !errors.Is(err, errBoom) {
				t.Errorf("refused key: err = %v, want boom", err)
			}
			if calls.chain != 0 {
				t.Errorf("the default credentials were used %d times", calls.chain)
			}
		})
	}
}

// The SDK constructor reads the key without a network call.
func TestOnlyServiceAccountKeyIsAccepted(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{
		"type":           "service_account",
		"project_id":     "p",
		"private_key_id": "id",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "test@p.iam.gserviceaccount.com",
		"client_id":      "1",
		"token_uri":      "https://oauth2.googleapis.com/token",
		"client_secret":  "s",
		"refresh_token":  "r",
	}
	configure := func() error {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return New().Configure(map[string]string{"bucket": "b"}, common.Credentials{Secret: credHandle(t, raw)})
	}
	if err := configure(); err != nil {
		t.Errorf("service account key: %v", err)
	}
	for _, kind := range []string{"authorized_user", "external_account", "impersonated_service_account", ""} {
		fields["type"] = kind
		if err := configure(); !errors.Is(err, errNotServiceAccount) {
			t.Errorf("credential of type %q: err = %v, want errNotServiceAccount", kind, err)
		}
	}
	if err := New().Configure(map[string]string{"bucket": "b"}, common.Credentials{Secret: credHandle(t, []byte("not JSON"))}); !errors.Is(err, errNotServiceAccount) {
		t.Errorf("not JSON: err = %v, want errNotServiceAccount", err)
	}
}
