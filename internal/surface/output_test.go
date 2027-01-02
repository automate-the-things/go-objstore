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

// TestOutputGuard changes the output of a command and its fixture together, as
// a pull request does that writes the fixtures again.
func TestOutputGuard(t *testing.T) {
	t.Parallel()
	const (
		list  = `{"count": 2, "objects": [{"key": "a", "size": 1}, {"key": "b", "size": 2}]}` + "\n"
		table = "+--+\n| Key: a |\n| Size: 1 |\n+--+\n"
	)
	for _, tc := range []struct {
		name, file, old, current string
		// want is the text of the refusal under the freeze. Empty means the
		// change is an addition.
		want string
	}{
		{"field removed", "o.json", list, `{"objects": [{"key": "a", "size": 1}, {"key": "b", "size": 2}]}`, "$.count = 2"},
		{"field of an element removed", "o.json", list, `{"count": 2, "objects": [{"key": "a", "size": 1}, {"key": "b"}]}`, "$.objects[1].size = 2"},
		{"field renamed", "o.json", `{"count": 2}`, `{"total": 2}`, "$.count = 2"},
		{"value changed", "o.json", `{"days": "30 days"}`, `{"days": "720h"}`, `$.days = "720h"`},
		{"type changed", "o.json", `{"count": 2}`, `{"count": "2"}`, `$.count = "2"`},
		{"value now an object", "o.json", `{"count": 2}`, `{"count": {"all": 2}}`, `$.count = {"all":2}`},
		{"object now a list", "o.json", `{"count": 2}`, `[{"count": 2}]`, `$ = [{"count":2}]`},
		{"element removed", "o.json", `[1, 2]`, `[1]`, "$ = [1]"},
		{"field added", "o.json", list, `{"count": 2, "next": "c", "objects": [{"key": "a", "size": 1, "etag": "e"}, {"key": "b", "size": 2}]}`, ""},
		{"other spaces and order", "o.json", `{"a": 1, "b": null}`, `{"b":null,"a":1}`, ""},
		{"line removed", "o.table", table, "+--+\n| Key: a |\n+--+\n", "| Size: 1 |"},
		{"line changed", "o.table", table, "+--+\n| Key: a |\n| Bytes: 1 |\n+--+\n", "| Size: 1 |"},
		{"second border removed", "o.table", table, "+--+\n| Key: a |\n| Size: 1 |\n", "+--+"},
		{"lines exchanged", "o.table", table, "+--+\n| Size: 1 |\n| Key: a |\n+--+\n", "the order of the lines"},
		{"line added", "o.table", table, "+--+\n| Key: a |\n| ETag: e |\n| Size: 1 |\n+--+\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			guard, err := OutputGuard("output", tc.file, []byte(tc.current))
			if err != nil {
				t.Fatal(err)
			}
			for mode, update := range map[string]bool{"check": false, "update": true} {
				root := guardTree(t, "1.0.0", tc.file, []byte(tc.old))
				writeFile(t, filepath.Join(root, tc.file), tc.current)
				err := guard.Run(root, update)
				if tc.want != "" {
					wantErr(t, err, tc.want)
					wantErr(t, err, "of the main branch")
				} else if err != nil {
					t.Errorf("%s: %v", mode, err)
				}
			}
			// A change that is not recorded fails before the freeze too.
			root := guardTree(t, "0.9.0-alpha", tc.file, []byte(tc.old))
			guard.Record = "write it"
			wantErr(t, guard.Run(root, false), "run `write it`")
			if err := guard.Run(root, true); err != nil {
				t.Error(err)
			}
			if err := guard.Run(root, false); err != nil {
				t.Errorf("after the update: %v", err)
			}
		})
	}

	for _, text := range []string{"", "{", "{} {}"} {
		if _, err := OutputGuard("output", "o.json", []byte(text)); err == nil {
			t.Errorf("the output %q: no error", text)
		}
	}
	guard, err := OutputGuard("output", "o.json", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	wantErr(t, guard.Run(guardTree(t, "1.0.0", "o.json", []byte("{")), true), "cannot be compared")
}
