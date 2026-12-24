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

package objstore

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// racingStore has no conditional delete, and its object is replaced as soon as
// a pass has read the object's metadata to check it.
type racingStore struct {
	common.Storage
	replace func()
}

func (r *racingStore) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	md, err := r.Storage.GetMetadata(ctx, key)
	r.replace()
	return md, err
}

// racingDeleter is a racingStore with a conditional delete. The replacement
// arrives just before the store takes its lock.
type racingDeleter struct{ racingStore }

func (r *racingDeleter) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	r.replace()
	cd, ok := r.Storage.(common.ConditionalDeleter)
	if !ok {
		return errors.ErrUnsupported
	}
	return cd.DeleteIfUnmodified(ctx, key, lastModified)
}

// TestApplyPolicies_KeepsReplacementWrittenBeforeDelete: a replacement written
// between a pass's last look at an object and its delete stays, and a backend
// without a conditional delete deletes nothing and says why (#224).
func TestApplyPolicies_KeepsReplacementWrittenBeforeDelete(t *testing.T) {
	encrypted := func(s common.Storage) common.Storage {
		return common.NewEncryptedStorage(s, stubEncrypterFactory{})
	}
	for name, tt := range map[string]struct {
		wrap        func(racingStore) common.Storage
		unsupported bool
	}{
		"no conditional delete":            {func(r racingStore) common.Storage { return &r }, true},
		"encrypted, no conditional delete": {func(r racingStore) common.Storage { return encrypted(&r) }, true},
		"conditional delete":               {func(r racingStore) common.Storage { return &racingDeleter{r} }, false},
		"encrypted, conditional delete":    {func(r racingStore) common.Storage { return encrypted(&racingDeleter{r}) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			put := func(body string) {
				if err := mem.Put("a", strings.NewReader(body)); err != nil {
					t.Error(err)
				}
			}
			put("old")
			if err := mem.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: 1, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)

			Reset()
			t.Cleanup(Reset)
			backend := tt.wrap(racingStore{Storage: mem, replace: func() { put("fresh") }})
			if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"m": backend}, DefaultBackend: "m"}); err != nil {
				t.Fatal(err)
			}

			var failures []error
			result, err := ApplyPolicies(context.Background(), "", func(_, _ string, err error) {
				failures = append(failures, err)
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.ObjectsProcessed != 0 {
				t.Errorf("ObjectsProcessed = %d, want 0", result.ObjectsProcessed)
			}
			if !tt.unsupported && len(failures) != 0 {
				t.Errorf("failures = %v, want none", failures)
			}
			if tt.unsupported && (len(failures) != 1 || !errors.Is(failures[0], errors.ErrUnsupported) ||
				!strings.Contains(failures[0].Error(), "cannot delete conditionally")) {
				t.Errorf("failures = %v, want one that names the missing conditional delete", failures)
			}

			r, err := mem.Get("a")
			if err != nil {
				t.Fatalf("the object was deleted: %v", err)
			}
			data, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]string{true: "old", false: "fresh"}[tt.unsupported]; string(data) != want {
				t.Errorf("a = %q, want %q", data, want)
			}
		})
	}
}
