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

// Package listpage cuts one page out of a sorted key list, for the backends
// whose store has no paged listing of its own.
package listpage

import (
	"sort"
	"strings"
)

// DefaultLimit is the page size used when the caller gives none.
const DefaultLimit = 1000

// Result is one page of a listing.
type Result struct {
	// Keys are the keys on the page that no common prefix stands for.
	Keys []string

	// CommonPrefixes are the prefixes on the page, each ending in the
	// delimiter and each standing for every key below it.
	CommonPrefixes []string

	// NextToken is the last entry of the page, a key or a common prefix. It
	// is empty on the last page.
	NextToken string

	// Truncated reports whether entries follow this page.
	Truncated bool
}

// Page returns the page of keys that follows token. keys must be sorted in
// byte order.
//
// An entry is a key that starts with prefix or, when delimiter is not empty
// and occurs in the key after prefix, the common prefix that ends at its first
// occurrence. Entries are in byte order, and keys and common prefixes count
// together against limit. A limit of zero or less means DefaultLimit.
//
// The page starts at the first entry strictly greater than token, so a token
// still works after its key is deleted, and a token that is a common prefix
// skips every key below it.
func Page(keys []string, prefix, delimiter, token string, limit int) Result {
	if limit <= 0 {
		limit = DefaultLimit
	}

	var page Result
	last := ""
	i := sort.Search(len(keys), func(n int) bool {
		return keys[n] >= prefix && (token == "" || keys[n] > token)
	})
	for i < len(keys) && strings.HasPrefix(keys[i], prefix) {
		entry, isPrefix := entryOf(keys[i], prefix, delimiter)

		next := i + 1
		if isPrefix {
			// All keys below a common prefix are adjacent: step over them.
			next += sort.Search(len(keys)-next, func(n int) bool {
				return !strings.HasPrefix(keys[next+n], entry)
			})
		}
		i = next

		// A common prefix can sort at or before a token that one of its keys
		// follows: an earlier page returned it.
		if token != "" && entry <= token {
			continue
		}
		if len(page.Keys)+len(page.CommonPrefixes) == limit {
			page.Truncated = true
			page.NextToken = last
			return page
		}
		if isPrefix {
			page.CommonPrefixes = append(page.CommonPrefixes, entry)
		} else {
			page.Keys = append(page.Keys, entry)
		}
		last = entry
	}
	return page
}

// entryOf returns the entry that stands for key in a listing, and whether it
// is a common prefix.
func entryOf(key, prefix, delimiter string) (string, bool) {
	if delimiter == "" {
		return key, false
	}
	idx := strings.Index(key[len(prefix):], delimiter)
	if idx < 0 {
		return key, false
	}
	return key[:len(prefix)+idx+len(delimiter)], true
}
