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

package metamerge

import (
	"context"
	"reflect"
	"testing"
)

type (
	metadata struct{ value string }
	store    struct{ stored metadata }
	wrapper  struct{ *store }
)

func init() {
	Register(func(s *store) Update[metadata] {
		return func(_ context.Context, _ string, merge func(*metadata) *metadata) error {
			s.stored = *merge(&s.stored)
			return nil
		}
	})
}

// The operation works on the store that was asked for.
func TestFor_RegisteredType(t *testing.T) {
	one, two := &store{metadata{"one"}}, &store{metadata{"two"}}
	update, ok := For[metadata](one)
	if !ok {
		t.Fatal("no operation for a registered type")
	}
	err := update(context.Background(), "k", func(m *metadata) *metadata { return &metadata{m.value + " merged"} })
	if err != nil || one.stored.value != "one merged" || two.stored.value != "two" {
		t.Errorf("err = %v, stores = %q and %q, want only the first merged", err, one.stored.value, two.stored.value)
	}
}

// Another type has no operation, one that embeds a registered type included.
func TestFor_OtherTypes(t *testing.T) {
	for name, s := range map[string]any{"value": store{}, "embedding": wrapper{&store{}}, "nil": nil} {
		if _, ok := For[metadata](s); ok {
			t.Errorf("%s: got an operation", name)
		}
	}
	if _, ok := For[string](&store{}); ok {
		t.Error("got an operation for another type of metadata")
	}
}

// An entry that is stored under the wrong type gives no operation, and no panic.
func TestFor_EntryOfAnotherType(t *testing.T) {
	type misfiled struct{}
	entry, ok := updates.Load(reflect.TypeFor[*store]())
	if !ok {
		t.Fatal("no entry for a registered type")
	}
	for name, e := range map[string]any{"another store": entry, "not a function": "entry"} {
		updates.Store(reflect.TypeFor[misfiled](), e)
		if update, ok := For[metadata](misfiled{}); ok || update != nil {
			t.Errorf("%s: got an operation", name)
		}
	}
	updates.Delete(reflect.TypeFor[misfiled]())
}
