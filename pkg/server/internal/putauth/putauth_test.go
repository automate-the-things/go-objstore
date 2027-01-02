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

package putauth

import (
	"context"
	"errors"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

func TestMayOverwrite(t *testing.T) {
	rbac := adapters.NewRBACAuthorizer(map[string][]string{
		"writer":    {adapters.ActionRead, adapters.ActionWrite},
		"overwrite": {adapters.ActionRead, adapters.ActionWrite, adapters.ActionOverwrite},
		"all":       {"*"},
	})
	role := func(name string) *adapters.Principal {
		return &adapters.Principal{ID: "u", Roles: []string{name}}
	}

	for _, tc := range []struct {
		name      string
		authz     adapters.Authorizer
		principal *adapters.Principal
		want      bool
	}{
		{"overwrite granted", rbac, role("overwrite"), true},
		{"wildcard granted", rbac, role("all"), true},
		{"noop authorizer", adapters.NewNoOpAuthorizer(), role("writer"), true},
		{"nil authorizer", nil, nil, true},
		{"write only", rbac, role("writer"), false},
		{"nil principal", rbac, nil, false},
		{"authorizer fails", failingAuthorizer{}, role("overwrite"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MayOverwrite(context.Background(), tc.authz, tc.principal, "obj-key"); got != tc.want {
				t.Errorf("MayOverwrite() = %v, want %v", got, tc.want)
			}
		})
	}
}

// failingAuthorizer cannot decide anything.
type failingAuthorizer struct{}

func (failingAuthorizer) Authorize(context.Context, *adapters.Principal, string, string) error {
	return errors.New("policy store down")
}
