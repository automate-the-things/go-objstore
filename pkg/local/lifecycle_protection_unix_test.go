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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// plannedPass reads the rules, calls planned, and applies them as ApplyPolicies
// does.
func plannedPass(t *testing.T, l *Local, planned func()) error {
	t.Helper()
	rules, err := lifecycle.ReadRules(l)
	if err != nil {
		t.Fatal(err)
	}
	if planned != nil {
		planned()
	}
	_, err = lifecycle.Apply(t.Context(), l, rules, lifecycle.Options{PageSize: 3})
	return err
}

// eachPass runs test for the scheduled and for the manual pass.
func eachPass(t *testing.T, test func(t *testing.T, run func(l *Local))) {
	t.Helper()
	t.Run("scheduled", func(t *testing.T) { test(t, func(l *Local) { l.processLifecycle(t.Context()) }) })
	t.Run("manual", func(t *testing.T) {
		test(t, func(l *Local) { t.Logf("Apply() = %v", plannedPass(t, l, nil)) })
	})
}

func agePolicy() common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: "age", Retention: 5 * keepDay, Action: actionDelete}
}

// TestProtection_PolicyAddedDuringPass: a keep-newest policy that another store
// on the same policy file adds after an age-only pass has read its policies
// keeps its sets from that pass.
func TestProtection_PolicyAddedDuringPass(t *testing.T) {
	setup := func(t *testing.T) (l *Local, want []string, add func()) {
		l = openKeepStore(t, t.TempDir())
		mustAddPolicy(t, l, agePolicy())
		want = putComplete(t, l, "1", 9*keepDay)
		putOfAge(t, l, "elsewhere", 9*keepDay)
		other := openKeepStore(t, l.path)
		return l, want, func() {
			mustAddPolicy(t, other, common.LifecyclePolicy{
				ID: "keep", Prefix: keepPrefix, Retention: 5 * keepDay, Action: actionDelete, KeepNewest: 1,
			})
		}
	}
	t.Run("scheduled", func(t *testing.T) {
		l, want, add := setup(t)
		added := false
		l.afterJudge = func(string) {
			if !added {
				added = true
				add()
			}
		}
		l.processLifecycle(t.Context())
		requireKeys(t, l, want...)
	})
	t.Run("manual", func(t *testing.T) {
		l, want, add := setup(t)
		if err := plannedPass(t, l, add); err != nil {
			t.Error(err)
		}
		requireKeys(t, l, want...)
	})
}

// TestProtection_ArchiveLeavesAddedPolicy: the same for the source of an archive.
func TestProtection_ArchiveLeavesAddedPolicy(t *testing.T) {
	l := openKeepStore(t, t.TempDir())
	destination := openKeepStore(t, t.TempDir())
	archive := common.LifecyclePolicy{ID: "archive", Retention: 5 * keepDay, Action: actionArchive, Destination: destination}
	mustAddPolicy(t, l, archive)
	want := putComplete(t, l, "1", 9*keepDay)
	l.afterArchiveOpen = func(string) {
		l.afterArchiveOpen = nil
		mustAddPolicy(t, l, common.LifecyclePolicy{
			ID: "keep", Prefix: keepPrefix, Retention: 5 * keepDay, Action: actionDelete, KeepNewest: 1,
		})
	}
	l.processLifecycle(t.Context())
	requireKeys(t, l, want...)
}

// markedStore calls listed after the last page of a listing, and deleted after
// each delete.
type markedStore struct {
	*Local
	listed, deleted func()
}

func (s *markedStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := s.Local.ListWithOptions(ctx, opts)
	if err == nil && !page.Truncated && s.listed != nil {
		s.listed()
	}
	return page, err
}

// TestProtection_MarkerBeforeRemoval: the writer of a set that is older than the
// retention stores the marker after the listing. The set is complete and stays,
// with the set that was the newest until then.
func TestProtection_MarkerBeforeRemoval(t *testing.T) {
	setup := func(t *testing.T) (l *Local, want []string, mark func()) {
		l = newKeepStore(t, 1)
		want = append(putComplete(t, l, "1", 9*keepDay), putStopped(t, l, "2", 7*keepDay)...)
		marker := keepPrefix + "2/" + keepMarker
		return l, append(want, marker), func() { putOfAge(t, l, marker, 7*keepDay) }
	}
	t.Run("scheduled", func(t *testing.T) {
		l, want, mark := setup(t)
		l.afterList = mark
		l.processLifecycle(t.Context())
		requireKeys(t, l, want...)
	})
	t.Run("manual", func(t *testing.T) {
		l, want, mark := setup(t)
		if err := applyTo(t, &markedStore{Local: l, listed: mark}); err != nil {
			t.Error(err)
		}
		requireKeys(t, l, want...)
	})
}

func applyTo(t *testing.T, store common.Storage) error {
	t.Helper()
	rules, err := lifecycle.ReadRules(store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lifecycle.Apply(t.Context(), store, rules, lifecycle.Options{PageSize: 100})
	return err
}

func (s *markedStore) DeleteIfUnmodified(ctx context.Context, key string, modified time.Time) error {
	err := s.Local.DeleteIfUnmodified(ctx, key, modified)
	if err == nil && s.deleted != nil {
		s.deleted()
	}
	return err
}

// TestProtection_MarkerDuringRemoval: a marker stored after the first object of
// the set is gone marks a set with a gap. It goes too, so the next pass does not
// count the set and the usable one stays.
func TestProtection_MarkerDuringRemoval(t *testing.T) {
	setup := func(t *testing.T) (l *Local, want []string, mark func()) {
		l = newKeepStore(t, 1)
		want = putComplete(t, l, "1", 9*keepDay)
		putStopped(t, l, "2", 7*keepDay)
		marked := false
		return l, want, func() {
			if !marked {
				marked = true
				putOfAge(t, l, keepPrefix+"2/"+keepMarker, 7*keepDay)
			}
		}
	}
	t.Run("scheduled", func(t *testing.T) {
		l, want, mark := setup(t)
		l.afterSetRemoval = func(string) { mark() }
		l.processLifecycle(t.Context())
		l.processLifecycle(t.Context())
		requireKeys(t, l, want...)
	})
	t.Run("manual", func(t *testing.T) {
		l, want, mark := setup(t)
		for range 2 {
			if err := applyTo(t, &markedStore{Local: l, deleted: mark}); err != nil {
				t.Error(err)
			}
		}
		requireKeys(t, l, want...)
	})
}

// TestProtection_UnfinishedMarker: a write of the marker that stopped between its
// two renames completes no set, so the older set does not expire for it.
func TestProtection_UnfinishedMarker(t *testing.T) {
	eachPass(t, func(t *testing.T, run func(*Local)) {
		l := newKeepStore(t, 1)
		want := append(putComplete(t, l, "1", 9*keepDay), putComplete(t, l, "2", 7*keepDay)...)
		marker := filepath.Join(l.path, unfinishedName(rootName(keepPrefix+"2/"+keepMarker)))
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		run(l)
		requireKeys(t, l, want...)
	})
}

// TestProtection_LinkedPrefix: the objects behind a symbolic link have the key of
// the directory it points to, where no keep-newest prefix covers them. Nothing
// expires then, and the store refuses to add such a policy.
func TestProtection_LinkedPrefix(t *testing.T) {
	objects := []string{"data/1/a.dat", "data/1/" + keepMarker}
	for name, link := range map[string][2]string{
		"prefix":       {"backups", "data"},
		"set":          {"backups/1", "../data/1"},
		"above prefix": {"up", "."},
	} {
		keys := append(slices.Clone(objects), link[0]) // a listing names the link itself
		prefix := "backups/"
		if name == "above prefix" {
			prefix = "up/data/"
		}
		keep := common.LifecyclePolicy{ID: "keep", Prefix: prefix, Retention: 5 * keepDay, Action: actionDelete, KeepNewest: 1}
		open := func(t *testing.T) *Local {
			l := openKeepStore(t, t.TempDir())
			for _, key := range objects {
				putOfAge(t, l, key, 9*keepDay)
			}
			at := filepath.Join(l.path, link[0])
			if err := os.MkdirAll(filepath.Dir(at), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link[1], at); err != nil {
				t.Fatal(err)
			}
			mustAddPolicy(t, l, agePolicy())
			return l
		}
		t.Run(name, func(t *testing.T) {
			eachPass(t, func(t *testing.T, run func(*Local)) {
				l := open(t)
				// Another process can have added the policy to the file.
				if err := l.lifecycleManager.AddPolicy(keep); err != nil {
					t.Fatal(err)
				}
				run(l)
				requireKeys(t, l, keys...)
			})
			if name == "set" {
				return
			}
			t.Run("added during a pass", func(t *testing.T) {
				l := open(t)
				if err := plannedPass(t, l, func() {
					if err := l.lifecycleManager.AddPolicy(keep); err != nil {
						t.Fatal(err)
					}
				}); err != nil {
					t.Error(err)
				}
				requireKeys(t, l, keys...)
			})
			t.Run("refused", func(t *testing.T) {
				if err := open(t).AddPolicy(keep); !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), "symbolic link") {
					t.Errorf("AddPolicy() = %v, want it refused for the symbolic link", err)
				}
			})
		})
	}
}

// TestProtection_MarkerRemovalFlushed: the removal of a marker is made durable
// before another object of the set goes. When that fails the others stay.
func TestProtection_MarkerRemovalFlushed(t *testing.T) {
	eachPass(t, func(t *testing.T, run func(*Local)) {
		l := newKeepStore(t, 1)
		old := putComplete(t, l, "1", 9*keepDay)
		kept := putComplete(t, l, "2", 8*keepDay)
		flushes, marker := 0, filepath.Join(l.path, keepPrefix, "1", keepMarker)
		l.flushMarkerDir = func(_ dirTree, dir string) error {
			flushes++
			if _, err := os.Stat(marker); !os.IsNotExist(err) || dir != filepath.FromSlash(keepPrefix+"1") {
				t.Errorf("flushed %s with the marker stat %v, want its directory once it is gone", dir, err)
			}
			return errors.New("no flush")
		}
		run(l)
		requireKeys(t, l, slices.Concat(old[:len(old)-1], kept)...)
		if flushes != 1 {
			t.Errorf("%d flushes, want 1: the first failure ends the set", flushes)
		}
		l.flushMarkerDir = nil
		run(l)
		requireKeys(t, l, kept...)
	})
}
