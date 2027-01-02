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
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ownETagStore is a store that makes a new ETag for each write, as Blob Storage
// does. Each write is some seconds after every write of the source.
type ownETagStore struct {
	*extendedMockStorage
	writes int
}

func (s *ownETagStore) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := s.extendedMockStorage.PutWithMetadata(ctx, key, data, metadata); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes++
	s.objects[key] = &common.Metadata{
		Size:         int64(len(s.data[key])),
		ETag:         fmt.Sprintf("write %d", s.writes),
		LastModified: time.Date(2026, 12, 23, 10, 1, s.writes, 0, time.UTC),
		Custom:       maps.Clone(metadata.Custom),
	}
	return nil
}

// fullSyncs are the two ways to run a full pass.
func fullSyncs(t *testing.T) map[string]func(*Syncer) (*common.SyncResult, error) {
	t.Helper()
	return map[string]func(*Syncer) (*common.SyncResult, error){
		"SyncAll":         func(s *Syncer) (*common.SyncResult, error) { return s.SyncAll(t.Context()) },
		"SyncAllParallel": func(s *Syncer) (*common.SyncResult, error) { return s.SyncAllParallel(t.Context(), 2) },
	}
}

// TestSyncAll_CopyOfReplacedSourceIsMadeAgain: a pass that gives up on a source
// replaced during each copy leaves a copy that is out of date but newer than the
// source. The next pass, of another syncer, copies the source again.
func TestSyncAll_CopyOfReplacedSourceIsMadeAgain(t *testing.T) {
	for name, sync := range fullSyncs(t) {
		for _, destBackend := range []string{"azure", "local"} {
			t.Run(name+" to "+destBackend, func(t *testing.T) {
				source := &sourceReplacedDuringRead{newExtendedMockStorage(), maxCopies}
				source.replace("file1.txt", "rev 9")
				dest := &ownETagStore{newExtendedMockStorage(), 0}

				result, err := sync(syncerBetween(source, dest, "azure", destBackend))
				require.NoError(t, err)
				require.Equal(t, 1, result.Failed)
				require.NotEqual(t, source.data["file1.txt"], dest.data["file1.txt"])

				result, err = sync(syncerBetween(source, dest, "azure", destBackend))
				require.NoError(t, err)
				assert.Equal(t, 1, result.Synced)
				assert.Equal(t, "rev 0", string(dest.data["file1.txt"]))

				result, err = sync(syncerBetween(source, dest, "azure", destBackend))
				require.NoError(t, err)
				assert.Zero(t, result.Synced, "the copy is current")
			})
		}
	}
}

// TestSyncAll_UnchangedReplicaIsNotRewritten: with a provider that makes an
// ETag for each write, a full pass copies an object once, and again only after
// the source was replaced. A replica without a source revision gets one.
func TestSyncAll_UnchangedReplicaIsNotRewritten(t *testing.T) {
	for name, sync := range fullSyncs(t) {
		t.Run(name, func(t *testing.T) {
			source := &sourceReplacedDuringRead{newExtendedMockStorage(), 0}
			source.replace("file1.txt", "rev 1")
			dest := &ownETagStore{newExtendedMockStorage(), 0}
			require.NoError(t, dest.PutWithMetadata(t.Context(), "file1.txt", strings.NewReader("rev 1"), &common.Metadata{}))

			for pass, synced := range []int{1, 0, 0} {
				result, err := sync(syncerBetween(source, dest, "azure", "azure"))
				require.NoError(t, err)
				assert.Equal(t, synced, result.Synced, "pass %d", pass)
			}
			source.replace("file1.txt", "rev 2")
			for pass, synced := range []int{1, 0} {
				result, err := sync(syncerBetween(source, dest, "azure", "azure"))
				require.NoError(t, err)
				assert.Equal(t, synced, result.Synced, "pass %d after the change", pass)
			}
			assert.Equal(t, "rev 2", string(dest.data["file1.txt"]))
		})
	}
}

// TestSyncAll_ReplicaWithoutRevisionOfAnotherProvider: between two providers a
// full pass copies an object again when the replica does not tell the revision
// of its source, also when the sizes are the same and the replica is newer. The
// copy tells it, unless the metadata has no place for it.
func TestSyncAll_ReplicaWithoutRevisionOfAnotherProvider(t *testing.T) {
	at := time.Date(2026, 12, 23, 10, 0, 7, 0, time.UTC)
	for name, tc := range map[string]struct {
		source common.Metadata
		synced []int // of each pass
	}{
		"revision":     {common.Metadata{ETag: "a", LastModified: at}, []int{1, 0}},
		"only a time":  {common.Metadata{LastModified: at}, []int{1, 0}},
		"no room":      {common.Metadata{ETag: "a", LastModified: at, Custom: map[string]string{"x": strings.Repeat("v", maxMarkedBytes)}}, []int{1, 1}},
		"user's entry": {common.Metadata{ETag: "a", LastModified: at, Custom: map[string]string{sourceRevisionKey: "r42"}}, []int{1, 1}},
	} {
		for way, sync := range fullSyncs(t) {
			t.Run(name+" "+way, func(t *testing.T) {
				source := newExtendedMockStorage()
				require.NoError(t, source.PutWithMetadata(t.Context(), "a", strings.NewReader("new"), &tc.source))
				object := tc.source
				object.Size = 3
				source.objects["a"] = &object
				dest := &ownETagStore{newExtendedMockStorage(), 0}
				require.NoError(t, dest.PutWithMetadata(t.Context(), "a", strings.NewReader("old"), &common.Metadata{}))
				require.NoError(t, dest.PutWithMetadata(t.Context(), "extra", strings.NewReader("x"), &common.Metadata{}))

				for pass, synced := range tc.synced {
					result, err := sync(syncerBetween(source, dest, "azure", "local"))
					require.NoError(t, err)
					assert.Equal(t, synced, result.Synced, "pass %d", pass)
				}
				assert.Equal(t, "new", string(dest.data["a"]))
				assert.Equal(t, "x", string(dest.data["extra"]), "the pass deletes nothing")
				for name, value := range tc.source.Custom {
					assert.Equal(t, value, dest.objects["a"].Custom[name])
				}
			})
		}
	}
}

// TestChanged_NothingToldByTheSource: when the source tells neither an ETag nor
// a time, the sizes decide between two providers.
func TestChanged_NothingToldByTheSource(t *testing.T) {
	detector := &ChangeDetector{otherProvider: true}
	assert.False(t, detector.changed(&common.Metadata{Size: 3}, &common.Metadata{Size: 3, ETag: "b"}))
	assert.True(t, detector.changed(&common.Metadata{Size: 3}, &common.Metadata{Size: 4, ETag: "b"}))
}

// TestWithSourceRevision: the copy gets the revision of its source and keeps the
// other metadata. It gets none that the source has of its own source, and none
// when the source tells no revision or its metadata leaves no room.
func TestWithSourceRevision(t *testing.T) {
	const revision = "2026-12-23T10:00:07.5Z;0x8DD%2B1"
	modified := time.Date(2026, 12, 23, 11, 0, 7, 500_000_000, time.FixedZone("", 3600))
	many := make(map[string]string, maxMarkedEntries)
	for i := range maxMarkedEntries {
		many[fmt.Sprintf("n%d", i)] = ""
	}
	for name, tc := range map[string]struct {
		src  common.Metadata
		want map[string]string
	}{
		"revision":       {common.Metadata{ETag: `"0x8DD+1"`, LastModified: modified}, map[string]string{sourceRevisionKey: revision}},
		"only an ETag":   {common.Metadata{ETag: "a"}, map[string]string{sourceRevisionKey: ";a"}},
		"only a time":    {common.Metadata{LastModified: modified}, map[string]string{sourceRevisionKey: "2026-12-23T10:00:07.5Z;"}},
		"other entries":  {common.Metadata{ETag: "a", Custom: map[string]string{"team": "x"}}, map[string]string{"team": "x", sourceRevisionKey: ";a"}},
		"of a replica":   {common.Metadata{ETag: "a", Custom: map[string]string{"Replication_Source_Revision": ";b"}}, map[string]string{sourceRevisionKey: ";a"}},
		"no revision":    {common.Metadata{Custom: map[string]string{sourceRevisionKey: ";b"}}, map[string]string{}},
		"user's entry":   {common.Metadata{ETag: "a", Custom: map[string]string{sourceRevisionKey: "r42"}}, map[string]string{sourceRevisionKey: "r42"}},
		"user's case":    {common.Metadata{ETag: "a", Custom: map[string]string{"Replication_Source_Revision": "main;r 42"}}, map[string]string{"Replication_Source_Revision": "main;r 42"}},
		"user's empty":   {common.Metadata{ETag: "a", Custom: map[string]string{sourceRevisionKey: ";"}}, map[string]string{sourceRevisionKey: ";"}},
		"user's time":    {common.Metadata{ETag: "a", Custom: map[string]string{sourceRevisionKey: "2026-12-23T10:00:07.50Z;b"}}, map[string]string{sourceRevisionKey: "2026-12-23T10:00:07.50Z;b"}},
		"both":           {common.Metadata{ETag: "a", Custom: map[string]string{sourceRevisionKey: revision, "REPLICATION_SOURCE_REVISION": "x"}}, map[string]string{"REPLICATION_SOURCE_REVISION": "x"}},
		"large metadata": {common.Metadata{ETag: "a", Custom: map[string]string{"x": strings.Repeat("v", maxMarkedBytes)}}, map[string]string{"x": strings.Repeat("v", maxMarkedBytes)}},
		"many entries":   {common.Metadata{ETag: "a", Custom: many}, many},
	} {
		t.Run(name, func(t *testing.T) {
			before := maps.Clone(tc.src.Custom)
			tc.src.ContentType, tc.src.Size = "text/plain", 5
			got := withSourceRevision(&tc.src)
			assert.Equal(t, tc.want, got.Custom)
			assert.Equal(t, before, tc.src.Custom, "the metadata of the source is unchanged")
			assert.Equal(t, "text/plain", got.ContentType)
			assert.Equal(t, int64(5), got.Size)
		})
	}
}

// TestCopiedRevision: a replica is of the source's revision when what both tell
// is the same. Times are compared as exactly as the coarser one is.
func TestCopiedRevision(t *testing.T) {
	at := func(nanosecond int) time.Time { return time.Date(2026, 12, 23, 10, 0, 7, nanosecond, time.UTC) }
	replica := func(src *common.Metadata) *common.Metadata { return withSourceRevision(src) }
	plain := &common.Metadata{ETag: "a", LastModified: at(0)}
	for name, tc := range map[string]struct {
		src, dest   *common.Metadata
		same, known bool
	}{
		"same":                {plain, replica(plain), true, true},
		"quotes":              {plain, replica(&common.Metadata{ETag: `"a"`, LastModified: at(0)}), true, true},
		"other ETag":          {plain, replica(&common.Metadata{ETag: "b", LastModified: at(0)}), false, true},
		"other second":        {plain, replica(&common.Metadata{ETag: "a", LastModified: at(0).Add(-time.Second)}), false, true},
		"time cut to seconds": {&common.Metadata{ETag: "a", LastModified: at(123_000_000)}, replica(plain), true, true},
		"time cut to millis":  {&common.Metadata{ETag: "a", LastModified: at(123_456_789)}, replica(&common.Metadata{ETag: "a", LastModified: at(123_000_000)}), true, true},
		"other nanosecond":    {&common.Metadata{ETag: "a", LastModified: at(123_456_789)}, replica(&common.Metadata{ETag: "a", LastModified: at(123_456_788)}), false, true},
		"ETag in one only":    {&common.Metadata{LastModified: at(0)}, replica(plain), true, true},
		"nothing in common":   {&common.Metadata{LastModified: at(0)}, replica(&common.Metadata{ETag: "a"}), false, false},
		"no revision":         {plain, &common.Metadata{ETag: "a"}, false, false},
		"not a revision":      {plain, &common.Metadata{Custom: map[string]string{sourceRevisionKey: "a"}}, false, false},
		"user's entry":        {plain, &common.Metadata{Custom: map[string]string{sourceRevisionKey: "main;a"}}, false, false},
		"no replica":          {plain, nil, false, false},
		"no source metadata":  {nil, replica(plain), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			same, known := copiedRevision(tc.src, tc.dest)
			assert.Equal(t, tc.known, known, "known")
			assert.Equal(t, tc.same, same, "same")
		})
	}
}
