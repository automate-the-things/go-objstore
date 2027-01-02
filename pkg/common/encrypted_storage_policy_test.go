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

package common

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
)

// policyRecorder answers CurrentPolicy and keeps the policy it was asked for.
type policyRecorder struct {
	asked string
	err   error
}

func (p *policyRecorder) CurrentPolicy(policy *LifecyclePolicy) (LifecyclePolicy, bool, error) {
	p.asked = policy.ID
	return LifecyclePolicy{ID: "current", Retention: time.Hour}, true, p.err
}

// TestNewEncryptedStorage_NoExportedField: whatever the wrapped storage can do,
// the wrapper has no field another package can read. Its holder could take the
// wrapped storage from there and write plaintext to it.
func TestNewEncryptedStorage_NoExportedField(t *testing.T) {
	plain, del, arch, rec := newMockUnderlyingStorage(), &deleteRecorder{}, &archiveRecorder{}, &policyRecorder{}
	for name, inner := range map[string]Storage{
		"plain": plain,
		"delete": &struct {
			Storage
			*deleteRecorder
		}{plain, del},
		"archive": &struct {
			Storage
			*archiveRecorder
		}{plain, arch},
		"policy": &struct {
			Storage
			*policyRecorder
		}{plain, rec},
		"delete, archive": &struct {
			Storage
			*deleteRecorder
			*archiveRecorder
		}{plain, del, arch},
		"delete, policy": &struct {
			Storage
			*deleteRecorder
			*policyRecorder
		}{plain, del, rec},
		"archive, policy": &struct {
			Storage
			*archiveRecorder
			*policyRecorder
		}{plain, arch, rec},
		"delete, archive, policy": &struct {
			Storage
			*deleteRecorder
			*archiveRecorder
			*policyRecorder
		}{plain, del, arch, rec},
	} {
		wrapper := reflect.TypeOf(NewEncryptedStorage(inner, newKeyedFactory("keyA")))
		for _, field := range reflect.VisibleFields(wrapper.Elem()) {
			if field.IsExported() {
				t.Errorf("%s: field %s of type %s is exported", name, field.Name, field.Type)
			}
		}
	}
}

// revisionRecorder is a policyRecorder with revisions.
type revisionRecorder struct {
	policyRecorder
	holder policyrev.Holder[LifecyclePolicy]
}

func (r *revisionRecorder) revisionHolder() policyrev.Holder[LifecyclePolicy] { return r.holder }

// TestNewEncryptedStorage_RevisionHolder: a pass over the wrapper gets the
// revisions of the wrapped storage, and none for a storage that has only
// CurrentPolicy.
func TestNewEncryptedStorage_RevisionHolder(t *testing.T) {
	plain := newMockUnderlyingStorage()
	want := persistentHolder{&PersistentLifecycleManager{}}
	for name, tc := range map[string]struct {
		inner Storage
		want  policyrev.Holder[LifecyclePolicy]
	}{
		"no revisions": {inner: &struct {
			Storage
			*policyRecorder
		}{plain, &policyRecorder{}}},
		"revisions": {inner: &struct {
			Storage
			*revisionRecorder
		}{plain, &revisionRecorder{holder: want}}, want: want},
	} {
		if got := policyrev.Of[LifecyclePolicy](NewEncryptedStorage(tc.inner, newKeyedFactory("keyA"))); got != tc.want {
			t.Errorf("%s: Of() = %v, want %v", name, got, tc.want)
		}
	}
}

// sourceRecorder is a store whose rules can be read with a context.
type sourceRecorder struct {
	Storage
	deleteRecorder
	read context.Context
}

func (s *sourceRecorder) testSource() *providerrule.Source[LifecyclePolicy] {
	return &providerrule.Source[LifecyclePolicy]{
		Store: s,
		Read: func(ctx context.Context) ([]LifecyclePolicy, []string, error) {
			s.read = ctx
			return nil, nil, ctx.Err()
		},
	}
}

func init() {
	providerrule.RegisterSource(func(v any) *providerrule.Source[LifecyclePolicy] {
		if source, ok := v.(interface {
			testSource() *providerrule.Source[LifecyclePolicy]
		}); ok {
			return source.testSource()
		}
		return nil
	})
}

// TestNewEncryptedStorage_RuleSource: the rules of a store are read with the
// context of the caller through the wrapper too, also through two. The wrapper
// is the Store of that read, since it adds nothing to it. A type that embeds the
// store can hide a rule, so the store stays the Store then.
func TestNewEncryptedStorage_RuleSource(t *testing.T) {
	encrypted := func(inner Storage) Storage { return NewEncryptedStorage(inner, newKeyedFactory("keyA")) }
	store := &sourceRecorder{Storage: newMockUnderlyingStorage()}
	once := encrypted(store)
	twice := encrypted(once)
	for name, tc := range map[string]struct {
		storage Storage
		want    any
	}{
		"once":     {storage: once, want: once},
		"twice":    {storage: twice, want: twice},
		"embedded": {storage: encrypted(&struct{ *sourceRecorder }{store}), want: store},
	} {
		source := providerrule.SourceOf[LifecyclePolicy](tc.storage)
		if source == nil {
			t.Errorf("%s: the wrapper has no read with a context", name)
			continue
		}
		if source.Store != tc.want {
			t.Errorf("%s: Store is a %T, want a %T", name, source.Store, tc.want)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := source.Read(ctx); !errors.Is(err, context.Canceled) || store.read != ctx {
			t.Errorf("%s: Read = %v, want the store to get the context", name, err)
		}
	}
	if source := providerrule.SourceOf[LifecyclePolicy](encrypted(newMockUnderlyingStorage())); source != nil {
		t.Error("the wrapper of a store without such a read has one")
	}
}

var errPolicyAnswer = errors.New("policy answer")

// TestNewEncryptedStorage_CurrentPolicyFollowsWrappedStorage: the wrapper reads
// a policy again exactly when the wrapped storage does, whatever else that
// storage can do, and gives its answer unchanged.
func TestNewEncryptedStorage_CurrentPolicyFollowsWrappedStorage(t *testing.T) {
	del, arch := &deleteRecorder{}, &archiveRecorder{}
	for name, wrap := range map[string]func(plain Storage, rec *policyRecorder) Storage{
		"alone": func(plain Storage, rec *policyRecorder) Storage {
			return &struct {
				Storage
				*policyRecorder
			}{plain, rec}
		},
		"with delete": func(plain Storage, rec *policyRecorder) Storage {
			return &struct {
				Storage
				*deleteRecorder
				*policyRecorder
			}{plain, del, rec}
		},
		"with archive": func(plain Storage, rec *policyRecorder) Storage {
			return &struct {
				Storage
				*archiveRecorder
				*policyRecorder
			}{plain, arch, rec}
		},
		"with both": func(plain Storage, rec *policyRecorder) Storage {
			return &struct {
				Storage
				*deleteRecorder
				*archiveRecorder
				*policyRecorder
			}{plain, del, arch, rec}
		},
	} {
		for depth := 1; depth <= 2; depth++ {
			t.Run(name+map[int]string{1: ", wrapped once", 2: ", wrapped twice"}[depth], func(t *testing.T) {
				rec := &policyRecorder{err: errors.New("policy answer")}
				inner := wrap(newMockUnderlyingStorage(), rec)
				store := inner
				for range depth {
					store = NewEncryptedStorage(store, newKeyedFactory("keyA"))
				}
				reader, ok := store.(currentPolicyReader)
				if !ok {
					t.Fatal("the wrapper has no CurrentPolicy")
				}
				got, found, err := reader.CurrentPolicy(&LifecyclePolicy{ID: "asked"})
				if got.ID != "current" || !found || err != rec.err || rec.asked != "asked" {
					t.Errorf("CurrentPolicy() = %v, %v, %v after asking for %q", got.ID, found, err, rec.asked)
				}
				_, innerDeletes := inner.(ConditionalDeleter)
				_, innerArchives := inner.(ConditionalArchiver)
				_, deletes := store.(ConditionalDeleter)
				_, archives := store.(ConditionalArchiver)
				if deletes != innerDeletes || archives != innerArchives {
					t.Errorf("deletes %v and archives %v, want %v and %v", deletes, archives, innerDeletes, innerArchives)
				}
			})
		}
	}

	if _, ok := NewEncryptedStorage(newMockUnderlyingStorage(), newKeyedFactory("keyA")).(currentPolicyReader); ok {
		t.Error("the wrapper has CurrentPolicy and the wrapped storage has not")
	}
}
