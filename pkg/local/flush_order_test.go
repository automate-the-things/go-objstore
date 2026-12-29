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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The rename of a body is flushed before the stored metadata changes, by the write
// itself and by the next one that finishes it. A power loss can otherwise keep only
// the second rename, which leaves the old body with the new at-rest key ID.
func TestBodyIsDurableBeforeItsMetadata(t *testing.T) {
	const key = "reports/a"
	eachWrite(t, func(t *testing.T, write func(*Local, string, string) error) {
		store, changes := newRecordedStore(t)
		body := filepath.Join(store.path, "reports", "a")
		require.NoError(t, store.Put(key, strings.NewReader(oldContent)))
		oldSidecar, err := os.ReadFile(body + metadataSuffix)
		require.NoError(t, err)

		// unsettled reports the state between the two renames.
		unsettled := func() bool {
			stored, err := os.ReadFile(body)
			assert.NoError(t, err)
			sidecar, err := os.ReadFile(body + metadataSuffix)
			assert.NoError(t, err)
			return string(stored) == newContent && string(sidecar) == string(oldSidecar)
		}
		setFlushObject(t, func(root *os.Root, dir string) error {
			if unsettled() {
				return errBroken
			}
			return syncDir(root, dir)
		})
		require.ErrorIs(t, write(store, key, newContent), errBroken)
		require.True(t, unsettled())
		assert.Equal(t, []string{"put " + key, "put " + key}, recordedChanges(changes))
		requireContent(t, store, key, newContent)
		metadata, err := store.GetMetadata(t.Context(), key)
		require.NoError(t, err)
		assert.Equal(t, int64(len(newContent)), metadata.Size)

		require.ErrorIs(t, write(store, key, "a third content"), errBroken)
		require.True(t, unsettled())

		setFlushObject(t, syncDir)
		require.NoError(t, write(store, key, "a third content"))
		requireContent(t, store, key, "a third content")
	})
}
