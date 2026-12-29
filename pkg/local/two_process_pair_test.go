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
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	pairWriterDir = "OBJSTORE_TEST_PAIR_WRITER_DIR"
	pairKey       = "dir/pair"
	pairPuts      = 10
)

// pairStore returns a store on dir that encrypts with the first of the keys.
func pairStore(t *testing.T, dir string, keyIDs ...string) *Local {
	t.Helper()
	store := New().(*Local)
	require.NoError(t, store.Configure(map[string]string{"path": dir}, noCreds))
	t.Cleanup(store.Close)
	store.SetAtRestEncrypterFactory(keyedFactory(keyIDs...))
	return store
}

// putPair stores a body of the writer with metadata that names the same write.
func putPair(t *testing.T, store *Local, writer string, i int) error {
	t.Helper()
	metadata := &common.Metadata{Custom: map[string]string{"writer": writer, "put": fmt.Sprint(i)}}
	body := fmt.Sprintf("%s %d", writer, i)
	return store.PutWithMetadata(t.Context(), pairKey, strings.NewReader(body), metadata)
}

// TestPairWriterProcess is the second process of TestTwoProcessesKeepPair.
func TestPairWriterProcess(t *testing.T) {
	dir := os.Getenv(pairWriterDir)
	if dir == "" {
		t.Skip("runs only as the second process of another test")
	}
	store := pairStore(t, dir, "child", "parent")
	for i := range pairPuts {
		require.NoError(t, putPair(t, store, "child", i))
	}
}

// Two processes write one key at the same time. No write fails, and the body and the
// metadata that stay are of the same write.
func TestTwoProcessesKeepPair(t *testing.T) {
	dir := t.TempDir()
	store := pairStore(t, dir, "parent", "child")
	for round := range 3 {
		child := exec.Command(os.Args[0], "-test.run=^TestPairWriterProcess$") // #nosec G204 -- this test binary
		child.Env = append(os.Environ(), pairWriterDir+"="+dir)
		var output strings.Builder
		child.Stdout, child.Stderr = &output, &output
		require.NoError(t, child.Start())
		done := make(chan error, 1)
		go func() { done <- child.Wait() }()

		var putErr, childErr error
		puts := 0
		for running := true; running; { // the last writes of the child meet writes here
			if putErr == nil {
				putErr = putPair(t, store, "parent", puts)
				puts++
			}
			select {
			case childErr = <-done:
				running = false
			default:
			}
		}
		t.Logf("round %d: %d writes here during %d of the other process", round, puts, pairPuts)
		require.NoError(t, childErr, "round %d: %s", round, output.String())
		require.NoError(t, putErr, "round %d", round)

		metadata, err := store.GetMetadata(t.Context(), pairKey)
		require.NoError(t, err)
		r, err := store.Get(pairKey)
		require.NoError(t, err)
		body, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		require.Equal(t, metadata.Custom["writer"]+" "+metadata.Custom["put"], string(body), "round %d", round)
	}
}
