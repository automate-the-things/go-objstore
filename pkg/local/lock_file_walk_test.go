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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// keyArchive records the keys that it gets.
type keyArchive struct{ keys []string }

func (a *keyArchive) Put(key string, data io.Reader) error {
	a.keys = append(a.keys, key)
	_, err := io.Copy(io.Discard, data)
	return err
}

// A lifecycle pass takes the old object and not the old lock file beside it.
func TestLifecyclePassSkipsLockFile(t *testing.T) {
	dir := t.TempDir()
	store := sharedStore(t, dir, "parent")
	require.NoError(t, store.Put(sharedKey, strings.NewReader("parent")))
	lock := filepath.Join(dir, "dir", lockName("other"))
	require.NoError(t, os.WriteFile(lock, nil, 0600))
	old := time.Now().Add(-48 * time.Hour)
	require.NoError(t, os.Chtimes(lock, old, old))
	require.NoError(t, os.Chtimes(filepath.Join(dir, "dir", "shared"), old, old))

	archive := &keyArchive{}
	manager := NewLifecycleManager()
	require.NoError(t, manager.AddPolicy(common.LifecyclePolicy{
		ID: "old", Retention: time.Hour, Action: "archive", Destination: archive,
	}))
	manager.Process(store)
	require.Equal(t, []string{sharedKey}, archive.keys)
	require.FileExists(t, lock)
}
