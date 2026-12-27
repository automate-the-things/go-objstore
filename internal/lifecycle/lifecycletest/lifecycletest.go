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

// Package lifecycletest holds the test of the lifecycle pass that the cloud
// stores share.
package lifecycletest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// HidingStore is a wrapper that has the methods of common.Storage and a
// conditional delete, and hides everything else the wrapped store can do. It
// lists the old objects keep/a and logs/a and records the deletes.
type HidingStore struct {
	common.Storage
	Deleted []string
}

// ListWithOptions lists the two objects.
func (s *HidingStore) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	page := &common.ListResult{}
	for _, key := range []string{"keep/a", "logs/a"} {
		page.Objects = append(page.Objects, &common.ObjectInfo{
			Key: key, Metadata: &common.Metadata{LastModified: time.Now().Add(-1000 * 24 * time.Hour)},
		})
	}
	return page, nil
}

// DeleteIfUnmodified records key.
func (s *HidingStore) DeleteIfUnmodified(_ context.Context, key string, _ time.Time) error {
	s.Deleted = append(s.Deleted, key)
	return nil
}

// noKeys is an encrypter factory for a wrapper that reads and writes nothing.
type noKeys struct{ common.EncrypterFactory }

func (noKeys) DefaultKeyID() string { return "none" }

// LeavesProviderRule checks that a pass leaves the rule id to the provider and
// applies the plain one. Each of stores holds two rules that delete: id, which
// no policy states in full and whose policy matches keep/a, and a plain one for
// logs/. The rules are read from the store itself, through a wrapper that hides
// it, and through the encrypting wrapper around both.
func LeavesProviderRule(t *testing.T, id string, stores map[string]common.Storage) {
	t.Helper()
	for name, store := range stores {
		hiding := &HidingStore{Storage: store}
		for how, read := range map[string]common.Storage{
			"direct":           store,
			"hidden":           hiding,
			"encrypted":        common.NewEncryptedStorage(store, noKeys{}),
			"encrypted hidden": common.NewEncryptedStorage(hiding, noKeys{}),
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				rules, err := lifecycle.ReadRules(read)
				if err != nil {
					t.Fatal(err)
				}
				if want := []string{id}; !slices.Equal(rules.ProviderOnly, want) {
					t.Errorf("provider only = %q, want %q", rules.ProviderOnly, want)
				}
				target := &HidingStore{Storage: store}
				_, err = lifecycle.Apply(t.Context(), target, rules, lifecycle.Options{Backend: "cloud", PageSize: 10})
				if !errors.Is(err, common.ErrNotSupported) {
					t.Errorf("Apply = %v, want ErrNotSupported", err)
				}
				if want := []string{"logs/a"}; !slices.Equal(target.Deleted, want) {
					t.Errorf("deleted %q, want %q", target.Deleted, want)
				}
			})
		}
	}
}
