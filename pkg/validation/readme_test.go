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

package validation

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyCharacters matches a key that has only characters the server allows.
var keyCharacters = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

// checkKey refuses a key that the server could read as another key.
func checkKey(key string) error {
	if !keyCharacters.MatchString(key) {
		return fmt.Errorf("key %q is empty or has a character that is not allowed", key)
	}
	for _, component := range strings.Split(key, "/") {
		if component == "" || component == "." || component == ".." {
			return fmt.Errorf("key %q has the path component %q", key, component)
		}
	}
	return nil
}

// TestReadmeCheckKey_IsThisCode keeps the example in the guide and the function
// tested here the same.
func TestReadmeCheckKey_IsThisCode(t *testing.T) {
	source, err := os.ReadFile("readme_test.go")
	require.NoError(t, err)
	_, code, found := strings.Cut(string(source), "\nfunc checkKey(")
	require.True(t, found)
	code, _, found = strings.Cut(code, "\n}\n")
	require.True(t, found)

	guide, err := os.ReadFile("../../api/sdks/go/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "\nfunc checkKey("+strings.ReplaceAll(code, "\t", "    ")+"\n}\n")
	assert.Contains(t, string(guide), "\nvar keyCharacters = regexp.MustCompile(`"+keyCharacters.String()+"`)\n")
}

func TestReadmeCheckKey_RefusesKeysTheServerReadsDifferently(t *testing.T) {
	for _, key := range []string{
		"default:report", "a:b", ":a", "a b", "a\\b", "a%2Fb", "caf\u00e9", "a\n", "a\x00b",
		"", ".", "..", "a/../b", "a/./b", "a//b", "/a", "a/b/",
	} {
		assert.Error(t, checkKey(key), "key %q", key)
	}
	// The server takes this one as a backend and a key.
	assert.NoError(t, ValidateKeyReference("default:report"))
}

func TestReadmeCheckKey_AcceptsKeysOfTheServer(t *testing.T) {
	for _, key := range []string{"report", "a/b.txt", "a-b_c.D9", "a..b", ".hidden/x"} {
		assert.NoError(t, checkKey(key), "key %q", key)
		assert.NoError(t, ValidateKey(key), "key %q", key)
	}
	// Every ASCII character: allowed by the example exactly when the server allows it.
	for c := range rune(128) {
		key := "a" + string(c) + "b"
		assert.Equal(t, ValidateKey(key) == nil, checkKey(key) == nil, "key %q", key)
	}
}
