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

// Package metamerge lets a storage backend offer an update of object metadata that
// depends on the stored metadata, as one operation of the backend. A backend
// registers it for its type, and the encrypted storage of pkg/common asks for it.
// The two meet here so that neither has to export it.
//
// The package does not import pkg/common, which imports this one. The type of the
// metadata is therefore a parameter.
package metamerge

import (
	"context"
	"reflect"
	"sync"
)

// Update replaces the metadata of the object under key with what merge returns
// for the stored metadata. The read and the write use one configuration of the
// backend, and an object that is replaced between them fails the update.
type Update[M any] func(ctx context.Context, key string, merge func(stored *M) *M) error

// updates has a func(S) Update[M] for the type S of each registered backend.
var updates sync.Map

// Register sets the operation of the backends of type S. bind returns it for one
// of them.
func Register[S, M any](bind func(store S) Update[M]) {
	updates.Store(reflect.TypeFor[S](), func(store any) any {
		s, ok := store.(S)
		if !ok {
			// Without a type, so that For does not take it for an Update.
			return nil
		}
		return bind(s)
	})
}

// For returns the operation of store, and false when its type has none for M. A
// type that embeds a registered one is another type, which may update in its own
// way, so it has none.
func For[M any](store any) (Update[M], bool) {
	entry, ok := updates.Load(reflect.TypeOf(store))
	if !ok {
		return nil, false
	}
	bind, ok := entry.(func(any) any)
	if !ok {
		return nil, false
	}
	update, ok := bind(store).(Update[M])
	return update, ok
}
