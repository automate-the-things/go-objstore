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

package lifecycle_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// guardedLocal embeds a local store, so it has the store's revisions too, and
// decides itself which rules it gives.
type guardedLocal struct {
	*local.Local
	hidden string // the ID of a rule it leaves out
	err    error
}

func (g *guardedLocal) GetPolicies() ([]common.LifecyclePolicy, error) {
	if g.err != nil {
		return nil, g.err
	}
	policies, err := g.Local.GetPolicies()
	return slices.DeleteFunc(policies, func(p common.LifecyclePolicy) bool { return p.ID == g.hidden }), err
}

// plainKeys gives an encrypter that changes nothing.
type plainKeys struct{}

func (plainKeys) DefaultKeyID() string                          { return "plain" }
func (plainKeys) GetEncrypter(string) (common.Encrypter, error) { return plainKeys{}, nil }
func (plainKeys) Close() error                                  { return nil }
func (plainKeys) Algorithm() string                             { return "plain" }
func (plainKeys) KeyID() string                                 { return "plain" }

func (plainKeys) Encrypt(_ context.Context, plain io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(plain), nil
}

func (plainKeys) Decrypt(_ context.Context, stored io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(stored), nil
}

// TestReadRules_WrapperOfLocal: a pass acts only by the rules that GetPolicies
// of the configured storage gives. A wrapper that embeds a local store hides a
// rule, or refuses the call and so ends the pass, also inside the encrypting
// wrapper. The local store itself gives all its rules.
func TestReadRules_WrapperOfLocal(t *testing.T) {
	denied := errors.New("no permission to read the policies")
	for name, tc := range map[string]struct {
		wrap  func(store *local.Local) common.Storage
		want  error
		rules []string // the IDs of those given
		left  []string // the objects left where the store has its lock
	}{
		"plain": {wrap: func(store *local.Local) common.Storage { return store }, rules: []string{"audit", "logs"}},
		"encrypted": {wrap: func(store *local.Local) common.Storage {
			return common.NewEncryptedStorage(store, plainKeys{})
		}, rules: []string{"audit", "logs"}},
		"hides a rule": {wrap: func(store *local.Local) common.Storage {
			return &guardedLocal{Local: store, hidden: "audit"}
		}, rules: []string{"logs"}, left: []string{"audit/a"}},
		"hides a rule, encrypted": {wrap: func(store *local.Local) common.Storage {
			return common.NewEncryptedStorage(&guardedLocal{Local: store, hidden: "audit"}, plainKeys{})
		}, rules: []string{"logs"}, left: []string{"audit/a"}},
		"refuses": {wrap: func(store *local.Local) common.Storage {
			return &guardedLocal{Local: store, err: denied}
		}, want: denied, left: []string{"audit/a", "logs/a"}},
	} {
		for _, manager := range []string{"memory", "persistent"} {
			t.Run(name+"/"+manager, func(t *testing.T) {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{
					"path":                 t.TempDir(),
					"lifecycleManagerType": manager,
				}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				storage := tc.wrap(store)
				if policyrev.Of[common.LifecyclePolicy](storage) == nil {
					t.Fatal("the storage tells no revisions")
				}
				for _, id := range []string{"audit", "logs"} {
					if err := storage.Put(id+"/a", strings.NewReader("x")); err != nil {
						t.Fatal(err)
					}
					if err := storage.AddPolicy(common.LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Nanosecond, Action: "delete"}); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(10 * time.Millisecond)

				rules, err := lifecycle.ReadRules(storage)
				if !errors.Is(err, tc.want) {
					t.Errorf("ReadRules = %v, want %v", err, tc.want)
				}
				if err == nil {
					applyLocal(t, storage, rules)
				}
				want := tc.left
				if !hasStoreLock() {
					want = []string{"audit/a", "logs/a"}
				}
				var given []string
				for i := range rules.Policies {
					given = append(given, rules.Policies[i].ID)
				}
				slices.Sort(given)
				if !slices.Equal(given, tc.rules) {
					t.Errorf("rules %q, want %q", given, tc.rules)
				}
				var left []string
				for _, key := range []string{"audit/a", "logs/a"} {
					kept, err := store.Exists(t.Context(), key)
					if err != nil {
						t.Fatal(err)
					}
					if kept {
						left = append(left, key)
					}
				}
				if !slices.Equal(left, want) {
					t.Errorf("left %q, want %q", left, want)
				}
			})
		}
	}
}

// redirected embeds a local store, and gives each policy another destination
// than the store holds.
type redirected struct {
	*local.Local
	destination common.Archiver
}

func (r *redirected) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies, err := r.Local.GetPolicies()
	for i := range policies {
		policies[i].Destination = r.destination
	}
	return policies, err
}

// redirectedHiding is redirected behind a wrapper that hides the revisions.
type redirectedHiding struct {
	hidingHolder
	given *redirected
}

func (r *redirectedHiding) GetPolicies() ([]common.LifecyclePolicy, error) {
	return r.given.GetPolicies()
}

func (r *redirectedHiding) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	return r.local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// tagged is a destination Go cannot compare.
type tagged struct {
	common.Storage
	tags []string
}

// TestApply_WrapperNamesDestination: a pass archives only when the storage and
// the store that holds the policy name the same destination. Otherwise the
// object stays, there is no copy, and the error names the policy.
func TestApply_WrapperNamesDestination(t *testing.T) {
	if !hasStoreLock() {
		t.Skip("the local store archives only with its store lock")
	}
	newStore := func(t *testing.T, manager string) *local.Local {
		t.Helper()
		store, ok := local.New().(*local.Local)
		if !ok {
			t.Fatal("local.New() is not a *local.Local")
		}
		if err := store.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": manager}, common.Credentials{}); err != nil {
			t.Fatal(err)
		}
		return store
	}
	tags, otherTags := []string{"a"}, []string{"a"}
	for name, tc := range map[string]struct {
		held, given func(own, other *local.Local) common.Archiver
		archived    bool
	}{
		"same": {
			held:     func(own, _ *local.Local) common.Archiver { return own },
			given:    func(own, _ *local.Local) common.Archiver { return own },
			archived: true,
		},
		"another": {
			held:  func(own, _ *local.Local) common.Archiver { return own },
			given: func(_, other *local.Local) common.Archiver { return other },
		},
		"none held": {
			held:  func(*local.Local, *local.Local) common.Archiver { return nil },
			given: func(_, other *local.Local) common.Archiver { return other },
		},
		"same without a comparison": {
			held:     func(own, _ *local.Local) common.Archiver { return tagged{own, tags} },
			given:    func(own, _ *local.Local) common.Archiver { return tagged{own, tags} },
			archived: true,
		},
		"another without a comparison": {
			held:  func(own, _ *local.Local) common.Archiver { return tagged{own, tags} },
			given: func(_, other *local.Local) common.Archiver { return tagged{other, tags} },
		},
		"other tags without a comparison": {
			held:  func(own, _ *local.Local) common.Archiver { return tagged{own, tags} },
			given: func(own, _ *local.Local) common.Archiver { return tagged{own, otherTags} },
		},
	} {
		for _, manager := range []string{"memory", "persistent"} {
			for _, hidden := range []bool{false, true} {
				if hidden && name == "same without a comparison" {
					// The store makes no copy for a policy it gets
					// without a revision and cannot compare.
					continue
				}
				kind := manager
				if hidden {
					kind += ", hidden revisions"
				}
				t.Run(name+"/"+kind, func(t *testing.T) {
					store, own, other := newStore(t, manager), newStore(t, manager), newStore(t, manager)
					if err := store.Put("logs/a", strings.NewReader("x")); err != nil {
						t.Fatal(err)
					}
					if err := store.AddPolicy(common.LifecyclePolicy{
						ID: "archive", Prefix: "logs/", Retention: time.Nanosecond, Action: "archive", Destination: tc.held(own, other),
					}); err != nil {
						t.Fatal(err)
					}
					time.Sleep(10 * time.Millisecond)
					given := &redirected{Local: store, destination: tc.given(own, other)}
					var storage common.Storage = given
					if hidden {
						storage = &redirectedHiding{hidingHolder{Storage: store, local: store, change: func() {}}, given}
					}
					rules, err := lifecycle.ReadRules(storage)
					if err != nil {
						t.Fatal(err)
					}
					_, err = lifecycle.Apply(t.Context(), storage, rules, lifecycle.Options{Backend: "local", PageSize: 10})
					if tc.archived && err != nil {
						t.Errorf("Apply = %v", err)
					}
					if !tc.archived && (!errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `"archive"`)) {
						t.Errorf("Apply = %v, want ErrNotSupported with the policy", err)
					}
					for place, want := range map[*local.Local]bool{store: !tc.archived, own: tc.archived, other: false} {
						// A copy has the archive ID of its store before the key.
						keys, err := place.ListWithContext(t.Context(), "")
						has := slices.ContainsFunc(keys, func(key string) bool { return strings.HasSuffix(key, "logs/a") })
						if err != nil || has != want {
							t.Errorf("logs/a is in %s = %v, %v, want %v", place.GetPath(), has, err, want)
						}
					}
				})
			}
		}
	}
}

// cloudRules is a cloud store whose read of the rules gets no answer.
type cloudRules struct {
	common.Storage
	calls int   // of GetPolicies
	ended error // of the context of the read
}

func (c *cloudRules) GetPolicies() ([]common.LifecyclePolicy, error) {
	c.calls++
	return nil, nil
}

func init() {
	providerrule.RegisterSource(func(v any) *providerrule.Source[common.LifecyclePolicy] {
		store, ok := v.(*cloudRules)
		if !ok {
			return nil
		}
		return &providerrule.Source[common.LifecyclePolicy]{
			Store: store,
			Read: func(ctx context.Context) ([]common.LifecyclePolicy, []string, error) {
				select {
				case <-ctx.Done():
					store.ended = ctx.Err()
				case <-time.After(2 * time.Second):
				}
				return nil, nil, ctx.Err()
			},
		}
	})
}

// TestReadRulesContext_EndsBehindEncryption: the read of a cloud store behind
// the client-side encryption ends with the caller. The call without a context,
// which would run on, is not made.
func TestReadRulesContext_EndsBehindEncryption(t *testing.T) {
	store := &cloudRules{}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := lifecycle.ReadRulesContext(ctx, common.NewEncryptedStorage(store, plainKeys{})); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("ReadRulesContext error = %v, want %v", err, context.DeadlineExceeded)
	}
	if store.calls != 0 || !errors.Is(store.ended, context.DeadlineExceeded) {
		t.Errorf("%d calls without a context, and the read ended with %v, want none and %v", store.calls, store.ended, context.DeadlineExceeded)
	}
}
