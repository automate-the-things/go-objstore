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

package server

import (
	"errors"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestKeyRef: a server with a backend name puts it in front of every key, and a
// server without one takes plain keys only.
func TestKeyRef(t *testing.T) {
	for _, tt := range []struct {
		name, backend, key, want string
		refused                  bool
	}{
		{name: "plain key", key: "a/b", want: "a/b"},
		{name: "empty prefix", key: "", want: ""},
		{name: "colon", key: "main:a/b", refused: true},
		{name: "leading colon", key: ":a/b", refused: true},
		{name: "colon after a slash", key: "a/b:c", refused: true},
		{name: "backend name, plain key", backend: "main", key: "a/b", want: "main:a/b"},
		{name: "backend name, colon", backend: "main", key: "other:a/b", want: "main:other:a/b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := KeyRef(tt.backend, tt.key)
			if errors.Is(err, common.ErrInvalidArgument) != tt.refused || (err != nil) != tt.refused {
				t.Fatalf("KeyRef error = %v, refused want %v", err, tt.refused)
			}
			if got != tt.want {
				t.Errorf("KeyRef = %q, want %q", got, tt.want)
			}
		})
	}
}
