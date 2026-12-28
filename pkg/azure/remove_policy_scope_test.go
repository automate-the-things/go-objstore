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
	"errors"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"
)

// TestAzure_RemovePolicy_Scope: a store removes a rule only when all of it lies
// in its own container. Any other rule of that name stays with every other rule
// of the account, and the error names it.
func TestAzure_RemovePolicy_Scope(t *testing.T) {
	prefixes := func(matches ...string) *armstorage.ManagementPolicyFilter {
		filter := &armstorage.ManagementPolicyFilter{}
		for _, match := range matches {
			filter.PrefixMatch = append(filter.PrefixMatch, &match)
		}
		return filter
	}
	for name, tc := range map[string]struct {
		filters *armstorage.ManagementPolicyFilter
		removed bool
	}{
		"own container":                {filters: prefixes("box/"), removed: true},
		"two prefixes, own container":  {filters: prefixes("box/logs/", "box/tmp/"), removed: true},
		"own and another container":    {filters: prefixes("box/logs/", "other/logs/")},
		"another and own container":    {filters: prefixes("other/logs/", "box/logs/")},
		"another container":            {filters: prefixes("other/logs/")},
		"start of the container name":  {filters: prefixes("bo")},
		"container name without slash": {filters: prefixes("box")},
		"no prefix":                    {filters: prefixes()},
		"empty prefix":                 {filters: prefixes("")},
		"prefix without a value":       {filters: &armstorage.ManagementPolicyFilter{PrefixMatch: []*string{nil}}},
		"no filters":                   {},
	} {
		t.Run(name, func(t *testing.T) {
			shared, kept := "shared", "kept"
			rule := namedRule(&shared)
			rule.Definition.Filters = tc.filters
			client := &mockManagementPoliciesClient{policy: accountRules(namedRule(&kept), rule)}
			store := &Azure{containerName: "box", mgmtClient: client}
			want := asJSON(t, client.policy)
			if tc.removed {
				want = asJSON(t, accountRules(namedRule(&kept)))
			}

			err := store.RemovePolicy("shared")
			if tc.removed && err != nil {
				t.Errorf("RemovePolicy error = %v", err)
			}
			if !tc.removed && (!errors.Is(err, common.ErrInvalidArgument) || !strings.Contains(err.Error(), `outside the container of this store`) || !strings.Contains(err.Error(), `"shared"`)) {
				t.Errorf("RemovePolicy error = %v, want one that names the rule and the reason", err)
			}
			if now := asJSON(t, client.policy); now != want {
				t.Errorf("management policy = %s, want %s", now, want)
			}
		})
	}
}
