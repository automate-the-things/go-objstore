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

package replication

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A list of policies that is damaged but still valid JSON, or that holds a
// damaged id, is not taken for a list without the policies it has lost. Nobody
// gets events or acknowledges one, and the log is not rotated.
func TestDamagedPolicies(t *testing.T) {
	for _, damaged := range []string{"null", "null\n", `["q",null]`, "[\"q\xff\"]", `{"q":true}`, `"q"`, ""} {
		t.Run(damaged, func(t *testing.T) {
			cl, path := openLogWith(t, lineA+"\n", 1)
			require.NoError(t, os.WriteFile(path+".policy", []byte(damaged), 0o600))

			_, err := cl.GetUnprocessed("p")
			require.ErrorContains(t, err, path+".policy")
			require.ErrorContains(t, cl.MarkProcessed("a", "p"), path+".policy")
			assertContent(t, path, lineA+"\n")
			assertContent(t, path+".policy", damaged)
			assert.Empty(t, backupsOf(t, path))
		})
	}
}

// A policy is registered only when its name in the list is durable. When the
// directory cannot be synced after the rename, each further try fails too, in
// this change log and in another one, until the sync works. From then on the
// change log does not sync the directory again for the same list.
func TestPolicyRegistrationDurable(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	other := openLog(t, path, 1<<20)
	failed := errors.New("sync failed")
	result, synced := failed, 0
	setSyncDir(t, func(dir string) error {
		synced++
		assert.Equal(t, filepath.Dir(cl.filePath), dir)
		assertContent(t, path+".policy", `["p"]`+"\n")
		return result
	})

	for _, try := range []*JSONLChangeLog{cl, cl, other} {
		_, err := try.GetUnprocessed("p")
		require.ErrorIs(t, err, failed)
	}
	require.ErrorIs(t, cl.MarkProcessed("a", "p"), failed)
	assertContent(t, path, lineA+"\n")

	result = nil
	for _, try := range []*JSONLChangeLog{cl, other} {
		synced = 0
		assert.Equal(t, []string{"a"}, pendingKeys(t, try, "p"))
		assert.Equal(t, []string{"a"}, pendingKeys(t, try, "p"))
		assert.Equal(t, 1, synced)
	}
}
