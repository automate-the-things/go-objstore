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

package common_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// plainEncrypter reports the algorithm that it is given and changes nothing.
type plainEncrypter struct{ algorithm, keyID string }

func (plainEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}

func (plainEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}

func (e plainEncrypter) Algorithm() string { return e.algorithm }
func (e plainEncrypter) KeyID() string     { return e.keyID }

func (e plainEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (e plainEncrypter) DefaultKeyID() string                          { return e.keyID }
func (plainEncrypter) Close() error                                    { return nil }

// missingKeys is a factory that knows no key and reports no error for it.
type missingKeys struct{ plainEncrypter }

func (missingKeys) GetEncrypter(string) (common.Encrypter, error) { return nil, nil }

// closeCounter counts the bodies of its store that were opened and not closed.
type closeCounter struct {
	common.Storage
	open int
}

type countedBody struct {
	io.ReadCloser
	store *closeCounter
}

func (b countedBody) Close() error {
	b.store.open--
	return b.ReadCloser.Close()
}

func (c *closeCounter) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	body, err := c.Storage.GetWithContext(ctx, key)
	if err != nil {
		return nil, err
	}
	c.open++
	return countedBody{body, c}, nil
}

// A factory can resolve a key to no encrypter. A read then returns an error that names
// the key and closes the stored body, and a write returns one and stores nothing.
func TestEncryptedStorageReportsMissingEncrypter(t *testing.T) {
	for name, tt := range map[string]struct {
		custom map[string]string
		keyID  string
	}{
		"recorded key": {map[string]string{"encryption_algorithm": "AES", "encryption_key_id": "old"}, "old"},
		"default key":  {nil, "current"},
	} {
		t.Run("get/"+name, func(t *testing.T) {
			store := &closeCounter{Storage: memory.New()}
			if err := store.PutWithMetadata(t.Context(), "obj", strings.NewReader("stored"),
				&common.Metadata{Custom: tt.custom}); err != nil {
				t.Fatal(err)
			}
			encrypted := common.NewEncryptedStorage(store, missingKeys{plainEncrypter{keyID: "current"}})
			_, err := encrypted.GetWithContext(t.Context(), "obj")
			requireMissingEncrypter(t, err, tt.keyID)
			if store.open != 0 {
				t.Errorf("the refused read left %d bodies open", store.open)
			}
		})
	}
	for name, put := range map[string]func(common.Storage) error{
		"put": func(s common.Storage) error { return s.PutWithContext(t.Context(), "obj", strings.NewReader("new")) },
		"put with metadata": func(s common.Storage) error {
			return s.PutWithMetadata(t.Context(), "obj", strings.NewReader("new"), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := memory.New()
			err := put(common.NewEncryptedStorage(store, missingKeys{plainEncrypter{keyID: "current"}}))
			requireMissingEncrypter(t, err, "current")
			if exists, err := store.Exists(t.Context(), "obj"); err != nil || exists {
				t.Errorf("Exists after the refused write = %v, %v; want false", exists, err)
			}
		})
	}
}

func requireMissingEncrypter(t *testing.T, err error, keyID string) {
	t.Helper()
	if err == nil {
		t.Fatal("a missing encrypter gave no error")
	}
	if text := err.Error(); !strings.Contains(text, "yields no encrypter") || !strings.Contains(text, `"`+keyID+`"`) {
		t.Errorf("error %q does not name the missing encrypter and the key %q", text, keyID)
	}
}

// An encrypter without encryption reads only objects that were stored without it.
func TestEncryptedStorageRefusesNoopForEncryptedObject(t *testing.T) {
	tests := map[string]struct {
		custom  map[string]string
		refused bool
	}{
		"encrypted":            {map[string]string{"encryption_algorithm": "AES", "encryption_key_id": "k"}, true},
		"encrypted, no key":    {map[string]string{"encryption_algorithm": "AES"}, true},
		"key, no algorithm":    {map[string]string{"encryption_key_id": "k"}, true},
		"stored without":       {map[string]string{"encryption_algorithm": "none", "encryption_key_id": "k"}, false},
		"no record of a write": {nil, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := memory.New()
			if err := store.PutWithMetadata(t.Context(), "obj", strings.NewReader("stored"),
				&common.Metadata{Custom: tt.custom}); err != nil {
				t.Fatal(err)
			}
			body, err := common.NewEncryptedStorage(store, plainEncrypter{algorithm: "none", keyID: "k"}).Get("obj")
			if err == nil {
				defer func() { _ = body.Close() }()
			}
			if (err != nil) != tt.refused {
				t.Errorf("Get error %v; want a refusal: %v", err, tt.refused)
			}
		})
	}
}
