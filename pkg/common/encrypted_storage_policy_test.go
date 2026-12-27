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
	"errors"
	"reflect"
	"testing"
	"time"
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

// revisionRecorder is a policyRecorder that tells a revision.
type revisionRecorder struct{ policyRecorder }

func (r *revisionRecorder) HeldPolicy(policy *LifecyclePolicy) (HeldPolicy, bool, error) {
	current, held, err := r.CurrentPolicy(policy)
	return HeldPolicy{Policy: current, Revision: "r1"}, held, err
}

// TestNewEncryptedStorage_HeldPolicy: the wrapper tells the revision that the
// wrapped storage tells, and none for a storage that has only CurrentPolicy.
func TestNewEncryptedStorage_HeldPolicy(t *testing.T) {
	plain := newMockUnderlyingStorage()
	for want, inner := range map[string]Storage{
		"": &struct {
			Storage
			*policyRecorder
		}{plain, &policyRecorder{err: errPolicyAnswer}},
		"r1": &struct {
			Storage
			*revisionRecorder
		}{plain, &revisionRecorder{policyRecorder{err: errPolicyAnswer}}},
	} {
		reader, ok := NewEncryptedStorage(inner, newKeyedFactory("keyA")).(interface {
			HeldPolicy(policy *LifecyclePolicy) (HeldPolicy, bool, error)
		})
		if !ok {
			t.Fatal("the wrapper has no HeldPolicy")
		}
		got, held, err := reader.HeldPolicy(&LifecyclePolicy{ID: "asked"})
		if got.Policy.ID != "current" || got.Revision != want || !held || !errors.Is(err, errPolicyAnswer) {
			t.Errorf("HeldPolicy() = %+v, %v, %v, want revision %q", got, held, err, want)
		}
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
