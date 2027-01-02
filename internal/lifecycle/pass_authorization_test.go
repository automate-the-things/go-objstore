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

package lifecycle

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// revisionStore lists two objects of each of two policies, tells the revision
// of a policy, and gives answer to each delete for the policy "first".
type revisionStore struct {
	common.Storage
	answer  error
	again   string   // is set when equal policies were added again
	deletes []string // key and the policy and revision it was authorized by
}

func (s *revisionStore) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	page := &common.ListResult{}
	for _, key := range []string{"a/1", "a/2", "b/1", "b/2"} {
		page.Objects = append(page.Objects, &common.ObjectInfo{
			Key: key, Metadata: &common.Metadata{LastModified: time.Now().Add(-48 * time.Hour)},
		})
	}
	return page, nil
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		if store, ok := v.(*revisionStore); ok {
			return store
		}
		return nil
	})
}

func (s *revisionStore) Held(context.Context) ([]Held, error) {
	var held []Held
	for _, policy := range authorizationPolicies() {
		held = append(held, Held{Policy: policy, Revision: "r-" + policy.ID + s.again})
	}
	return held, nil
}

func (s *revisionStore) WhileHeld(context.Context, []Held, func([]Held)) (bool, error) {
	return false, errors.New("not called by a pass")
}

func authorizationPolicies() []common.LifecyclePolicy {
	return []common.LifecyclePolicy{
		{ID: "first", Prefix: "a/", Retention: time.Hour, Action: "delete"},
		{ID: "second", Prefix: "b/", Retention: time.Hour, Action: "delete"},
	}
}

func (s *revisionStore) DeleteIfUnmodified(ctx context.Context, key string, _ time.Time) error {
	policy := AuthorizedBy(ctx)
	if policy == nil {
		return errors.New("no policy in the context")
	}
	s.deletes = append(s.deletes, key+" "+policy.Policy.ID+" "+policy.Revision)
	if policy.Policy.ID == "first" {
		return s.answer
	}
	return nil
}

// TestApply_NamesThePolicyItActsFor: each conditional call gets the policy and
// its revision. A storage that answers that the policy changed ends that policy
// only and is no failure, and one that cannot read its policies ends the pass.
func TestApply_NamesThePolicyItActsFor(t *testing.T) {
	first, second := []string{"a/1 first r-first", "a/2 first r-first"}, []string{"b/1 second r-second", "b/2 second r-second"}
	for name, tc := range map[string]struct {
		answer  error
		deletes []string
		fails   bool
	}{
		"held":    {deletes: slices.Concat(first, second)},
		"changed": {answer: ErrPolicyChanged, deletes: slices.Concat(first[:1], second)},
		"unread":  {answer: ErrPolicyUnread, deletes: first[:1], fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &revisionStore{answer: tc.answer}
			rules := Rules{Policies: authorizationPolicies()}
			_, err := Apply(t.Context(), store, rules, Options{
				Backend:  "local",
				PageSize: 10,
				OnError:  func(key, action string, err error) { t.Errorf("%s of %s: %v", action, key, err) },
			})
			if (err != nil) != tc.fails || !errors.Is(err, tc.answer) && tc.fails {
				t.Errorf("Apply = %v, want an error: %v", err, tc.fails)
			}
			if !slices.Equal(store.deletes, tc.deletes) {
				t.Errorf("deletes = %q, want %q", store.deletes, tc.deletes)
			}
		})
	}
}

// TestAuthorizedBy_NoPolicy: a context outside a pass holds no policy.
// TestApply_KeepsTheRevisionItBeganWith: equal policies added again after the
// rules were read, or during the pass, do not act.
func TestApply_KeepsTheRevisionItBeganWith(t *testing.T) {
	store := &revisionStore{Storage: rulesOnly{}}
	rules, err := ReadRules(store)
	if err != nil {
		t.Fatal(err)
	}
	store.again = " again"
	if _, err := Apply(t.Context(), store, rules, Options{Backend: "local", PageSize: 10}); err != nil {
		t.Errorf("Apply = %v", err)
	}
	if len(store.deletes) != 0 {
		t.Errorf("deletes = %q, want none", store.deletes)
	}
}

// rulesOnly is a storage that answers GetPolicies only.
type rulesOnly struct{ common.Storage }

func (rulesOnly) GetPolicies() ([]common.LifecyclePolicy, error) { return authorizationPolicies(), nil }

func TestAuthorizedBy_NoPolicy(t *testing.T) {
	if policy := AuthorizedBy(t.Context()); policy != nil {
		t.Errorf("AuthorizedBy = %+v, want nil", policy)
	}
}
