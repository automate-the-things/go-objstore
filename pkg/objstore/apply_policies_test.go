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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// errNoStoreLock is the answer of a local store without the store lock.
var errNoStoreLock = fmt.Errorf("%w: no store lock", common.ErrNotSupported)

// unlockedStore is a local store as it is on a platform without the store lock.
type unlockedStore struct{ *local.Local }

func (unlockedStore) DeleteIfUnmodified(context.Context, string, time.Time) error {
	return errNoStoreLock
}

func (unlockedStore) ArchiveIfUnmodified(context.Context, string, time.Time, common.Archiver) error {
	return errNoStoreLock
}

// TestApplyPolicies_WithoutStoreLock: a pass over a local store without the
// store lock copies nothing and removes nothing, also through the encryption
// wrapper, and names both policies in its error. Every platform runs it with a
// stand-in for such a store, and one without the lock with the store itself.
func TestApplyPolicies_WithoutStoreLock(t *testing.T) {
	stores := map[string]func(*local.Local) common.Storage{
		"stand-in": func(l *local.Local) common.Storage { return unlockedStore{l} },
	}
	if !hasStoreLock() {
		stores["this platform"] = func(l *local.Local) common.Storage { return l }
	}
	for name, wrap := range stores {
		for _, encrypted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/encrypted=%v", name, encrypted), func(t *testing.T) {
				backend, archiver := wrap(openLocal(t, t.TempDir())), newMetadataArchiver(t)
				if encrypted {
					backend = common.NewEncryptedStorage(backend, flipFactory{})
				}
				keys := []string{"data/a", "data/b", "logs/a", "logs/b"}
				fill(t, backend, []common.LifecyclePolicy{
					{ID: "keep-copy", Prefix: "data/", Retention: 1, Action: "archive", Destination: archiver},
					{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
				}, keys...)

				result, err := applyTo(t, backend)
				wantNotSupported(t, err, "keep-copy")
				wantNotSupported(t, err, "expire")
				if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 0 {
					t.Errorf("result = %+v, want two policies and no object", result)
				}
				if len(archiver.keys) != 0 {
					t.Errorf("archived %v, want nothing", archiver.keys)
				}
				for _, key := range keys {
					if got := readObject(t, backend, key); got != key {
						t.Errorf("%s = %q, want it unchanged", key, got)
					}
				}
			})
		}
	}
}

// TestApplyPolicies_PagesThroughListing puts more expired objects than one
// list page holds and checks that ApplyPolicies processes every one of them,
// not only the first page (#224). Without the store lock it reports the policy
// as not applied and keeps every object.
func TestApplyPolicies_PagesThroughListing(t *testing.T) {
	t.Run("this platform", func(t *testing.T) {
		pagesThroughListing(t, func(l *local.Local) common.Storage { return l }, hasStoreLock())
	})
	t.Run("without the store lock", func(t *testing.T) {
		pagesThroughListing(t, func(l *local.Local) common.Storage { return unlockedStore{l} }, false)
	})
}

// pagesThroughListing applies a delete policy to the backend that wrap makes of
// a local store, which deletes objects if deletes is set and refuses to if not.
func pagesThroughListing(t *testing.T, wrap func(*local.Local) common.Storage, deletes bool) {
	old := applyPoliciesPageSize
	applyPoliciesPageSize = 4
	t.Cleanup(func() { applyPoliciesPageSize = old })

	dir := t.TempDir()
	store := new(local.Local)
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{
		Backends:       map[string]common.Storage{"loc": wrap(store)},
		DefaultBackend: "loc",
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Old objects are written straight to disk with no metadata sidecar, so
	// the listing reports the file's (backdated) modification time.
	past := time.Now().Add(-48 * time.Hour)
	writeOld := func(key string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, past, past); err != nil {
			t.Fatal(err)
		}
	}
	const expired = 15
	for i := range expired {
		writeOld(fmt.Sprintf("logs/%02d.txt", i))
	}
	// A recent object under the prefix, and an old one outside it, stay.
	if err := store.Put("logs/zz-new.txt", bytes.NewBufferString("x")); err != nil {
		t.Fatal(err)
	}
	writeOld("data/old.txt")
	keep := []string{"logs/zz-new.txt", "data/old.txt"}
	if err := store.AddPolicy(common.LifecyclePolicy{ID: "logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}

	var failures []string
	result, err := ApplyPolicies(context.Background(), "loc", func(key, action string, err error) {
		failures = append(failures, key+": "+err.Error())
	})
	processed := expired
	if deletes && err != nil {
		t.Fatalf("ApplyPolicies: %v", err)
	}
	if !deletes {
		processed = 0
		if !errors.Is(err, common.ErrNotSupported) || result == nil {
			t.Fatalf("ApplyPolicies() = %+v, %v; want a result and ErrNotSupported", result, err)
		}
	}
	if len(failures) != 0 {
		t.Fatalf("unexpected action failures: %v", failures)
	}
	if result.PoliciesCount != 1 || result.ObjectsProcessed != processed {
		t.Fatalf("result = %+v, want 1 policy and %d objects processed", *result, processed)
	}
	for i := range expired {
		key := fmt.Sprintf("logs/%02d.txt", i)
		_, err := os.Stat(filepath.Join(dir, key))
		if deletes && !os.IsNotExist(err) {
			t.Errorf("%s: expected deleted, got err=%v", key, err)
		}
		if !deletes && err != nil {
			t.Errorf("%s: expected kept, got err=%v", key, err)
		}
	}
	for _, key := range keep {
		if _, err := os.Stat(filepath.Join(dir, key)); err != nil {
			t.Errorf("%s: expected kept, got err=%v", key, err)
		}
	}
}

// TestApplyPolicies_NoPolicies returns a zero result without listing.
func TestApplyPolicies_NoPolicies(t *testing.T) {
	initBucketFacade(t)
	result, err := ApplyPolicies(context.Background(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.PoliciesCount != 0 || result.ObjectsProcessed != 0 {
		t.Fatalf("result = %+v, want zero", *result)
	}
}

// TestApplyPolicies_UnknownBackend returns the facade's error.
func TestApplyPolicies_UnknownBackend(t *testing.T) {
	initBucketFacade(t)
	if _, err := ApplyPolicies(context.Background(), "nope", nil); err == nil {
		t.Fatal("expected an error for an unknown backend")
	}
}

// stalledListStorage reports every listing page truncated, with the same
// continuation token each time.
type stalledListStorage struct {
	*mockStorage
	token string
	calls int
}

func (s *stalledListStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{{ID: "p", Prefix: "", Retention: time.Hour, Action: "delete"}}, nil
}

func (s *stalledListStorage) ListWithOptions(_ context.Context, _ *common.ListOptions) (*common.ListResult, error) {
	s.calls++
	if s.calls > 10 {
		return nil, fmt.Errorf("listed %d pages: the pass did not stop", s.calls)
	}
	return &common.ListResult{
		Objects:   []*common.ObjectInfo{{Key: "old", Metadata: &common.Metadata{LastModified: time.Now().Add(-48 * time.Hour)}}},
		Truncated: true,
		NextToken: s.token,
	}, nil
}

// DeleteIfUnmodified makes the pass list: without it the delete policy is left
// out before the listing.
func (s *stalledListStorage) DeleteIfUnmodified(_ context.Context, key string, _ time.Time) error {
	return fmt.Errorf("%s deleted from a listing that did not end", key)
}

// A truncated listing that gives no new continuation token makes
// ApplyPolicies fail rather than loop or stop with the store half seen (#224).
func TestApplyPolicies_StalledListing(t *testing.T) {
	for _, token := range []string{"", "t1"} {
		t.Run(fmt.Sprintf("token %q", token), func(t *testing.T) {
			Reset()
			t.Cleanup(Reset)
			fake := &stalledListStorage{mockStorage: newMockStorage("stalled"), token: token}
			if err := Initialize(&FacadeConfig{
				Backends:       map[string]common.Storage{"stalled": fake},
				DefaultBackend: "stalled",
			}); err != nil {
				t.Fatal(err)
			}
			res, err := ApplyPolicies(context.Background(), "stalled", nil)
			if !errors.Is(err, lifecycle.ErrListingStalled) {
				t.Fatalf("ApplyPolicies() = %+v, %v; want ErrListingStalled", res, err)
			}
		})
	}
}
