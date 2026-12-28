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

package listpage

import (
	"fmt"
	"reflect"
	"testing"
)

func TestPage(t *testing.T) {
	// "." sorts before "/", and "0" after it.
	keys := []string{"a", "a.txt", "a/b", "a/c/d", "a0", "b/x", "b/y", "c", "\u00e9"}

	tests := []struct {
		name      string
		keys      []string
		prefix    string
		delimiter string
		token     string
		limit     int
		want      Result
	}{
		{name: "no keys", keys: nil, limit: 5},
		{name: "no match", keys: keys, prefix: "zz", limit: 5},
		{name: "all keys", keys: keys, limit: 50, want: Result{Keys: keys}},
		{name: "limit equal to the entries is not truncated", keys: keys, limit: len(keys), want: Result{Keys: keys}},
		{
			name: "first page", keys: keys, limit: 2,
			want: Result{Keys: []string{"a", "a.txt"}, NextToken: "a.txt", Truncated: true},
		},
		{
			name: "resumes after the token", keys: keys, token: "a.txt", limit: 2,
			want: Result{Keys: []string{"a/b", "a/c/d"}, NextToken: "a/c/d", Truncated: true},
		},
		{
			name: "token whose key is gone", keys: keys, token: "a/bb", limit: 2,
			want: Result{Keys: []string{"a/c/d", "a0"}, NextToken: "a0", Truncated: true},
		},
		{name: "token after the last key", keys: keys, token: "\u00ea", limit: 2},
		{
			name: "token before the prefix", keys: keys, prefix: "b/", token: "a", limit: 5,
			want: Result{Keys: []string{"b/x", "b/y"}},
		},
		{name: "token after the prefix", keys: keys, prefix: "a", token: "b", limit: 5},
		{
			name: "prefix in the middle of a component", keys: keys, prefix: "a/c", limit: 5,
			want: Result{Keys: []string{"a/c/d"}},
		},
		{
			name: "delimiter", keys: keys, delimiter: "/", limit: 50,
			want: Result{Keys: []string{"a", "a.txt", "a0", "c", "\u00e9"}, CommonPrefixes: []string{"a/", "b/"}},
		},
		{
			name: "delimiter after the prefix", keys: keys, prefix: "a/", delimiter: "/", limit: 50,
			want: Result{Keys: []string{"a/b"}, CommonPrefixes: []string{"a/c/"}},
		},
		{
			name: "a common prefix counts and can be the token", keys: keys, delimiter: "/", limit: 3,
			want: Result{Keys: []string{"a", "a.txt"}, CommonPrefixes: []string{"a/"}, NextToken: "a/", Truncated: true},
		},
		{
			name: "a token that is a common prefix skips all of it", keys: keys, delimiter: "/", token: "a/", limit: 2,
			want: Result{Keys: []string{"a0"}, CommonPrefixes: []string{"b/"}, NextToken: "b/", Truncated: true},
		},
		{
			name: "a token inside a common prefix does not repeat it", keys: keys, delimiter: "/", token: "a/b", limit: 1,
			want: Result{Keys: []string{"a0"}, NextToken: "a0", Truncated: true},
		},
		{
			name: "only the keys of the last prefix remain", keys: []string{"a/1", "a/2", "a/3"}, delimiter: "/", limit: 1,
			want: Result{CommonPrefixes: []string{"a/"}},
		},
		{
			name: "delimiter of two characters", keys: []string{"a--b", "a--c", "a.b"}, delimiter: "--", limit: 1,
			want: Result{CommonPrefixes: []string{"a--"}, NextToken: "a--", Truncated: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Page(tt.keys, tt.prefix, tt.delimiter, tt.token, tt.limit)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Page() = %+v, want %+v", got, tt.want)
			}
		})
	}

	t.Run("default limit", func(t *testing.T) {
		many := make([]string, DefaultLimit+1)
		for i := range many {
			many[i] = fmt.Sprintf("k%05d", i)
		}
		for _, limit := range []int{0, -1} {
			got := Page(many, "", "", "", limit)
			if len(got.Keys) != DefaultLimit || !got.Truncated || got.NextToken != many[DefaultLimit-1] {
				t.Errorf("limit %d: %d keys, truncated %v, token %q", limit, len(got.Keys), got.Truncated, got.NextToken)
			}
		}
	})

	// Every page size walks the same entries, once each and in order.
	t.Run("page sizes agree", func(t *testing.T) {
		want := []string{"a", "a.txt", "a/", "a0", "b/", "c", "\u00e9"}
		for limit := 1; limit <= len(want)+1; limit++ {
			var got []string
			token := ""
			for range len(want) + 1 {
				page := Page(keys, "", "/", token, limit)
				entries := append(append([]string{}, page.Keys...), page.CommonPrefixes...)
				if len(entries) > limit {
					t.Fatalf("limit %d: page of %d entries", limit, len(entries))
				}
				for _, e := range entries {
					if e <= token {
						t.Errorf("limit %d: entry %q is not after token %q", limit, e, token)
					}
				}
				got = append(got, entries...)
				if !page.Truncated {
					break
				}
				token = page.NextToken
			}
			seen := map[string]int{}
			for _, e := range got {
				seen[e]++
			}
			for _, e := range want {
				if seen[e] != 1 {
					t.Errorf("limit %d: entry %q returned %d times", limit, e, seen[e])
				}
			}
			if len(got) != len(want) {
				t.Errorf("limit %d: entries %q, want %q", limit, got, want)
			}
		}
	})
}
