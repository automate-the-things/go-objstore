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

package memory

import (
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func keepPolicy(id, prefix string, n int) common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: id, Prefix: prefix, Retention: 5 * 24 * time.Hour, Action: "delete", KeepNewest: n}
}

func TestMemory_AddPolicyRefusesBadKeepNewest(t *testing.T) {
	for name, spoil := range map[string]func(p *common.LifecyclePolicy){
		"negative count":   func(p *common.LifecyclePolicy) { p.KeepNewest = -1 },
		"archive action":   func(p *common.LifecyclePolicy) { p.Action = "archive" },
		"zero retention":   func(p *common.LifecyclePolicy) { p.Retention = 0 },
		"no closing slash": func(p *common.LifecyclePolicy) { p.Prefix = "other" },
		"contains a held":  func(p *common.LifecyclePolicy) { p.Prefix = "" },
		"inside a held":    func(p *common.LifecyclePolicy) { p.Prefix = "db/daily/" },
	} {
		t.Run(name, func(t *testing.T) {
			m := New()
			held := keepPolicy("held", "db/", 1)
			if err := m.AddPolicy(held); err != nil {
				t.Fatal(err)
			}
			policy := keepPolicy("new", "other/", 1)
			spoil(&policy)
			if err := m.AddPolicy(policy); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("AddPolicy() = %v, want ErrInvalidArgument", err)
			}
			got, err := m.GetPolicies()
			if err != nil || len(got) != 1 || got[0] != held {
				t.Errorf("GetPolicies() = %+v, %v, want only %+v", got, err, held)
			}
		})
	}
}

// putDays stores keys as objects that are days old.
func putDays(t *testing.T, m *Memory, days int, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if err := m.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		m.objects[key].metadata.LastModified = time.Now().Add(-time.Duration(days) * 24 * time.Hour)
	}
}

// TestProcess_HoldsPoliciesThroughRemoval: a count raised while the pass waits
// for the objects takes effect after the pass. AddPolicy does not return before
// the sets selected by the old count are gone.
func TestProcess_HoldsPoliciesThroughRemoval(t *testing.T) {
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	lm := NewLifecycleManager()
	if err := lm.AddPolicy(keepPolicy("keep", "db/", 1)); err != nil {
		t.Fatal(err)
	}
	putDays(t, m, 9, "db/1/a", "db/1/_COMPLETE")
	putDays(t, m, 8, "db/2/a", "db/2/_COMPLETE")

	m.mu.Lock()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		lm.Process(m)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for lm.mutex.TryLock() {
		lm.mutex.Unlock()
		if time.Now().After(deadline) {
			m.mu.Unlock()
			t.Fatal("the pass waits for the objects without holding the policies")
		}
		time.Sleep(time.Millisecond)
	}
	raised := make(chan []string, 1)
	go func() {
		if err := lm.AddPolicy(keepPolicy("keep", "db/", 2)); err != nil {
			t.Error(err)
		}
		keys, err := m.List("")
		if err != nil {
			t.Error(err)
		}
		raised <- keys
	}()
	m.mu.Unlock()
	if got := <-raised; len(got) != 2 {
		t.Errorf("objects left when AddPolicy returned: %q, want the newest set only", got)
	}
	<-passed
}

// TestDeleteIfUnmodified_PolicyAddedDuringPass: a pass that began with an
// age-only policy leaves the sets of a keep-newest policy added since.
func TestDeleteIfUnmodified_PolicyAddedDuringPass(t *testing.T) {
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	if err := m.AddPolicy(common.LifecyclePolicy{ID: "age", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	putDays(t, m, 9, "db/1/a", "db/1/_COMPLETE", "elsewhere")
	rules, err := lifecycle.ReadRules(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.AddPolicy(keepPolicy("keep", "db/", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Apply(t.Context(), m, rules, lifecycle.Options{}); err != nil {
		t.Error(err)
	}
	if got, want := slices.Sorted(maps.Keys(m.objects)), []string{"db/1/_COMPLETE", "db/1/a"}; !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
}

func TestProcess_KeepsNewestSets(t *testing.T) {
	logger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(logger) })
	var logs strings.Builder
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	lm := NewLifecycleManager()
	for _, policy := range []common.LifecyclePolicy{
		keepPolicy("keep", "db/", 1),
		keepPolicy("few", "mail/", 2),
		{ID: "age", Retention: time.Hour, Action: "delete"},
	} {
		if err := lm.AddPolicy(policy); err != nil {
			t.Fatal(err)
		}
	}
	putDays(t, m, 9, "db/1/a", "db/1/deep/b", "db/1/_COMPLETE", "mail/0/a", "mail/1/a", "mail/1/_COMPLETE")
	putDays(t, m, 8, "db/2/a", "db/2/deep/b", "db/2/_COMPLETE")
	putDays(t, m, 6, "db/stopped/a", "db/direct", "elsewhere/a")
	putDays(t, m, 1, "db/young/a")

	lm.Process(m)
	want := []string{"db/2/_COMPLETE", "db/2/a", "db/2/deep/b", "db/young/a", "mail/0/a", "mail/1/_COMPLETE", "mail/1/a"}
	if got := slices.Sorted(maps.Keys(m.objects)); !slices.Equal(got, want) {
		t.Errorf("objects left: %q, want %q", got, want)
	}
	if out := logs.String(); strings.Count(out, "too few complete backup sets") != 1 || !strings.Contains(out, "policy_id=few") {
		t.Errorf("log = %s, want one line that names the policy with too few sets", out)
	}
}
