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

package providerrule

import "testing"

type policy struct{ marked bool }

// TestMark: a policy type without a registered mark panics, since a mark that
// is lost lets a pass delete. Once registered, a copy keeps the mark.
func TestMark(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Mark did not panic without a registered mark")
			}
		}()
		Mark(&policy{})
	}()

	RegisterMark(func(p *policy) { p.marked = true }, func(p *policy) bool { return p.marked })
	var plain, only policy
	Mark(&only)
	copied := only
	if Marked(&plain) || !Marked(&copied) {
		t.Errorf("Marked = %v and %v, want false and true", Marked(&plain), Marked(&copied))
	}
}

// TestOf: the first function that knows a value gives its reader, and a value
// none of them knows has none.
func TestOf(t *testing.T) {
	Register(func(any) Reader[policy] { return nil })
	Register(func(v any) Reader[policy] {
		id, ok := v.(string)
		if !ok {
			return nil
		}
		return func() ([]policy, []string, error) { return nil, []string{id}, nil }
	})
	if Of[policy](1) != nil {
		t.Error("Of(1) is a reader, want none")
	}
	read := Of[policy]("rule")
	if read == nil {
		t.Fatal(`Of("rule") = nil, want a reader`)
	}
	if _, ids, err := read(); err != nil || len(ids) != 1 || ids[0] != "rule" {
		t.Errorf("read = %q, %v, want rule", ids, err)
	}
}
