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

package local_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// removingContext calls remove when a listing that has read the directory asks
// it for the first time whether it is over.
type removingContext struct {
	context.Context
	remove func()
}

func (c *removingContext) Err() error {
	if c.remove != nil {
		c.remove()
		c.remove = nil
	}
	return c.Context.Err()
}

// TestListRemovedObjects checks that objects removed during a listing leave no
// gap in its page, and that the token is an entry of the page.
func TestListRemovedObjects(t *testing.T) {
	tests := []struct {
		name      string
		delimiter string
		limit     int
		remove    string
		pages     []string
	}{
		{name: "end of the page", limit: 3, remove: "b c/1", pages: []string{"a c/2 d", "e"}},
		{name: "start of the page", limit: 2, remove: "a", pages: []string{"b c/1", "c/2 d", "e"}},
		{name: "more than a page", limit: 2, remove: "a b c/1 c/2", pages: []string{"d e"}},
		{name: "the rest", limit: 2, remove: "b c/1 c/2 d e", pages: []string{"a"}},
		{name: "before a common prefix", delimiter: "/", limit: 2, remove: "b", pages: []string{"a c/", "d e"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := local.New()
			if err := store.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"a", "b", "c/1", "c/2", "d", "e"} {
				if err := store.Put(key, strings.NewReader(key)); err != nil {
					t.Fatal(err)
				}
			}
			ctx := &removingContext{Context: t.Context(), remove: func() {
				for key := range strings.FieldsSeq(tt.remove) {
					if err := store.Delete(key); err != nil {
						t.Errorf("Delete: %v", err)
					}
				}
			}}
			opts := &common.ListOptions{Delimiter: tt.delimiter, MaxResults: tt.limit}
			for i, want := range tt.pages {
				page, err := store.ListWithOptions(ctx, opts)
				if err != nil {
					t.Fatal(err)
				}
				entries := slices.Clone(page.CommonPrefixes)
				for _, object := range page.Objects {
					entries = append(entries, object.Key)
				}
				slices.Sort(entries)
				if got := strings.Join(entries, " "); got != want {
					t.Fatalf("page %d = %q, want %q", i, got, want)
				}
				token := ""
				if i < len(tt.pages)-1 {
					token = entries[len(entries)-1]
				}
				if page.NextToken != token || page.Truncated != (token != "") {
					t.Fatalf("page %d: token %q, truncated %t, want token %q", i, page.NextToken, page.Truncated, token)
				}
				opts.ContinueFrom = page.NextToken
			}
		})
	}
}
