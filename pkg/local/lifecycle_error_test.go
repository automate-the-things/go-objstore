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
	"bytes"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// brokenArchive is an archive that takes no object.
type brokenArchive struct{ err error }

func (a brokenArchive) Put(string, io.Reader) error { return a.err }

// captureErrors collects what is logged at error level during the test.
func captureErrors(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	return &buf
}

// expiredPass stores two objects with metadata and applies policy to them
// after broken made the store fail.
func expiredPass(t *testing.T, policy common.LifecyclePolicy, broken error) (*Local, string) {
	t.Helper()
	store, changes := newRecordedStore(t)
	for _, key := range []string{"logs/a", "logs/b"} {
		metadata := &common.Metadata{Custom: map[string]string{"owner": "x"}}
		require.NoError(t, store.PutWithMetadata(t.Context(), key, strings.NewReader(oldContent), metadata))
	}
	manager := NewLifecycleManager()
	policy.ID = "expire"
	policy.Prefix = "logs/"
	policy.Retention = -1 // every object is expired
	require.NoError(t, manager.AddPolicy(policy))
	logged := captureErrors(t)
	changes.err = broken
	manager.Process(store)
	return store, logged.String()
}

// requireLogged checks for one line for each object, with its key.
func requireLogged(t *testing.T, logged string) {
	t.Helper()
	assert.Equal(t, 2, strings.Count(logged, "level=ERROR"), logged)
	for _, key := range []string{"logs/a", "logs/b"} {
		assert.Contains(t, logged, "key="+key+" policy=expire")
	}
	assert.Contains(t, logged, errBroken.Error())
}

// A delete that was made and not recorded is reported, and the pass goes on.
func TestLifecyclePassReportsDeleteError(t *testing.T) {
	for name, refusal := range map[string]error{
		"other error": errBroken,
		// The change log of an application can answer with any error.
		"key not found": fmt.Errorf("%w: %w", common.ErrKeyNotFound, errBroken),
	} {
		t.Run(name, func(t *testing.T) {
			store, logged := expiredPass(t, common.LifecyclePolicy{Action: actionDelete}, refusal)
			requireLogged(t, logged)
			keys, err := store.List("logs/")
			require.NoError(t, err)
			assert.Empty(t, keys)
		})
	}
}

// A delete that was made is a failed action when the change log refuses it,
// with and without an error of the flush, and a missing object is none.
func TestDeleteWithoutRecordIsFailedAction(t *testing.T) {
	for name, flushErr := range map[string]error{"record": nil, "record and flush": errBroken} {
		t.Run(name, func(t *testing.T) {
			store, changes := newRecordedStore(t)
			require.NoError(t, store.Put("logs/a", strings.NewReader(oldContent)))
			changes.err = fmt.Errorf("change log: %w", common.ErrKeyNotFound)
			if flushErr != nil {
				setFlushObject(t, func(*os.Root, string) error { return flushErr })
			}

			err := store.Delete("logs/a")
			require.ErrorIs(t, err, common.ErrKeyNotFound)
			if flushErr != nil {
				require.ErrorIs(t, err, flushErr)
			}
			assert.True(t, lifecycle.Failed(err), "%v", err)
		})
	}

	store, _ := newRecordedStore(t)
	assert.False(t, lifecycle.Failed(store.Delete("logs/a")))
}

// An archive that takes no object is reported once for each object, and not
// for the metadata beside it.
func TestLifecyclePassReportsArchiveError(t *testing.T) {
	for name, refusal := range map[string]error{
		"other error": errBroken,
		// The destination has no such key; the source is there.
		"key not found": fmt.Errorf("%w: %w", common.ErrKeyNotFound, errBroken),
	} {
		t.Run(name, func(t *testing.T) {
			policy := common.LifecyclePolicy{Action: actionArchive, Destination: brokenArchive{refusal}}
			store, logged := expiredPass(t, policy, nil)
			requireLogged(t, logged)
			keys, err := store.List("logs/")
			require.NoError(t, err)
			assert.Len(t, keys, 2)
		})
	}
}

// An archive policy without a destination is reported once for each object.
func TestLifecyclePassReportsMissingArchiveDestination(t *testing.T) {
	store, logged := expiredPass(t, common.LifecyclePolicy{Action: actionArchive}, nil)
	assert.Equal(t, 2, strings.Count(logged, "level=ERROR"), logged)
	assert.Equal(t, 2, strings.Count(logged, common.ErrArchiveDestinationNil.Error()), logged)
	keys, err := store.List("logs/")
	require.NoError(t, err)
	assert.Len(t, keys, 2)
}

// A pass without a failure logs no error.
func TestLifecyclePassWithoutErrorIsQuiet(t *testing.T) {
	_, logged := expiredPass(t, common.LifecyclePolicy{Action: actionDelete}, nil)
	assert.Empty(t, logged)
}
