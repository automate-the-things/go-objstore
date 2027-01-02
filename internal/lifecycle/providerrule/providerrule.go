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

// Package providerrule tells a lifecycle pass which rules only the storage
// provider can apply, without a public API for it.
//
// There are two ways, and the cloud stores use both. A store registers how to
// find its Reader, which names all such rules. It also marks each policy it
// returns that does not state its rule in full. The mark is part of the policy,
// so it is still there when a wrapper hides the store and Of finds no Reader.
//
// P is common.LifecyclePolicy everywhere. It is a type parameter because
// pkg/common imports this package.
package providerrule

import (
	"context"
	"sync"
	"time"
)

// Reader returns the policies of the rules in force and the IDs of the rules
// only the provider can apply, both from one read. A rule that no policy can
// stand for has an ID but no policy.
type Reader[P any] func() (policies []P, providerOnly []string, err error)

// Source is a store whose rules can be read with a context.
type Source[P any] struct {
	// Store is the value whose GetPolicies gives the policies Read does: the
	// store the rules belong to, or a wrapper that forwards the call unchanged.
	// Any other value, such as a type that embeds the store, can give others.
	Store any
	// Read returns what a Reader does. The wait for a lock and the call of the
	// provider end with ctx.
	Read func(ctx context.Context) (policies []P, providerOnly []string, err error)
}

// ReadLimit bounds a read of the rules that gets no context, so that it ends
// also when nobody waits for it any more.
const ReadLimit = time.Minute

var (
	mutex sync.RWMutex
	// finders holds the functions of Register and RegisterSource.
	finders []any
	// marks is a marker[P]. It is set once, during initialization.
	marks any
)

// Register adds a function that returns the reader of a value, or nil for a
// value it does not know. Packages call it when they are initialized.
func Register[P any](find func(v any) Reader[P]) {
	mutex.Lock()
	defer mutex.Unlock()
	finders = append(finders, find)
}

// Of returns the reader of v, and nil when no registered function knows v.
func Of[P any](v any) Reader[P] {
	mutex.RLock()
	defer mutex.RUnlock()
	for _, finder := range finders {
		if find, ok := finder.(func(any) Reader[P]); ok {
			if read := find(v); read != nil {
				return read
			}
		}
	}
	return nil
}

// RegisterSource adds a function that returns the source of a value, or nil for
// a value it does not know. Packages call it when they are initialized.
func RegisterSource[P any](find func(v any) *Source[P]) {
	mutex.Lock()
	defer mutex.Unlock()
	finders = append(finders, find)
}

// SourceOf returns the source of v, and nil when no registered function knows v.
func SourceOf[P any](v any) *Source[P] {
	mutex.RLock()
	defer mutex.RUnlock()
	for _, finder := range finders {
		if find, ok := finder.(func(any) *Source[P]); ok {
			if source := find(v); source != nil {
				return source
			}
		}
	}
	return nil
}

// marker sets and reads the mark of a policy.
type marker[P any] struct {
	set    func(policy *P)
	marked func(policy *P) bool
}

// RegisterMark says how a policy keeps the mark. The package that defines P
// calls it when it is initialized.
func RegisterMark[P any](set func(policy *P), marked func(policy *P) bool) {
	mutex.Lock()
	defer mutex.Unlock()
	marks = marker[P]{set: set, marked: marked}
}

// marksOf returns the registered marker. A P without one is a mistake in this
// module, and a policy without its mark could delete objects, so it panics.
func marksOf[P any]() marker[P] {
	mutex.RLock()
	defer mutex.RUnlock()
	m, ok := marks.(marker[P])
	if !ok {
		panic("providerrule: no mark is registered for this policy type")
	}
	return m
}

// Mark marks policy as one that does not state its rule in full.
func Mark[P any](policy *P) { marksOf[P]().set(policy) }

// Marked reports whether policy or the one it was copied from was marked.
func Marked[P any](policy *P) bool { return marksOf[P]().marked(policy) }
