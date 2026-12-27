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
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/listtest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// plainEncrypter is an Encrypter and its factory that leaves the data as it is.
type plainEncrypter struct{}

func (plainEncrypter) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(data), nil
}

func (plainEncrypter) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(data), nil
}

func (plainEncrypter) Algorithm() string { return "plain" }

func (plainEncrypter) KeyID() string { return "plain" }

func (plainEncrypter) DefaultKeyID() string { return "plain" }

func (e plainEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }

func (plainEncrypter) Close() error { return nil }

// opaqueTokenStorage has only the methods of Storage.
type opaqueTokenStorage struct{ common.Storage }

// answeringStorage has the capability and gives a fixed answer.
type answeringStorage struct {
	common.Storage
	answer bool
}

func (s answeringStorage) KeyTokens() bool { return s.answer }

func keyTokens(s common.Storage) bool {
	lister, ok := s.(common.KeyTokenLister)
	return ok && lister.KeyTokens()
}

// The listing cases of listtest skip a store that does not declare the
// capability, so the stores that must declare it are named here.
func TestKeyTokenListers(t *testing.T) {
	for name, s := range map[string]common.Storage{"local": local.New(), "memory": memory.New()} {
		if !keyTokens(s) {
			t.Errorf("%s does not declare key tokens", name)
		}
	}
}

func TestEncryptedStorageKeyTokens(t *testing.T) {
	for _, tt := range []struct {
		name       string
		underlying common.Storage
		want       bool
	}{
		{"memory", memory.New(), true},
		{"answers true", answeringStorage{answer: true}, true},
		{"answers false", answeringStorage{answer: false}, false},
		{"without the method", opaqueTokenStorage{memory.New()}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := keyTokens(common.NewEncryptedStorage(tt.underlying, plainEncrypter{})); got != tt.want {
				t.Errorf("KeyTokens() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEncryptedStorageListPages(t *testing.T) {
	listtest.Run(t, func(*testing.T) common.Storage {
		return common.NewEncryptedStorage(memory.New(), plainEncrypter{})
	})
}
