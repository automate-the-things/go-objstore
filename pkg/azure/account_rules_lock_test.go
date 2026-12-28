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

//go:build azureblob

package azure

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// racedPoliciesClient is one storage account. The next read of its policy calls
// afterRead, once, before it returns, with the answer already taken.
type racedPoliciesClient struct {
	mu        sync.Mutex
	account   mockManagementPoliciesClient
	afterRead func()
}

func (c *racedPoliciesClient) Get(ctx context.Context, group, account string, name armstorage.ManagementPolicyName, opts *armstorage.ManagementPoliciesClientGetOptions) (armstorage.ManagementPoliciesClientGetResponse, error) {
	c.mu.Lock()
	resp, err := c.account.Get(ctx, group, account, name, opts)
	afterRead := c.afterRead
	c.afterRead = nil
	c.mu.Unlock()
	if afterRead != nil {
		afterRead()
	}
	return resp, err
}

func (c *racedPoliciesClient) CreateOrUpdate(ctx context.Context, group, account string, name armstorage.ManagementPolicyName, policy armstorage.ManagementPolicy, opts *armstorage.ManagementPoliciesClientCreateOrUpdateOptions) (armstorage.ManagementPoliciesClientCreateOrUpdateResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.account.CreateOrUpdate(ctx, group, account, name, policy, opts)
}

func (c *racedPoliciesClient) Delete(ctx context.Context, group, account string, name armstorage.ManagementPolicyName, opts *armstorage.ManagementPoliciesClientDeleteOptions) (armstorage.ManagementPoliciesClientDeleteResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.account.Delete(ctx, group, account, name, opts)
}

// TestAzure_PolicyWrites_KeepRuleOfOtherStore: a rule that the store of another
// container adds while a store is between its read and its write stays in the
// account.
func TestAzure_PolicyWrites_KeepRuleOfOtherStore(t *testing.T) {
	policy := func(id string) common.LifecyclePolicy {
		return common.LifecyclePolicy{ID: id, Prefix: "logs/", Retention: 24 * time.Hour, Action: actionDelete}
	}
	for name, tc := range map[string]struct {
		before       []string
		otherAccount string
		change       func(*Azure) error
		want         []string
	}{
		"remove the last rule": {
			before: []string{"ours"},
			change: func(a *Azure) error { return a.RemovePolicy("ours") },
			want:   []string{"theirs"},
		},
		"remove the last rule, account name in capitals": {
			before:       []string{"ours"},
			otherAccount: "RACED",
			change:       func(a *Azure) error { return a.RemovePolicy("ours") },
			want:         []string{"theirs"},
		},
		"remove one of two rules": {
			before: []string{"kept", "ours"},
			change: func(a *Azure) error { return a.RemovePolicy("ours") },
			want:   []string{"kept", "theirs"},
		},
		"add a rule": {
			before: []string{"kept"},
			change: func(a *Azure) error { return a.AddPolicy(policy("ours")) },
			want:   []string{"kept", "ours", "theirs"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			otherAccount := tc.otherAccount
			if otherAccount == "" {
				otherAccount = "raced"
			}
			client := &racedPoliciesClient{}
			store := &Azure{accountName: "raced", containerName: "box", mgmtClient: client}
			other := &Azure{accountName: otherAccount, containerName: "other", mgmtClient: client}

			for _, id := range tc.before {
				if err := store.AddPolicy(policy(id)); err != nil {
					t.Fatalf("AddPolicy(%q) error = %v", id, err)
				}
			}

			added := make(chan error, 1)
			client.afterRead = func() {
				done := make(chan struct{})
				go func() {
					defer close(done)
					added <- other.AddPolicy(policy("theirs"))
				}()
				// The other store waits for this one, or is done at once.
				select {
				case <-done:
				case <-time.After(100 * time.Millisecond):
				}
			}
			if err := tc.change(store); err != nil {
				t.Fatalf("change error = %v", err)
			}
			if err := <-added; err != nil {
				t.Fatalf("AddPolicy of the other store error = %v", err)
			}

			var got []string
			if client.account.policy != nil {
				for _, rule := range client.account.policy.Properties.Policy.Rules {
					got = append(got, *rule.Name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("rules of the account = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAzure_PolicyWrites_OtherAccountDoesNotWait: the lock is one for each
// account, so a slow answer for one account holds up no other.
func TestAzure_PolicyWrites_OtherAccountDoesNotWait(t *testing.T) {
	defer lockAccountRules("slow")()
	store := &Azure{accountName: "quick", containerName: "box", mgmtClient: &mockManagementPoliciesClient{}}
	done := make(chan error, 1)
	go func() { done <- store.RemovePolicy("none") }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("RemovePolicy error = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("RemovePolicy waits for the lock of another account")
	}
}
