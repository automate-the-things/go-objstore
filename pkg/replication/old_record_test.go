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
	"errors"
	"fmt"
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
	// read and dest replace the source and the destination of the sync, when they are set.
	read, dest func(common.Storage) common.Storage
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
	if l.read != nil {
		syncer.source = l.read(syncer.source)
	}
	if l.dest != nil {
		syncer.dest = l.dest(syncer.dest)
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

// A put that an earlier release recorded with a key through a link copies the object that
// the store lists.
func TestOldRecordThroughLink(t *testing.T) {
	tests := map[string]struct {
		stores linkedStores
		copied []string
		synced int
	}{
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
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			test.stores.prefix = "reports/"
			result, copied, pending := test.stores.sync(t)
			require.Empty(t, result.Errors)
			require.Zero(t, result.Failed)
			require.Equal(t, test.synced, result.Synced)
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

// errNoAnswer is the error of silentStore.
var errNoAnswer = errors.New("the store does not answer")

// silentStore is a store that cannot tell whether an object is there.
type silentStore struct{ common.Storage }

func (silentStore) Exists(context.Context, string) (bool, error) { return false, errNoAnswer }

// The link old leads to live now, and the delete was recorded as old/x. Only a copy under
// the recorded name alone tells the object of the delete. In any other case the delete
// stays pending, its error names the key, and the destination keeps its objects. A later put
// of the key is applied in each case, and waits for the delete.
func TestOldDeleteObject(t *testing.T) {
	silent := func(store common.Storage) common.Storage { return silentStore{store} }
	for name, test := range map[string]struct {
		prefix                 string
		stored, before, copied []string
		put                    bool // a later put of the key is in the log
		read, dest             func(common.Storage) common.Storage
		deleted                int
		want                   error
	}{
		"recorded name":                       {before: []string{"old/x", "live/y"}, copied: []string{"live/y"}, deleted: 1},
		"recorded name, covered":              {prefix: "old/", before: []string{"old/x", "live/y"}, copied: []string{"live/y"}, deleted: 1},
		"recorded name, listed name covered":  {prefix: "live/", before: []string{"old/x"}, copied: []string{"old/x"}},
		"recorded name and a new put":         {stored: []string{"live/x"}, before: []string{"old/x"}, put: true, copied: []string{"live/x"}, deleted: 1},
		"listed name after the link moved":    {before: []string{"first/x", "live/x"}, copied: []string{"first/x", "live/x"}, want: errOnlyListedCopy},
		"listed name":                         {before: []string{"old/y", "live/x"}, copied: []string{"old/y", "live/x"}, want: errOnlyListedCopy},
		"listed name, covered":                {prefix: "live/", before: []string{"live/x"}, copied: []string{"live/x"}, want: errOnlyListedCopy},
		"listed name, recorded name covered":  {prefix: "old/", before: []string{"live/x"}, copied: []string{"live/x"}, want: errOnlyListedCopy},
		"listed name and a new put":           {stored: []string{"live/x"}, before: []string{"live/x"}, put: true, copied: []string{"live/x"}, want: errOnlyListedCopy},
		"no copy after the link moved":        {before: []string{"first/x"}, copied: []string{"first/x"}, want: errNoCopy},
		"no copy, a file named as the link":   {before: []string{"old", "live/y"}, copied: []string{"old", "live/y"}, want: errNoCopy},
		"no copy, recorded name covered":      {prefix: "old/", want: errNoCopy},
		"no copy and a new put":               {stored: []string{"live/x"}, put: true, copied: []string{"live/x"}, want: errNoCopy},
		"both names":                          {before: []string{"old/x", "live/x"}, copied: []string{"old/x", "live/x"}, want: errTwoCopies},
		"both names, listed name covered":     {prefix: "live/", before: []string{"old/x", "live/x"}, copied: []string{"old/x", "live/x"}, want: errTwoCopies},
		"both names, recorded name covered":   {prefix: "old/", before: []string{"old/x", "live/x"}, copied: []string{"old/x", "live/x"}, want: errTwoCopies},
		"both names and a new put":            {stored: []string{"live/x"}, before: []string{"old/x", "live/x"}, put: true, copied: []string{"old/x", "live/x"}, want: errTwoCopies},
		"both names, none covered":            {prefix: "other/", before: []string{"old/x", "live/x"}, copied: []string{"old/x", "live/x"}},
		"object is present":                   {stored: []string{"live/x"}, before: []string{"old/x"}, copied: []string{"old/x"}, want: errLinkedObjectStored},
		"object is present, recorded covered": {prefix: "old/", stored: []string{"live/x"}, before: []string{"old/x"}, copied: []string{"old/x"}, want: errLinkedObjectStored},
		"source does not answer":              {before: []string{"old/x"}, copied: []string{"old/x"}, read: silent, want: errNoAnswer},
		"destination does not answer":         {before: []string{"old/x"}, copied: []string{"old/x"}, dest: silent, want: errNoAnswer},
		"destination cannot be listed": {
			before: []string{"live/x"}, copied: []string{"live/x"},
			dest: func(store common.Storage) common.Storage { return missingBucket{store} }, want: errNoBucket,
		},
	} {
		t.Run(name, func(t *testing.T) {
			changes, synced := []string{oldRecord("delete", "old/x")}, 0
			if test.put {
				changes, synced = append(changes, oldRecord("put", "old/x")), 1
			}
			result, copied, pending := linkedStores{
				prefix: test.prefix,
				links:  map[string]string{"old": "live"},
				stored: append([]string{"live/z"}, test.stored...),
				copied: test.before,
				log:    changes,
				read:   test.read,
				dest:   test.dest,
			}.sync(t)
			require.ElementsMatch(t, test.copied, copied)
			require.Equal(t, test.deleted, result.Deleted)
			require.Equal(t, synced, result.Synced)
			if test.want == nil {
				require.Empty(t, result.Errors)
				require.Empty(t, pending)
				return
			}
			require.Equal(t, 1, result.Failed)
			require.Len(t, result.Errors, len(changes))
			require.Contains(t, result.Errors[0], "old/x: ")
			require.Contains(t, result.Errors[0], test.want.Error())
			require.Len(t, pending, len(changes))
		})
	}
}

// failingDeletes is a destination that refuses each delete.
type failingDeletes struct{ common.Storage }

func (failingDeletes) DeleteWithContext(context.Context, string) error {
	return errors.New("delete failed")
}

// A later change acknowledges only the earlier ones that are about its object. A delete
// whose object is not told, or is another one with the same key, stays pending, and a
// change with its key waits for it.
func TestOldDeleteIsNotReplacedByOtherObject(t *testing.T) {
	for name, test := range map[string]struct {
		prefix              string
		before, log, copied []string
		dest                func(common.Storage) common.Storage
		pending             []string
		synced              int
	}{
		"put of the listed name": {
			before:  []string{"old/x", "live/x"},
			log:     []string{oldRecord("delete", "old/x"), oldRecord("put", "live/x")},
			copied:  []string{"old/x", "live/x"},
			pending: []string{"old/x"}, synced: 1,
		},
		"put with the recorded key, outside the prefix": {
			prefix:  "old/",
			before:  []string{"old/x", "live/x"},
			log:     []string{oldRecord("delete", "old/x"), oldRecord("put", "old/x")},
			copied:  []string{"old/x", "live/x"},
			pending: []string{"old/x", "old/x"},
		},
		"failed delete of the recorded name": {
			before: []string{"old/x"},
			log:    []string{oldRecord("delete", "old/x"), oldRecord("put", "old/x"), oldRecord("put", "live/x")},
			dest:   func(store common.Storage) common.Storage { return failingDeletes{store} },
			copied: []string{"old/x", "live/x"}, synced: 2,
			pending: []string{"old/x", "old/x", "live/x"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			result, copied, pending := linkedStores{
				prefix: test.prefix,
				links:  map[string]string{"old": "live"},
				stored: []string{"live/x"},
				copied: test.before,
				log:    test.log,
				dest:   test.dest,
			}.sync(t)
			require.Equal(t, 1, result.Failed)
			require.Zero(t, result.Deleted)
			require.Equal(t, test.synced, result.Synced)
			require.ElementsMatch(t, test.copied, copied)
			require.Equal(t, test.pending, pending)
		})
	}
}

// errNoBucket is the error of missingBucket.
var errNoBucket = errors.New("the bucket does not exist")

// missingBucket is a destination without its bucket. As in a cloud backend, Exists then
// answers that an object is not there.
type missingBucket struct{ common.Storage }

func (missingBucket) Exists(context.Context, string) (bool, error) { return false, nil }

func (missingBucket) DeleteWithContext(context.Context, string) error { return errNoBucket }

func (missingBucket) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return nil, errNoBucket
}

// forgettingLog is a change log that records nothing, and its error wraps the one of a
// missing key.
type forgettingLog struct{}

func (forgettingLog) RecordChange(local.ChangeEvent) error {
	return fmt.Errorf("no entry: %w", common.ErrKeyNotFound)
}

// A delete that the destination made and did not record in its own change log is an error
// of the sync, and the change stays pending. A delete of an object that is not there is
// none.
func TestSyncIncrementalReportsUnrecordedDelete(t *testing.T) {
	result, copied, pending := linkedStores{
		copied: []string{"x", "y"},
		log:    []string{oldRecord("delete", "x"), oldRecord("delete", "gone")},
		dest: func(store common.Storage) common.Storage {
			concrete, ok := store.(*local.Local)
			require.True(t, ok)
			concrete.SetChangeLog(forgettingLog{})
			return store
		},
	}.sync(t)
	require.Equal(t, 1, result.Failed)
	require.Len(t, result.Errors, 1)
	require.Contains(t, result.Errors[0], `the delete of "x" is done, but the change log did not record it`)
	require.Equal(t, 1, result.Deleted, "the object that is not there")
	require.Equal(t, []string{"y"}, copied)
	require.Equal(t, []string{"x"}, pending)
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

// refusingStore refuses one key with an error of its own.
type refusingStore struct {
	common.Storage
	key string
	err error
}

func (s refusingStore) Exists(ctx context.Context, key string) (bool, error) {
	if key == s.key {
		return false, s.err
	}
	return s.Storage.Exists(ctx, key)
}

// A store of another type in place of the local backend can refuse a key with any error
// that wraps common.ErrInvalidArgument. Any other error says nothing about the key.
func TestSyncIncrementalKeepsKeyThatSourceRefusesInItsOwnWords(t *testing.T) {
	for name, test := range map[string]struct {
		err     error
		copied  []string
		pending []string
	}{
		"invalid argument": {fmt.Errorf("the name is taken: %w", common.ErrInvalidArgument), []string{"x"}, []string{"x"}},
		"other error":      {fmt.Errorf("the name is taken: %w", os.ErrPermission), nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			result, copied, pending := linkedStores{
				copied: []string{"x"},
				log:    []string{oldRecord("delete", "x")},
				read: func(store common.Storage) common.Storage {
					return refusingStore{Storage: store, key: "x", err: test.err}
				},
			}.sync(t)
			require.Equal(t, len(test.pending), result.Failed)
			require.Equal(t, 1-len(test.pending), result.Deleted)
			require.ElementsMatch(t, test.copied, copied)
			require.ElementsMatch(t, test.pending, pending)
			if len(test.pending) > 0 {
				require.Contains(t, result.Errors[0], "the name is taken")
			}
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
			require.Len(t, result.Errors, 1)
			require.Contains(t, result.Errors[0], `"reports/x"`, "the error names where the link leads")
			require.ElementsMatch(t, []string{"reports/x", "other/x"}, copied)
			require.Equal(t, []string{"alias/x"}, pending)
		})
	}
}
