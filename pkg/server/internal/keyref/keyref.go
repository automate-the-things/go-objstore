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

// Package keyref builds the facade key references of the servers.
package keyref

import (
	"fmt"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// backendSeparator ends the backend name in a facade key reference.
const backendSeparator = ":"

// Ref returns the facade key reference for a key, or a list prefix, that a
// client sent to a server which serves backend (empty = the default backend).
//
// The facade reads the text before the first colon as a backend name. A server
// with a backend name puts that name in front, so the reference always names the
// server's own backend. A server without one takes plain keys only: a key with a
// colon is refused with common.ErrInvalidArgument. The key a server authorizes
// is thus always the key the storage sees.
func Ref(backend, key string) (string, error) {
	if backend != "" {
		return backend + backendSeparator + key, nil
	}
	if strings.Contains(key, backendSeparator) {
		return "", fmt.Errorf("%w: key contains a colon", common.ErrInvalidArgument)
	}
	return key, nil
}
