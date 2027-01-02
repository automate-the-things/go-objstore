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

//go:build local

package local_test

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

const (
	recorderDir       = "OBJSTORE_TEST_RECORDER_DIR"
	recorderOperation = "OBJSTORE_TEST_RECORDER_OPERATION"
	recordedObject    = "reports/shared"
	processWait       = 20 * time.Second
)

// pausedChanges stops before it records an event, until the file "go" is there.
type pausedChanges struct {
	replicatedChanges
	dir string
}

func (c pausedChanges) RecordChange(event local.ChangeEvent) error {
	if err := os.WriteFile(filepath.Join(c.dir, "paused"), nil, 0o600); err != nil {
		return err
	}
	if err := waitForFile(filepath.Join(c.dir, "go")); err != nil {
		return err
	}
	return c.replicatedChanges.RecordChange(event)
}

func waitForFile(name string) error {
	for end := time.Now().Add(processWait); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(name); err == nil {
			return nil
		}
	}
	return errors.New(name + " did not come")
}

// recordingStore returns a store on dir/source and the change log in dir.
func recordingStore(t *testing.T, dir string) (*local.Local, *replication.JSONLChangeLog) {
	t.Helper()
	store, ok := local.New().(*local.Local)
	require.True(t, ok)
	require.NoError(t, store.Configure(map[string]string{"path": filepath.Join(dir, "source")}, common.Credentials{}))
	t.Cleanup(store.Close)
	changes, err := replication.NewJSONLChangeLog(filepath.Join(dir, "changes.log"), 1<<20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = changes.Close() })
	store.SetChangeLog(replicatedChanges{changes})
	return store, changes
}

// TestRecorderProcess is the second process of TestProcessesRecordChangesInOrder.
func TestRecorderProcess(t *testing.T) {
	dir := os.Getenv(recorderDir)
	if dir == "" {
		t.Skip("runs only as the second process of another test")
	}
	store, changes := recordingStore(t, dir)
	store.SetChangeLog(pausedChanges{replicatedChanges{changes}, dir})
	if os.Getenv(recorderOperation) == "delete" {
		require.NoError(t, store.Delete(recordedObject))
		return
	}
	require.NoError(t, store.Put(recordedObject, strings.NewReader("other process")))
}

// One process has changed an object and has not recorded that yet, when another one
// changes the object again. The change log then has the changes in the order in which
// they were made, and an incremental sync gives the replica the object of the store.
func TestProcessesRecordChangesInOrder(t *testing.T) {
	for _, test := range []struct {
		first string
		next  func(*local.Local) error
		want  []string
		body  string
	}{
		{
			first: "delete",
			next:  func(l *local.Local) error { return l.Put(recordedObject, strings.NewReader("put again")) },
			want:  []string{"put", "delete", "put"},
			body:  "put again",
		},
		{
			first: "put",
			next:  func(l *local.Local) error { return l.Delete(recordedObject) },
			want:  []string{"put", "put", "delete"},
		},
	} {
		t.Run(test.first, func(t *testing.T) {
			dir := t.TempDir()
			store, changes := recordingStore(t, dir)
			require.NoError(t, store.Put(recordedObject, strings.NewReader("first")))

			other := exec.Command(os.Args[0], "-test.run=^TestRecorderProcess$") // #nosec G204 -- this test binary
			other.Env = append(os.Environ(), recorderDir+"="+dir, recorderOperation+"="+test.first)
			var output strings.Builder
			other.Stdout, other.Stderr = &output, &output
			require.NoError(t, other.Start())
			pauseErr := waitForFile(filepath.Join(dir, "paused"))

			next := make(chan error, 1)
			go func() { next <- test.next(store) }()
			var nextErr error
			early := false
			select {
			case nextErr = <-next:
				early = true
			case <-time.After(500 * time.Millisecond):
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), nil, 0o600))
			require.NoError(t, other.Wait(), output.String())
			require.NoError(t, pauseErr, output.String())
			if !early {
				nextErr = <-next
			}
			require.NoError(t, nextErr)

			events, err := changes.GetUnprocessed("replica")
			require.NoError(t, err)
			var operations []string
			for _, event := range events {
				require.Equal(t, recordedObject, event.Key)
				operations = append(operations, event.Operation)
			}
			require.Equal(t, test.want, operations)
			require.Equal(t, test.body, replicate(t, filepath.Join(dir, "source"), changes))
		})
	}
}

// replicate returns the body that the object has in a new replica of the source after
// an incremental sync. It is empty when the replica has no object.
func replicate(t *testing.T, source string, changes *replication.JSONLChangeLog) string {
	t.Helper()
	target := t.TempDir()
	syncer, err := replication.NewSyncer(common.ReplicationPolicy{
		ID:                  "replica",
		SourceBackend:       "local",
		SourceSettings:      map[string]string{"path": source},
		DestinationBackend:  "local",
		DestinationSettings: map[string]string{"path": target},
		ReplicationMode:     common.ReplicationModeTransparent,
	}, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
	require.NoError(t, err)
	t.Cleanup(func() { _ = syncer.Close() })
	_, err = syncer.SyncIncremental(t.Context(), changes)
	require.NoError(t, err)

	replica := local.New()
	require.NoError(t, replica.Configure(map[string]string{"path": target}, common.Credentials{}))
	r, err := replica.Get(recordedObject)
	if errors.Is(err, common.ErrKeyNotFound) {
		return ""
	}
	require.NoError(t, err)
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(body)
}
