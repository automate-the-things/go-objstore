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

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// The metadata file of a body that cannot be looked up is still readable. The
// error of the lookup is returned and not that metadata.
func TestGetMetadataReturnsLookupError(t *testing.T) {
	const key = "reports/a"
	for name, target := range map[string]string{
		"link to itself":        "a",
		"link out of the store": filepath.Join("..", "..", "outside"),
	} {
		t.Run(name, func(t *testing.T) {
			store, _ := newRecordedStore(t)
			require.NoError(t, store.Put(key, strings.NewReader(oldContent)))
			body := filepath.Join(store.path, "reports", "a")
			require.NoError(t, os.Remove(body))
			if err := os.Symlink(target, body); err != nil {
				t.Skipf("no symbolic links here: %v", err)
			}
			_, lookupErr := store.Get(key)
			require.Error(t, lookupErr)

			metadata, err := store.GetMetadata(t.Context(), key)
			require.Error(t, err)
			require.NotErrorIs(t, err, common.ErrMetadataNotFound)
			assert.Nil(t, metadata)
		})
	}
}
