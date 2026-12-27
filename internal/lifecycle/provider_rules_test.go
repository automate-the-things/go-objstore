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
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/lifecycletest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// markingStore marks the policy of its provider's rule and has no reader.
type markingStore struct {
	common.Storage
	id string // of the provider's rule
}

func (s markingStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	policies := []common.LifecyclePolicy{
		{ID: s.id, Retention: time.Hour, Action: "delete"},
		{ID: "plain", Prefix: "logs/", Retention: time.Hour, Action: "delete"},
	}
	providerrule.Mark(&policies[0])
	return policies, nil
}

// readingStore has a reader too, which calls a rule without an ID by a name
// that no policy has.
type readingStore struct{ markingStore }

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		s, ok := v.(readingStore)
		if !ok {
			return nil
		}
		return func() ([]common.LifecyclePolicy, []string, error) {
			policies, err := s.GetPolicies()
			return policies, []string{"(no ID)"}, err
		}
	})
}

// TestReadRules_LeavesMarkedPolicies: a policy marked as provider only is never
// applied, with and without a reader for the store.
func TestReadRules_LeavesMarkedPolicies(t *testing.T) {
	lifecycletest.LeavesProviderRule(t, "tagged", map[string]common.Storage{"marks": markingStore{id: "tagged"}})
}

// TestApply_LeavesMarkedPolicyOfAnotherName: the mark counts also when the
// reader names the rule by something else than the ID of its policy.
func TestApply_LeavesMarkedPolicyOfAnotherName(t *testing.T) {
	store := readingStore{}
	rules, err := lifecycle.ReadRules(store)
	if err != nil {
		t.Fatal(err)
	}
	target := &lifecycletest.HidingStore{Storage: store}
	_, err = lifecycle.Apply(t.Context(), target, rules, lifecycle.Options{Backend: "cloud", PageSize: 10})
	if !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("Apply = %v, want ErrNotSupported", err)
	}
	if len(target.Deleted) != 1 || target.Deleted[0] != "logs/a" {
		t.Errorf("deleted %q, want logs/a only", target.Deleted)
	}
}
