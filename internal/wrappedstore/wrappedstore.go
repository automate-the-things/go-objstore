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

// Package wrappedstore finds the store behind the encrypted storage wrapper
// without a public API for it. Who holds that store can write plaintext to it
// or read the ciphertext, so only this module may ask.
package wrappedstore

import "sync"

var (
	mutex   sync.RWMutex
	finders []func(v any) any
)

// Register adds a function that returns the store a value wraps, or nil for a
// value it does not know. Packages call it when they are initialized.
func Register(find func(v any) any) {
	mutex.Lock()
	defer mutex.Unlock()
	finders = append(finders, find)
}

// Of returns the store that v wraps, and nil when no registered function knows
// v. The result can be a wrapper itself.
func Of(v any) any {
	mutex.RLock()
	defer mutex.RUnlock()
	for _, find := range finders {
		if store := find(v); store != nil {
			return store
		}
	}
	return nil
}
