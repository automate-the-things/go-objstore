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

// Package listtest is the conformance suite for paged listing. Every provider
// runs it, so a caller that pages through a listing sees the same entries on
// all of them.
package listtest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// StoreFactory returns a fresh, empty Storage.
type StoreFactory func(t *testing.T) common.Storage

// maxPages stops a listing whose token never reaches the end.
const maxPages = 100

// The keys below the common prefix "d/" of the key-token cases.
const (
	prefixKey1 = "d/1"
	prefixKey2 = "d/2"
)

func fill(t *testing.T, newStore StoreFactory, keys ...string) common.Storage {
	t.Helper()
	s := newStore(t)
	for _, key := range keys {
		if err := s.Put(key, strings.NewReader("data of "+key)); err != nil {
			t.Fatalf("Put %q: %v", key, err)
		}
	}
	return s
}

func list(t *testing.T, s common.Storage, opts common.ListOptions) *common.ListResult {
	t.Helper()
	res, err := s.ListWithOptions(context.Background(), &opts)
	if err != nil {
		t.Fatalf("ListWithOptions %+v: %v", opts, err)
	}
	if n := len(res.Objects) + len(res.CommonPrefixes); opts.MaxResults > 0 && n > opts.MaxResults {
		t.Errorf("ListWithOptions %+v returned %d entries", opts, n)
	}
	if res.Truncated != (res.NextToken != "") {
		t.Errorf("ListWithOptions %+v: truncated %v with token %q", opts, res.Truncated, res.NextToken)
	}
	return res
}

func keysOf(res *common.ListResult) []string {
	keys := make([]string, 0, len(res.Objects))
	for _, obj := range res.Objects {
		keys = append(keys, obj.Key)
	}
	return keys
}

// listAll follows the tokens from opts to the last page and returns the keys
// and the common prefixes in the order they arrived. between, when not nil,
// runs after each page that another one follows.
func listAll(t *testing.T, s common.Storage, opts common.ListOptions, between func(*common.ListResult)) (keys, prefixes []string) {
	t.Helper()
	for range maxPages {
		res := list(t, s, opts)
		keys = append(keys, keysOf(res)...)
		prefixes = append(prefixes, res.CommonPrefixes...)
		if !res.Truncated {
			return keys, prefixes
		}
		if between != nil {
			between(res)
		}
		opts.ContinueFrom = res.NextToken
	}
	t.Fatalf("listing %+v did not end after %d pages", opts, maxPages)
	return nil, nil
}

func wantEntries(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// Run runs the paged listing conformance tests.
func Run(t *testing.T, newStore StoreFactory) {
	// In byte order "." is before "/" and "0" is after it, so a walk of a
	// directory tree returns these keys in another order.
	tree := []string{"a.txt", "a/b", "a/c/d", "a0", "b/x", "b/y", "c", "\u00e9"}

	t.Run("keys are in byte order on every page size", func(t *testing.T) {
		s := fill(t, newStore, "c", "b/y", "a0", "a/c/d", "\u00e9", "a/b", "a.txt", "b/x")
		for _, size := range []int{0, 1, 2, 3, len(tree)} {
			keys, prefixes := listAll(t, s, common.ListOptions{MaxResults: size}, nil)
			wantEntries(t, "keys", keys, tree)
			wantEntries(t, "common prefixes", prefixes, nil)
		}
	})

	t.Run("an object carries its metadata", func(t *testing.T) {
		s := fill(t, newStore, tree...)
		res := list(t, s, common.ListOptions{ContinueFrom: "a/b", MaxResults: 1})
		wantEntries(t, "keys", keysOf(res), []string{"a/c/d"})
		for _, obj := range res.Objects {
			if obj.Metadata == nil || obj.Metadata.Size != int64(len("data of "+obj.Key)) || obj.Metadata.ETag == "" {
				t.Errorf("metadata of %q = %+v", obj.Key, obj.Metadata)
			}
		}
	})

	t.Run("common prefixes count and are never repeated", func(t *testing.T) {
		s := fill(t, newStore, tree...)
		for _, size := range []int{0, 1, 2, 3, 6} {
			keys, prefixes := listAll(t, s, common.ListOptions{Delimiter: "/", MaxResults: size}, nil)
			wantEntries(t, "keys", keys, []string{"a.txt", "a0", "c", "\u00e9"})
			wantEntries(t, "common prefixes", prefixes, []string{"a/", "b/"})
		}
	})

	t.Run("a page of common prefixes only", func(t *testing.T) {
		s := fill(t, newStore, "p/1/x", "p/1/y", "p/2/x", "p/3/x")
		opts := common.ListOptions{Prefix: "p/", Delimiter: "/", MaxResults: 2}
		res := list(t, s, opts)
		wantEntries(t, "first page", res.CommonPrefixes, []string{"p/1/", "p/2/"})
		if len(res.Objects) != 0 || !res.Truncated {
			t.Fatalf("first page = %q, truncated %v", keysOf(res), res.Truncated)
		}

		// The token stands for the whole prefix, so the next page starts
		// after every key below it.
		opts.ContinueFrom = res.NextToken
		res = list(t, s, opts)
		wantEntries(t, "second page", res.CommonPrefixes, []string{"p/3/"})
		if len(res.Objects) != 0 || res.Truncated {
			t.Errorf("second page = %q, truncated %v", keysOf(res), res.Truncated)
		}
	})

	t.Run("the token outlives its key", func(t *testing.T) {
		for _, size := range []int{1, 2, 3} {
			s := fill(t, newStore, tree...)
			keys, _ := listAll(t, s, common.ListOptions{MaxResults: size}, func(res *common.ListResult) {
				last := res.Objects[len(res.Objects)-1].Key
				if err := s.Delete(last); err != nil {
					t.Fatalf("Delete %q: %v", last, err)
				}
			})
			wantEntries(t, "keys", keys, tree)
		}
	})

	t.Run("the token outlives its common prefix", func(t *testing.T) {
		s := fill(t, newStore, tree...)
		opts := common.ListOptions{Delimiter: "/", MaxResults: 2}
		res := list(t, s, opts)
		wantEntries(t, "common prefixes", res.CommonPrefixes, []string{"a/"})
		for _, key := range []string{"a/b", "a/c/d"} {
			if err := s.Delete(key); err != nil {
				t.Fatalf("Delete %q: %v", key, err)
			}
		}
		opts.ContinueFrom = res.NextToken
		res = list(t, s, opts)
		wantEntries(t, "keys", keysOf(res), []string{"a0"})
		wantEntries(t, "common prefixes", res.CommonPrefixes, []string{"b/"})
	})

	t.Run("a prefix limits every page", func(t *testing.T) {
		s := fill(t, newStore, tree...)
		keys, prefixes := listAll(t, s, common.ListOptions{Prefix: "a/", MaxResults: 1}, nil)
		wantEntries(t, "keys", keys, []string{"a/b", "a/c/d"})
		wantEntries(t, "common prefixes", prefixes, nil)
	})

	t.Run("an empty result", func(t *testing.T) {
		for _, s := range []common.Storage{newStore(t), fill(t, newStore, tree...)} {
			res := list(t, s, common.ListOptions{Prefix: "none", Delimiter: "/", MaxResults: 1})
			if len(res.Objects) != 0 || len(res.CommonPrefixes) != 0 || res.Truncated {
				t.Errorf("result = %+v, want none", res)
			}
		}
	})

	runKeyTokens(t, newStore)
}

// runKeyTokens checks the promises of common.KeyTokenLister on a store that
// makes them. A store that does not is left out: its token may be opaque.
func runKeyTokens(t *testing.T, newStore StoreFactory) {
	if kt, ok := newStore(t).(common.KeyTokenLister); !ok || !kt.KeyTokens() {
		return
	}

	// U+FF5E sorts before U+1F600 in UTF-8 and after it in UTF-16.
	names := []string{"b", "d/", prefixKey1, prefixKey2, "e", "z", "\u00e9", "\uff5e/x", "\U0001f600"}
	stored := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "d/" })
	entries := []string{"b", "d/", "e", "z", "\u00e9", "\uff5e/", "\U0001f600"}

	// after returns the names strictly greater than token.
	after := func(names []string, token string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name <= token })
	}

	tokens := []struct{ what, token string }{
		{"before the first entry", "a"},
		{"a control character", "\x01"},
		{"no entry", "c"},
		{"an entry with a suffix", "b\x00"},
		{"the start of an entry", "d"},
		{"a common prefix", "d/"},
		{"a key below a common prefix", prefixKey1},
		{"no key, below a common prefix", "d/1x"},
		{"after every key below a common prefix", "d/~"},
		{"the first name after a common prefix", "d0"},
		{"no entry, above 0x7f", "\u00e8"},
		{"an entry above 0x7f", "\u00e9"},
		{"part of a character", "\xc3"},
		{"a common prefix above 0x7f", "\uff5e/"},
		{"the last entry", "\U0001f600"},
		{"after the last entry", "\U0001f601"},
		{"no UTF-8, after the last entry", "\xff"},
	}

	t.Run("a page starts after any token", func(t *testing.T) {
		s := fill(t, newStore, stored...)
		for _, tt := range tokens {
			for _, size := range []int{0, 1, 2} {
				opts := common.ListOptions{ContinueFrom: tt.token, MaxResults: size}
				wantEntries(t, "entries after "+tt.what, listEntries(t, s, opts), after(stored, tt.token))

				opts.Delimiter = "/"
				wantEntries(t, "delimited entries after "+tt.what, listEntries(t, s, opts), after(entries, tt.token))
			}
		}
	})

	t.Run("a token outside the prefix", func(t *testing.T) {
		s := fill(t, newStore, stored...)
		for _, tt := range []struct {
			token string
			want  []string
		}{
			{"a", []string{prefixKey1, prefixKey2}},
			{"d", []string{prefixKey1, prefixKey2}},
			{prefixKey1, []string{prefixKey2}},
			{prefixKey2, nil},
			{"e", nil},
		} {
			opts := common.ListOptions{Prefix: "d/", Delimiter: "/", ContinueFrom: tt.token, MaxResults: 1}
			wantEntries(t, "entries after "+tt.token, listEntries(t, s, opts), tt.want)
		}
	})

	t.Run("an entry deleted between pages", func(t *testing.T) {
		s := fill(t, newStore, stored...)
		opts := common.ListOptions{Delimiter: "/", MaxResults: 1}
		for _, entry := range entries {
			res := list(t, s, opts)
			wantEntries(t, "page", entriesOf(res), []string{entry})
			for _, key := range stored {
				if key == entry || strings.HasSuffix(entry, "/") && strings.HasPrefix(key, entry) {
					if err := s.Delete(key); err != nil {
						t.Fatalf("Delete %q: %v", key, err)
					}
				}
			}
			opts.ContinueFrom = res.NextToken
		}
		if opts.ContinueFrom != "" {
			t.Errorf("token after the last page = %q", opts.ContinueFrom)
		}
	})
}

// entriesOf returns the keys and the common prefixes of a page in byte order.
func entriesOf(res *common.ListResult) []string {
	entries := append(keysOf(res), res.CommonPrefixes...)
	slices.Sort(entries)
	return entries
}

// listEntries follows the tokens from opts to the last page and returns the
// entries in the order they arrived. Each token must be the last entry of its
// page.
func listEntries(t *testing.T, s common.Storage, opts common.ListOptions) []string {
	t.Helper()
	var entries []string
	for range maxPages {
		res := list(t, s, opts)
		page := entriesOf(res)
		entries = append(entries, page...)
		if !res.Truncated {
			return entries
		}
		if len(page) == 0 || res.NextToken != page[len(page)-1] {
			t.Fatalf("token of page %q = %q, want its last entry", page, res.NextToken)
		}
		opts.ContinueFrom = res.NextToken
	}
	t.Fatalf("listing %+v did not end after %d pages", opts, maxPages)
	return nil
}
