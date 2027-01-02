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
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// slowAnswer is how long a stalled call takes, so that a reader that waits for
// it gets an answer and the test fails without a hang.
const slowAnswer = 2 * time.Second

// stalledPoliciesClient answers a Get slowly, or at the end of its context.
type stalledPoliciesClient struct {
	mockManagementPoliciesClient
	calls   int
	limited bool // the context has a deadline
	ended   bool // the context ended during the call
}

func (c *stalledPoliciesClient) Get(ctx context.Context, group, account string, name armstorage.ManagementPolicyName, opts *armstorage.ManagementPoliciesClientGetOptions) (armstorage.ManagementPoliciesClientGetResponse, error) {
	c.calls++
	_, c.limited = ctx.Deadline()
	select {
	case <-ctx.Done():
		c.ended = true
		return armstorage.ManagementPoliciesClientGetResponse{}, ctx.Err()
	case <-time.After(slowAnswer):
		return c.mockManagementPoliciesClient.Get(ctx, group, account, name, opts)
	}
}

// TestAzure_PolicyReadEndsWithTheCaller: the read of a pass ends with its
// context, in the call of Azure and in the wait for a policy change.
func TestAzure_PolicyReadEndsWithTheCaller(t *testing.T) {
	for name, tc := range map[string]struct {
		locked bool
		calls  int
	}{
		"call of Azure": {calls: 1},
		"policy change": {locked: true},
	} {
		t.Run(name, func(t *testing.T) {
			rule := "r"
			client := &stalledPoliciesClient{mockManagementPoliciesClient: mockManagementPoliciesClient{policy: accountRules(namedRule(&rule))}}
			store := &Azure{containerName: "box", mgmtClient: client}
			if tc.locked {
				store.policiesMutex.Lock()
				time.AfterFunc(slowAnswer, store.policiesMutex.Unlock)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()
			if _, err := lifecycle.ReadRulesContext(ctx, store); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("ReadRulesContext error = %v, want %v", err, context.DeadlineExceeded)
			}
			if client.calls != tc.calls || client.ended != (tc.calls > 0) {
				t.Errorf("%d calls, ended with the context: %v, want %d and %v", client.calls, client.ended, tc.calls, tc.calls > 0)
			}
		})
	}
}

// TestAzure_GetPoliciesHasALimit: a read without a context ends too.
func TestAzure_GetPoliciesHasALimit(t *testing.T) {
	client := &stalledPoliciesClient{}
	store := &Azure{containerName: "box", mgmtClient: client}
	if _, err := store.GetPolicies(); err != nil {
		t.Fatal(err)
	}
	if !client.limited {
		t.Error("GetPolicies called Azure without a deadline")
	}
	client.limited = false
	if _, _, err := store.lifecycleRules(); err != nil {
		t.Fatal(err)
	}
	if !client.limited {
		t.Error("lifecycleRules called Azure without a deadline")
	}
}
