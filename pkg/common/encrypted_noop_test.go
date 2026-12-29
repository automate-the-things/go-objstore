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
