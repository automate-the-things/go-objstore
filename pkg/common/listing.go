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

package common

// KeyTokenLister is an optional capability of a Storage whose page tokens are
// entries of the listing. An entry is a key or a common prefix. Find it by type
// assertion: a Storage without it, or one that answers false, promises only
// that ListOptions.ContinueFrom takes the NextToken of an earlier page.
type KeyTokenLister interface {
	// KeyTokens reports whether ListWithOptions keeps these promises:
	//
	//   - Entries come in the byte order of their UTF-8 names, keys and common
	//     prefixes together.
	//   - ListResult.NextToken is the last entry of a page that another page
	//     follows.
	//   - ListOptions.ContinueFrom may be any string, an entry or not. The page
	//     starts at the first entry strictly greater than it, and past every key
	//     below it when it is a common prefix of the listing.
	KeyTokens() bool
}
