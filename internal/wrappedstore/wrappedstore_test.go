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

package wrappedstore_test

import (
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/wrappedstore"
)

type wrapper struct{ store any }

// TestOf: a registered function finds the store of a value it knows, one level
// at a time, and any other value has none.
func TestOf(t *testing.T) {
	wrappedstore.Register(func(v any) any {
		if w, ok := v.(wrapper); ok {
			return w.store
		}
		return nil
	})
	inner := wrapper{store: "store"}
	for name, tc := range map[string]struct{ value, want any }{
		"wrapper":            {inner, "store"},
		"wrapper of wrapper": {wrapper{store: inner}, inner},
		"empty wrapper":      {wrapper{}, nil},
		"no wrapper":         {"store", nil},
		"nil":                {nil, nil},
	} {
		if got := wrappedstore.Of(tc.value); got != tc.want {
			t.Errorf("%s: Of() = %v, want %v", name, got, tc.want)
		}
	}
}
