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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

// replicatedChanges hands the changes of a local store to a replication change log.
type replicatedChanges struct{ *replication.JSONLChangeLog }

func (c replicatedChanges) RecordChange(event local.ChangeEvent) error {
	return c.JSONLChangeLog.RecordChange(replication.ChangeEvent{
		Key:       event.Key,
		Operation: event.Operation,
		Timestamp: event.Timestamp,
		ETag:      event.ETag,
		Size:      event.Size,
	})
}

// An incremental sync copies an object that was put through a link to a directory,
// as a full sync does, and removes it after a delete through the link.
func TestIncrementalSyncFollowsLinkLikeFullSync(t *testing.T) {
	source := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(source, "reports"), 0o750))
	if err := os.Symlink("reports", filepath.Join(source, "alias")); err != nil {
		t.Skipf("no symbolic link: %v", err)
	}
	store, ok := local.New().(*local.Local)
	require.True(t, ok)
	require.NoError(t, store.Configure(map[string]string{"path": source}, common.Credentials{}))
	t.Cleanup(store.Close)
	changes, err := replication.NewSingleProcessJSONLChangeLog(filepath.Join(t.TempDir(), "changes.log"), 1<<20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = changes.Close() })
	store.SetChangeLog(replicatedChanges{changes})

	newSyncer := func(id string) (*replication.Syncer, func() []string) {
		target := t.TempDir()
		syncer, err := replication.NewSyncer(common.ReplicationPolicy{
			ID:                  id,
			SourceBackend:       "local",
			SourceSettings:      map[string]string{"path": source},
			SourcePrefix:        "reports/",
			DestinationBackend:  "local",
			DestinationSettings: map[string]string{"path": target},
			ReplicationMode:     common.ReplicationModeTransparent,
		}, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
		require.NoError(t, err)
		t.Cleanup(func() { _ = syncer.Close() })
		copied := local.New()
		require.NoError(t, copied.Configure(map[string]string{"path": target}, common.Credentials{}))
		return syncer, func() []string {
			keys, err := copied.List("")
			require.NoError(t, err)
			return keys
		}
	}
	incremental, copiedByChange := newSyncer("incremental")
	full, copiedByList := newSyncer("full")

	require.NoError(t, store.Put("alias/x", strings.NewReader("content")))
	_, err = incremental.SyncIncremental(t.Context(), changes)
	require.NoError(t, err)
	_, err = full.SyncAll(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"reports/x"}, copiedByList())
	require.Equal(t, copiedByList(), copiedByChange())

	require.NoError(t, store.Delete("alias/x"))
	_, err = incremental.SyncIncremental(t.Context(), changes)
	require.NoError(t, err)
	require.Empty(t, copiedByChange())
}
