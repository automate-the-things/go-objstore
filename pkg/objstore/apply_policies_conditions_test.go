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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// ruleHolder is a policyRecorder whose provider holds rules of its own.
type ruleHolder struct {
	*policyRecorder
	providerOnly []string
}

func init() {
	providerrule.Register(func(v any) providerrule.Reader[common.LifecyclePolicy] {
		h, ok := v.(*ruleHolder)
		if !ok {
			return nil
		}
		return func() ([]common.LifecyclePolicy, []string, error) { return h.policies, h.providerOnly, nil }
	})
}

// TestApplyPolicies_LeavesProviderOnlyRules checks that a manual pass touches
// no object for a rule only the provider can apply, answers not supported with
// its ID, still lists it, and applies the plain policy beside it. The answer is
// the same through the encrypting wrapper and without a plain policy.
func TestApplyPolicies_LeavesProviderOnlyRules(t *testing.T) {
	store := initPolicyRecorder(t)
	for _, key := range []string{"keep/a", "logs/a"} {
		if err := store.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	archiver := newRecordingArchiver(t)
	store.policies = []common.LifecyclePolicy{
		{ID: "tagged", Retention: 1, Action: "delete"},
		{ID: "tagged-archive", Retention: 1, Action: "archive", Destination: archiver},
		{ID: "plain", Prefix: "logs/", Retention: 1, Action: "delete"},
	}
	time.Sleep(time.Millisecond)
	holder := &ruleHolder{policyRecorder: store, providerOnly: []string{"tagged", "tagged-archive", "unlisted"}}
	initMem := func(backend common.Storage) {
		t.Helper()
		Reset()
		if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"mem": backend}, DefaultBackend: "mem"}); err != nil {
			t.Fatal(err)
		}
	}
	wantRefused := func(processed int) {
		t.Helper()
		result, err := ApplyPolicies(context.Background(), "", nil)
		if !errors.Is(err, common.ErrNotSupported) {
			t.Fatalf("ApplyPolicies error = %v, want ErrNotSupported", err)
		}
		for _, id := range holder.providerOnly {
			if !strings.Contains(err.Error(), `"`+id+`"`) {
				t.Errorf("error %q does not name %q", err, id)
			}
		}
		if result == nil || result.ObjectsProcessed != processed {
			t.Errorf("result = %+v, want %d objects processed", result, processed)
		}
	}
	initMem(holder)
	wantRefused(1)

	for key, want := range map[string]bool{"keep/a": true, "logs/a": false} {
		got, err := store.Exists(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s exists = %v, want %v", key, got, want)
		}
	}
	if len(archiver.keys) != 0 {
		t.Errorf("archived %v, want nothing", archiver.keys)
	}
	if got, err := GetPolicies(""); err != nil || len(got) != 3 {
		t.Errorf("GetPolicies = %+v, %v, want every rule listed", got, err)
	}

	store.policies = store.policies[:2]
	wantRefused(0)
	initMem(common.NewEncryptedStorage(holder, stubEncrypterFactory{}))
	wantRefused(0)
}

// unlistable is a policyRecorder that cannot list.
type unlistable struct{ *policyRecorder }

func (*unlistable) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return nil, fmt.Errorf("%w: detail of the backend", common.ErrNotSupported)
}

// TestApplyPolicies_ListingNotSupportedHasNoResult: the servers show a client
// the text of a not supported error only when a result comes with it, so the
// error of a backend must come without one.
func TestApplyPolicies_ListingNotSupportedHasNoResult(t *testing.T) {
	store := initPolicyRecorder(t)
	store.policies = []common.LifecyclePolicy{
		{ID: "p", Retention: 1, Action: "delete"},
		{ID: "left-out", Retention: 1, Action: "archive"},
	}
	Reset()
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"mem": &unlistable{store}}, DefaultBackend: "mem"}); err != nil {
		t.Fatal(err)
	}
	result, err := ApplyPolicies(context.Background(), "", nil)
	if !errors.Is(err, common.ErrNotSupported) || result != nil {
		t.Errorf("ApplyPolicies = %+v, %v, want no result and ErrNotSupported", result, err)
	}
}

// listedHook calls listed once the listing has finished: between the start of
// ApplyPolicies and its actions.
type listedHook struct {
	*local.Local
	listed func()
}

func (h *listedHook) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := h.Local.ListWithOptions(ctx, opts)
	if err == nil && !page.Truncated {
		h.listed()
	}
	return page, err
}

// TestApplyPolicies_FollowsPolicyFile: a policy another process removes while
// the pass lists acts on nothing, and a policy file that stops parsing ends
// the pass with an error.
func TestApplyPolicies_FollowsPolicyFile(t *testing.T) {
	for _, damage := range []bool{false, true} {
		t.Run(fmt.Sprintf("damage=%v", damage), func(t *testing.T) {
			dir := t.TempDir()
			open := func() *local.Local {
				store, ok := local.New().(*local.Local)
				if !ok {
					t.Fatal("local.New() is not a *local.Local")
				}
				if err := store.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
					t.Fatal(err)
				}
				return store
			}
			store, other := open(), open()
			if err := store.Put("logs/a", strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
			if err := store.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: 1, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)

			Reset()
			t.Cleanup(Reset)
			hook := &listedHook{Local: store, listed: func() {
				err := other.RemovePolicy("p")
				if damage {
					err = os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile), []byte("{"), 0o600)
				}
				if err != nil {
					t.Error(err)
				}
			}}
			if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"local": hook}, DefaultBackend: "local"}); err != nil {
				t.Fatal(err)
			}

			result, err := ApplyPolicies(context.Background(), "", nil)
			if (err != nil) != damage {
				t.Errorf("ApplyPolicies error = %v, want an error: %v", err, damage)
			}
			if err == nil && result.ObjectsProcessed != 0 {
				t.Errorf("%d objects processed, want none", result.ObjectsProcessed)
			}
			if got, err := store.Exists(context.Background(), "logs/a"); err != nil || !got {
				t.Errorf("logs/a exists = %v, %v, want it kept", got, err)
			}
		})
	}
}
