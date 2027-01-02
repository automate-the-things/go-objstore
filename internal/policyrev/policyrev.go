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

// Package policyrev lets a lifecycle pass hold on to the revision of a policy
// without a public API for it. The packages that keep policies register how to
// find the Holder of a value, and the pass asks for it with Of.
//
// P is common.LifecyclePolicy everywhere. It is a type parameter because
// pkg/common imports this package.
package policyrev

import (
	"context"
	"sync"
	"time"
)

// Held is a policy as its holder has it.
type Held[P any] struct {
	Policy P
	// Revision names the add that wrote the policy. Another add has another
	// revision, also that of an equal policy. It is empty when the holder
	// cannot tell it.
	Revision string
}

// Holder keeps policies and can keep them as they are during a removal.
type Holder[P any] interface {
	// Held returns the policies with their revisions.
	Held(ctx context.Context) ([]Held[P], error)
	// WhileHeld calls act if every one of want is still held at its revision,
	// and reports whether it did. act gets all the policies held then, for a
	// rule that came after want was read. No policy changes until act has
	// returned, so act must not call the holder. An error means that act was
	// not called.
	WhileHeld(ctx context.Context, want []Held[P], act func(now []Held[P])) (held bool, err error)
}

var (
	mutex   sync.RWMutex
	finders []any
)

// Register adds a function that returns the holder of a value, or nil for a
// value it does not know. Packages call it when they are initialized.
func Register[P any](find func(v any) Holder[P]) {
	mutex.Lock()
	defer mutex.Unlock()
	finders = append(finders, find)
}

// Of returns the holder of v, and nil when no registered function knows v.
func Of[P any](v any) Holder[P] {
	mutex.RLock()
	defer mutex.RUnlock()
	for _, finder := range finders {
		if find, ok := finder.(func(any) Holder[P]); ok {
			if holder := find(v); holder != nil {
				return holder
			}
		}
	}
	return nil
}

// Match returns the one of held that is want at the same revision. same
// compares two policies.
func Match[P any](held []Held[P], want *Held[P], same func(a, b *P) bool) (Held[P], bool) {
	for i := range held {
		if held[i].Revision == want.Revision && same(&held[i].Policy, &want.Policy) {
			return held[i], true
		}
	}
	return Held[P]{}, false
}

// lockRetry is the time between two attempts of Poll.
const lockRetry = 2 * time.Millisecond

// Poll calls try until it succeeds or ctx ends, and then returns the cause.
// It takes a mutex that has no wait with a context.
func Poll(ctx context.Context, try func() bool) error {
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if try() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(lockRetry):
		}
	}
}
