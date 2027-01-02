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

package surface

import (
	"path/filepath"
	"testing"
)

// TestRESTGuard changes the served operations and the baseline together, as a
// pull request does that also changes the OpenAPI document.
func TestRESTGuard(t *testing.T) {
	t.Parallel()
	list := Route{"GET", "/api/v1/policies"}
	add := Route{"POST", "/api/v1/policies"}
	apply := Route{"POST", "/api/v1/policies/apply"}
	get := Route{"GET", "/api/v1/objects/*key"}
	remove := Route{"DELETE", "/api/v1/policies/:id"}
	old := RESTGuard([]Route{apply, list, get, add})
	if got, want := string(old.Current), "/api/v1/objects/*key GET\n/api/v1/policies GET\n/api/v1/policies POST\n/api/v1/policies/apply POST\n"; got != want {
		t.Fatalf("the baseline is %q, want %q", got, want)
	}
	for _, tc := range []struct {
		name   string
		routes []Route
		// want is the text of the refusal. Empty means there is none.
		want string
	}{
		{"same, in another order", []Route{list, add, apply, get}, ""},
		{"path removed", []Route{list, add, get}, "/api/v1/policies/apply POST"},
		{"method removed", []Route{list, apply, get}, "/api/v1/policies POST"},
		{"method changed", []Route{list, add, get, {"PUT", apply.Path}}, "/api/v1/policies/apply POST"},
		{"path moved", []Route{list, add, get, {"POST", "/api/v2/policies/apply"}}, "/api/v1/policies/apply POST"},
		{"parameter of one segment", []Route{list, add, apply, {"GET", "/api/v1/objects/:key"}}, "/api/v1/objects/*key GET"},
		{"operation added", []Route{list, add, apply, get, remove}, ""},
	} {
		for mode, update := range map[string]bool{"check": false, "update": true} {
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				t.Parallel()
				guard := RESTGuard(tc.routes)
				root := guardTree(t, "1.0.0", RESTFile, old.Current)
				writeFile(t, filepath.Join(root, RESTFile), string(guard.Current))
				err := guard.Run(root, update)
				if tc.want != "" {
					wantErr(t, err, tc.want)
					wantErr(t, err, "of the main branch")
				} else if err != nil {
					t.Error(err)
				}
			})
		}
	}
}
