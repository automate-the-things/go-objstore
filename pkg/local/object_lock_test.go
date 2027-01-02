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

package local

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Names that some file system takes for one file share a lock, also when there is
// no such file yet.
func TestEquivalentNamesShareLock(t *testing.T) {
	root := openTestRoot(t, t.TempDir())
	lockOf := func(name string) any {
		dir, err := openObjectDir(root, name)
		require.NoError(t, err)
		defer func() { _ = dir.Close() }()
		return dir.lock
	}
	for name, spellings := range map[string][2]string{
		"letter case":                  {"Report", "rEPORT"},
		"composed and decomposed":      {"caf\u00e9", "cafe\u0301"},
		"form and case":                {"CAF\u00c9", "cafe\u0301"},
		"order of the marks":           {"q\u0307\u0323", "q\u0323\u0307"},
		"Hangul":                       {"\ud55c", "\u1112\u1161\u11ab"},
		"final sigma":                  {"\u03bf\u03c3", "\u039f\u03c2"},
		"sharp s":                      {"stra\u00dfe", "STRASSE"},
		"invisible character":          {"a\u200db", "ab"},
		"composed letter with iota":    {"\u1fb3", "\u0391\u0345"},
		"singleton of the same letter": {"\u212b", "\u00e5"},
	} {
		assert.Same(t, lockOf(spellings[0]), lockOf(spellings[1]), name)
	}
}

// Names that no file system takes for one keep their own folded name.
func TestDifferentNamesFoldApart(t *testing.T) {
	names := []string{"a", "b", "a.b", "ab", "e", "caf\u00e9", "cafe", "a b", "a~1", "\u65e5", "\u672c"}
	folded := make(map[string]string, len(names))
	for _, name := range names {
		other, found := folded[foldedName(name)]
		assert.False(t, found, "%q and %q", name, other)
		folded[foldedName(name)] = name
	}
}
