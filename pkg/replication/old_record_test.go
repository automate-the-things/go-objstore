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
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// oldRecord is a line of the change log as v0.9.2-alpha wrote it: the key is the one of
// the caller, and the line has no ID.
func oldRecord(operation, key string) string {
	return `{"key":"` + key + `","operation":"` + operation +
		`","timestamp":"2026-11-20T10:00:00Z","processed":{}}` + "\n"
}

// linkedStores is a policy between two directories. Each link is made in the source, each
// stored key is an object of the source with its own name as content, and each copied key
// is one of the destination.
type linkedStores struct {
	prefix string
	// source is the path of the source, or empty for a new directory.
	source string
	// settings are further settings of the source.
	settings map[string]string
	// moved is called when the source is open.
	moved  func()
	links  map[string]string
	stored []string
	copied []string
	log    []string
}

// sync applies the log and returns the result, the keys at the destination and the keys
// of the changes that are still pending.
func (l linkedStores) sync(t *testing.T) (result *common.SyncResult, copied, pending []string) {
	t.Helper()
	source, target := l.source, t.TempDir()
	if source == "" {
		source = t.TempDir()
	}
	open := func(dir string, keys []string) common.Storage {
		store := local.New()
		require.NoError(t, store.Configure(map[string]string{"path": dir}, common.Credentials{}))
		for _, key := range keys {
			require.NoError(t, store.Put(key, strings.NewReader(key)))
		}
		return store
	}
	open(source, l.stored)
	dest := open(target, l.copied)
	for name, leadsTo := range l.links {
		if err := os.Symlink(leadsTo, filepath.Join(source, name)); err != nil {
			t.Skipf("no symbolic link: %v", err)
		}
	}
	logFile := filepath.Join(t.TempDir(), "changes.jsonl")
	require.NoError(t, os.WriteFile(logFile, []byte(strings.Join(l.log, "")), 0o600))
	changes, err := NewSingleProcessJSONLChangeLog(logFile, 1<<20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = changes.Close() })

	settings := map[string]string{"path": source}
	maps.Copy(settings, l.settings)
	syncer, err := NewSyncer(common.ReplicationPolicy{
		ID:                  "p",
		SourceBackend:       backendLocal,
		SourceSettings:      settings,
		SourcePrefix:        l.prefix,
		DestinationBackend:  backendLocal,
		DestinationSettings: map[string]string{"path": target},
		ReplicationMode:     common.ReplicationModeTransparent,
	}, nil, nil, nil, &mockLogger{}, &mockAuditLogger{})
	require.NoError(t, err)
	if l.moved != nil {
		l.moved()
	}
	result, err = syncer.SyncIncremental(context.Background(), changes)
	require.NoError(t, err)

	copied, err = dest.List("")
	require.NoError(t, err)
	events, err := changes.GetUnprocessed("p")
	require.NoError(t, err)
	for _, event := range events {
		pending = append(pending, event.Key)
	}
	return result, copied, pending
}

// A change that an earlier release recorded with a key through a link is applied to the
// object that the store lists.
func TestOldRecordThroughLink(t *testing.T) {
	tests := map[string]struct {
		stores          linkedStores
		copied          []string
		synced, deleted int
	}{
		"delete": {
			stores: linkedStores{
				links:  map[string]string{"alias": "reports"},
				stored: []string{"reports/y"},
				copied: []string{"reports/x", "reports/y"},
				log:    []string{oldRecord("delete", "alias/x")},
			},
			copied:  []string{"reports/y"},
			deleted: 1,
		},
		"delete of the last object, which leaves the link without its directory": {
			stores: linkedStores{
				links:  map[string]string{"alias": "reports"},
				copied: []string{"reports/x"},
				log:    []string{oldRecord("delete", "alias/x")},
			},
			deleted: 1,
		},
		"put": {
			stores: linkedStores{
				links:  map[string]string{"alias": "reports"},
				stored: []string{"reports/x"},
				log:    []string{oldRecord("put", "alias/x")},
			},
			copied: []string{"reports/x"},
			synced: 1,
		},
		"put through two links and a parent directory": {
			stores: linkedStores{
				links:  map[string]string{"first": "./logs/../second", "second": "reports/"},
				stored: []string{"logs/a", "reports/2026/x"},
				log:    []string{oldRecord("put", "first/2026/x")},
			},
			copied: []string{"reports/2026/x"},
			synced: 1,
		},
		"delete and a new put": {
			stores: linkedStores{
				links:  map[string]string{"alias": "reports"},
				stored: []string{"reports/x"},
				copied: []string{"reports/x"},
				log:    []string{oldRecord("delete", "alias/x"), oldRecord("put", "alias/x")},
			},
			copied:  []string{"reports/x"},
			synced:  1,
			deleted: 1,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			test.stores.prefix = "reports/"
			result, copied, pending := test.stores.sync(t)
			require.Empty(t, result.Errors)
			require.Zero(t, result.Failed)
			require.Equal(t, test.synced, result.Synced)
			require.Equal(t, test.deleted, result.Deleted)
			require.ElementsMatch(t, test.copied, copied)
			require.Empty(t, pending)
		})
	}
}

// A change whose object the links do not tell stays pending and counts as failed, and the
// destination keeps its objects.
func TestOldRecordNotResolved(t *testing.T) {
	tests := map[string]struct {
		links  map[string]string
		stored []string
		want   error
	}{
		"link out of the store":               {links: map[string]string{"alias": "../reports"}, want: errLinkOutside},
		"absolute link":                       {links: map[string]string{"alias": "/reports"}, want: errLinkOutside},
		"links in a circle":                   {links: map[string]string{"alias": "other", "other": "alias"}, want: errTooManyLinks},
		"delete of an object that is present": {links: map[string]string{"alias": "reports"}, stored: []string{"reports/x"}, want: errLinkedObjectStored},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			result, copied, pending := linkedStores{
				prefix: "reports/",
				links:  test.links,
				stored: test.stored,
				copied: []string{"reports/x"},
				log:    []string{oldRecord("delete", "alias/x")},
			}.sync(t)
			require.Equal(t, 1, result.Failed)
			require.Zero(t, result.Deleted)
			require.Len(t, result.Errors, 1)
			require.Contains(t, result.Errors[0], "alias/x: "+test.want.Error())
			require.Equal(t, []string{"reports/x"}, copied)
			require.Equal(t, []string{"alias/x"}, pending)
		})
	}
}

// A change outside the prefix without a link in its key is settled, also when nothing of
// its path is in the store any more. A delete that was recorded before its directory
// became a link still removes the copy of that object.
func TestOldRecordWithoutLink(t *testing.T) {
	result, copied, pending := linkedStores{
		prefix: "reports/",
		links:  map[string]string{"reports": "archive"},
		stored: []string{"archive/y", "file"},
		copied: []string{"logs/x", "reports/x"},
		log: []string{
			oldRecord("delete", "logs/x"),
			oldRecord("delete", "file/a/x"),
			oldRecord("delete", "reports/x"),
		},
	}.sync(t)
	require.Empty(t, result.Errors)
	require.Equal(t, 1, result.Deleted)
	require.Equal(t, []string{"logs/x"}, copied)
	require.Empty(t, pending)
}

// A delete removes one object. When it was recorded through a link and the destination has
// an object under both names, it stays pending and both objects stay.
func TestOldDeleteIsAboutOneObject(t *testing.T) {
	deleted := []string{oldRecord("delete", "reports/x")}
	for name, test := range map[string]struct {
		stored, before, log, copied, pending []string
		failed                               int
	}{
		"both names": {
			before: []string{"reports/x", "archive/x"}, log: deleted,
			copied: []string{"reports/x", "archive/x"}, pending: []string{"reports/x"}, failed: 1,
		},
		"recorded name": {before: []string{"reports/x", "archive/y"}, log: deleted, copied: []string{"archive/y"}},
		"listed name":   {before: []string{"reports/y", "archive/x"}, log: deleted, copied: []string{"reports/y"}},
		"no copy":       {before: []string{"reports", "archive/y"}, log: deleted, copied: []string{"reports", "archive/y"}},
		"both names and a new put, which replaces the delete": {
			stored: []string{"archive/x"},
			before: []string{"reports/x", "archive/x"}, log: append(deleted, oldRecord("put", "reports/x")),
			copied: []string{"reports/x", "archive/x"}, failed: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, copied, pending := linkedStores{
				links:  map[string]string{"reports": "archive"},
				stored: append([]string{"archive/z"}, test.stored...),
				copied: test.before,
				log:    test.log,
			}.sync(t)
			require.Equal(t, test.failed, result.Failed)
			if test.failed > 0 {
				require.Equal(t, []string{"reports/x: " + errTwoCopies.Error()}, result.Errors)
				require.Zero(t, result.Deleted)
			} else {
				require.Equal(t, 1, result.Deleted)
			}
			require.ElementsMatch(t, test.copied, copied)
			require.Equal(t, test.pending, pending)
		})
	}
}

// A key that the configured source refuses names no object of it, so its delete stays
// pending and the destination keeps its object of that name.
func TestSyncIncrementalKeepsKeyThatSourceRefuses(t *testing.T) {
	for name, key := range map[string]string{
		"recorded name": "rules.json",
		"listed name":   "alias/rules.json",
	} {
		t.Run(name, func(t *testing.T) {
			result, copied, pending := linkedStores{
				settings: map[string]string{"lifecycleManagerType": "persistent", "lifecyclePolicyFile": "rules.json"},
				links:    map[string]string{"alias": "."},
				copied:   []string{"rules.json"},
				log:      []string{oldRecord("delete", key)},
			}.sync(t)
			require.Equal(t, 1, result.Failed)
			require.Zero(t, result.Deleted)
			require.Len(t, result.Errors, 1)
			require.Contains(t, result.Errors[0], "lifecycle policy file")
			require.Equal(t, []string{"rules.json"}, copied)
			require.Equal(t, []string{key}, pending)
		})
	}
}

// The links are those of the directory that the source holds open, also when its path
// leads to another one by now.
func TestOldRecordAfterSourceMoved(t *testing.T) {
	for name, move := range map[string]func(t *testing.T, base string){
		"renamed and replaced": func(t *testing.T, base string) {
			source := filepath.Join(base, "source")
			require.NoError(t, os.Rename(source, source+".old"))
			require.NoError(t, os.MkdirAll(filepath.Join(source, "other"), 0o755))
			require.NoError(t, os.Symlink("other", filepath.Join(source, "alias")))
		},
		"other working directory": func(t *testing.T, _ string) { t.Chdir(t.TempDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			result, copied, pending := linkedStores{
				source: "source",
				moved:  func() { move(t, base) },
				links:  map[string]string{"alias": "reports"},
				stored: []string{"reports/y"},
				copied: []string{"reports/x", "other/x"},
				log:    []string{oldRecord("delete", "alias/x")},
			}.sync(t)
			require.Empty(t, result.Errors)
			require.Equal(t, 1, result.Deleted)
			require.Equal(t, []string{"other/x"}, copied)
			require.Empty(t, pending)
		})
	}
}
