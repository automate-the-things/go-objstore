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

// Package versiontest is the contract suite of the VersionedStorage
// capability. Every backend that implements it runs the suite, so a caller
// sees the same behavior on all of them.
package versiontest

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// StoreFactory returns a fresh, empty Storage that implements
// common.VersionedStorage and on which versioning was never switched on.
type StoreFactory func(t *testing.T) common.Storage

// Option changes what Run expects of a store.
type Option func(*suite)

// WithoutDeleteMarkers is for a provider that has no delete marker: a deleted
// key is then listed by its earlier versions only.
func WithoutDeleteMarkers() Option {
	return func(s *suite) { s.noMarkers = true }
}

// Run runs the contract suite. Each case works on its own store.
func Run(t *testing.T, open StoreFactory, opts ...Option) {
	for _, c := range cases() {
		t.Run(c.name, func(t *testing.T) {
			c.run(newSuite(t, open(t), opts...))
		})
	}
}

// reporter is the part of testing.T the cases use, so that the package's own
// test can watch a case fail.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// versionedStore is a Storage with the capability under test.
type versionedStore interface {
	common.Storage
	common.VersionedStorage
}

// suite is one case's view of its store.
type suite struct {
	reporter
	store     versionedStore
	noMarkers bool
}

func newSuite(r reporter, store common.Storage, opts ...Option) *suite {
	r.Helper()
	vs, ok := store.(versionedStore)
	if !ok {
		r.Fatalf("%T does not implement common.VersionedStorage", store)
	}
	s := &suite{reporter: r, store: vs}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// testCase is one rule of the contract.
type testCase struct {
	name string
	run  func(s *suite)
}

const (
	testKey  = "dir/object"
	otherKey = "dir/other"
	// neverKey is a key no case stores.
	neverKey = "dir/never"

	firstContent  = "first content"
	secondContent = "second"

	firstType  = "text/x-first"
	secondType = "text/x-second"

	// pageSize is small, so that a history spans more than one page.
	pageSize = 2
	// maxPages stops a list whose token does not advance.
	maxPages = 100
)

func cases() []testCase {
	return []testCase{
		{"off by default", offByDefault},
		{"replaced object", replacedObject},
		{"deleted object", deletedObject},
		{"stored before the switch", storedBeforeSwitch},
		{"suspending removes nothing", suspendRemovesNothing},
		{"state never returns to off", neverOffAgain},
		{"unknown version", unknownVersion},
	}
}

func offByDefault(s *suite) {
	s.Helper()
	s.expectState(common.VersioningOff)
	s.put(testKey, firstContent, firstType)
	s.put(testKey, secondContent, secondType)
	s.expectCurrent(testKey, secondContent, secondType)
	if got := s.history(testKey); len(got) != 1 {
		s.Errorf("a store that was never switched lists %d versions, want 1", len(got))
	}
	s.switchTo(common.VersioningEnabled)
}

func replacedObject(s *suite) {
	s.Helper()
	s.switchTo(common.VersioningEnabled)
	s.put(testKey, firstContent, firstType)
	s.put(testKey, secondContent, secondType)
	s.expectCurrent(testKey, secondContent, secondType)

	got := s.expectHistory(testKey, 2)
	current, earlier := got[0], got[1]
	s.expectLatest(&current)
	s.expectEarlier(&earlier)
	md, err := s.store.GetMetadata(context.Background(), testKey)
	if err != nil {
		s.Fatalf("GetMetadata: %v", err)
	}
	if md.VersionID != current.VersionID {
		s.Errorf("version ID of the current object = %q, want %q", md.VersionID, current.VersionID)
	}
	s.expectVersion(testKey, current.VersionID, secondContent, secondType)
	s.expectVersion(testKey, earlier.VersionID, firstContent, firstType)

	restored := s.restore(testKey, earlier.VersionID, firstContent, firstType)
	s.expectCurrent(testKey, firstContent, firstType)
	got = s.expectHistory(testKey, 3)
	s.expectIDs(got, restored, current.VersionID, earlier.VersionID)
	s.expectVersion(testKey, current.VersionID, secondContent, secondType)
}

func deletedObject(s *suite) {
	s.Helper()
	ctx := context.Background()
	s.switchTo(common.VersioningEnabled)
	s.put(testKey, firstContent, firstType)
	stored := s.expectHistory(testKey, 1)[0]
	s.remove(testKey)
	s.expectNoObject(testKey)

	want := []string{stored.VersionID}
	if !s.noMarkers {
		marker := s.expectHistory(testKey, 2)[0]
		if !marker.DeleteMarker {
			s.Fatalf("the newest entry of a deleted key is no delete marker: %+v", marker)
		}
		s.expectLatest(&marker)
		if _, err := s.store.GetVersion(ctx, testKey, marker.VersionID); !errors.Is(err, common.ErrVersionNotFound) {
			s.Errorf("GetVersion of a delete marker = %v, want ErrVersionNotFound", err)
		}
		want = []string{marker.VersionID, stored.VersionID}
	}
	got := s.expectHistory(testKey, len(want))
	s.expectIDs(got, want...)
	s.expectEarlier(&got[len(got)-1])
	s.expectVersion(testKey, stored.VersionID, firstContent, firstType)

	restored := s.restore(testKey, stored.VersionID, firstContent, firstType)
	s.expectCurrent(testKey, firstContent, firstType)
	want = append([]string{restored}, want...)
	s.expectIDs(s.expectHistory(testKey, len(want)), want...)
}

func storedBeforeSwitch(s *suite) {
	s.Helper()
	s.put(testKey, firstContent, firstType)
	s.switchTo(common.VersioningEnabled)
	s.expectCurrent(testKey, firstContent, firstType)
	s.expectVersion(testKey, common.NullVersionID, firstContent, firstType)

	s.put(testKey, secondContent, secondType)
	got := s.expectHistory(testKey, 2)
	if got[0].VersionID == common.NullVersionID {
		s.Errorf("an object stored after the switch has the ID %q", common.NullVersionID)
	}
	if got[1].VersionID != common.NullVersionID {
		s.Errorf("ID of the version stored before the switch = %q, want %q", got[1].VersionID, common.NullVersionID)
	}
	s.expectVersion(testKey, common.NullVersionID, firstContent, firstType)
	s.restore(testKey, common.NullVersionID, firstContent, firstType)
	s.expectCurrent(testKey, firstContent, firstType)
}

func suspendRemovesNothing(s *suite) {
	s.Helper()
	s.switchTo(common.VersioningEnabled)
	s.put(testKey, firstContent, firstType)
	s.put(testKey, secondContent, secondType)
	s.put(otherKey, firstContent, firstType)
	s.remove(otherKey)
	replaced, deleted := ids(s.history(testKey)), ids(s.history(otherKey))

	s.switchTo(common.VersioningSuspended)
	s.expectCurrent(testKey, secondContent, secondType)
	s.expectIDs(s.expectHistory(testKey, 2), replaced...)
	s.expectIDs(s.expectHistory(otherKey, len(deleted)), deleted...)
	s.expectVersion(testKey, replaced[1], firstContent, firstType)
	s.expectVersion(otherKey, deleted[len(deleted)-1], firstContent, firstType)

	// A suspended store gives no new version IDs: the first put adds one entry
	// to the history and the second replaces that entry under the same ID. The
	// versions from before stay.
	s.put(testKey, firstContent, firstType)
	s.expectCurrent(testKey, firstContent, firstType)
	suspended := ids(s.expectHistory(testKey, len(replaced)+1))
	s.expectIDs(s.expectHistory(testKey, len(suspended)), append(suspended[:1:1], replaced...)...)

	s.put(testKey, secondContent, secondType)
	s.expectCurrent(testKey, secondContent, secondType)
	got := s.expectHistory(testKey, len(suspended))
	s.expectIDs(got, suspended...)
	s.expectLatest(&got[0])
	s.expectEarlier(&got[1])
	s.expectVersion(testKey, suspended[0], secondContent, secondType)
	s.expectVersion(testKey, replaced[0], secondContent, secondType)
	s.expectVersion(testKey, replaced[1], firstContent, firstType)
}

func neverOffAgain(s *suite) {
	s.Helper()
	for _, state := range []common.VersioningState{
		common.VersioningEnabled, common.VersioningSuspended, common.VersioningEnabled,
	} {
		s.switchTo(state)
		for _, bad := range []common.VersioningState{common.VersioningOff, "", "other"} {
			if err := s.store.SetVersioning(context.Background(), bad); !errors.Is(err, common.ErrInvalidArgument) {
				s.Errorf("SetVersioning(%q) on a store that is %s = %v, want ErrInvalidArgument", bad, state, err)
			}
			s.expectState(state)
		}
	}
}

func unknownVersion(s *suite) {
	s.Helper()
	s.switchTo(common.VersioningEnabled)
	s.put(testKey, firstContent, firstType)
	s.put(testKey, secondContent, secondType)
	s.put(otherKey, secondContent, secondType)
	// An ID the store issued is well formed on every provider. Two keys may
	// have the same ID, so a key that was never stored is the one that surely
	// has none of them.
	issued := ids(s.expectHistory(testKey, 2))
	s.expectRefused(neverKey, issued[0], common.ErrVersionNotFound)
	s.expectNoObject(neverKey)

	// The other key has one version, so at least one of the two IDs is not
	// its own.
	own := ids(s.expectHistory(otherKey, 1))
	for _, id := range issued {
		if !slices.Contains(own, id) {
			s.expectRefused(otherKey, id, common.ErrVersionNotFound)
		}
	}
	s.expectRefused(testKey, "", common.ErrInvalidArgument)

	// The refused removals took no version away.
	s.expectIDs(s.expectHistory(testKey, len(issued)), issued...)
	s.expectIDs(s.expectHistory(otherKey, len(own)), own...)
	s.expectVersion(testKey, issued[1], firstContent, firstType)
	s.expectCurrent(testKey, secondContent, secondType)
	s.expectCurrent(otherKey, secondContent, secondType)
}

func (s *suite) switchTo(state common.VersioningState) {
	s.Helper()
	if err := s.store.SetVersioning(context.Background(), state); err != nil {
		s.Fatalf("SetVersioning(%q): %v", state, err)
	}
	s.expectState(state)
}

func (s *suite) expectState(want common.VersioningState) {
	s.Helper()
	got, err := s.store.Versioning(context.Background())
	if err != nil {
		s.Fatalf("Versioning: %v", err)
	}
	if got != want {
		s.Errorf("Versioning = %q, want %q", got, want)
	}
}

// put stores an object. It gives a version ID, which the store must ignore.
func (s *suite) put(key, content, contentType string) {
	s.Helper()
	md := &common.Metadata{ContentType: contentType, VersionID: "given-by-the-caller"}
	if err := s.store.PutWithMetadata(context.Background(), key, strings.NewReader(content), md); err != nil {
		s.Fatalf("PutWithMetadata %q: %v", key, err)
	}
}

func (s *suite) remove(key string) {
	s.Helper()
	if err := s.store.DeleteWithContext(context.Background(), key); err != nil {
		s.Fatalf("DeleteWithContext %q: %v", key, err)
	}
}

// restore restores a version, checks that the copy has an ID the key never had
// and that both the copy and its source read back by ID, and returns the ID of
// the copy.
func (s *suite) restore(key, versionID, content, contentType string) string {
	s.Helper()
	before := ids(s.history(key))
	id, err := s.store.RestoreVersion(context.Background(), key, versionID)
	if err != nil {
		s.Fatalf("RestoreVersion %q %q: %v", key, versionID, err)
	}
	if slices.Contains(before, id) {
		s.Errorf("RestoreVersion %q %q gives the copy the ID %q, which the key had before", key, versionID, id)
	}
	s.expectVersion(key, id, content, contentType)
	s.expectVersion(key, versionID, content, contentType)
	return id
}

// history returns every entry of the key, read page by page.
func (s *suite) history(key string) []common.VersionInfo {
	s.Helper()
	var all []common.VersionInfo
	opts := &common.ListVersionsOptions{Prefix: key, MaxResults: pageSize}
	for range maxPages {
		page, err := s.store.ListVersions(context.Background(), opts)
		if err != nil {
			s.Fatalf("ListVersions: %v", err)
		}
		if len(page.Versions) > pageSize {
			s.Errorf("a page holds %d versions, want at most %d", len(page.Versions), pageSize)
		}
		all = append(all, page.Versions...)
		if page.Truncated != (page.NextToken != "") {
			s.Errorf("Truncated = %v with the token %q", page.Truncated, page.NextToken)
		}
		if page.NextToken == "" {
			return all
		}
		opts.ContinueFrom = page.NextToken
	}
	s.Fatalf("ListVersions does not end after %d pages", maxPages)
	return nil
}

// expectHistory returns the entries of the key and stops the case when their
// number is not n.
func (s *suite) expectHistory(key string, n int) []common.VersionInfo {
	s.Helper()
	got := s.history(key)
	if len(got) != n {
		s.Fatalf("%q has the versions %q, want %d", key, ids(got), n)
	}
	for i := range got {
		if got[i].Key != key || got[i].VersionID == "" || got[i].Metadata == nil {
			s.Fatalf("incomplete entry of %q: %+v", key, got[i])
		}
		if i > 0 && got[i].IsLatest {
			s.Errorf("entry %d of %q is the latest", i, key)
		}
	}
	return got
}

func (s *suite) expectLatest(v *common.VersionInfo) {
	s.Helper()
	if !v.IsLatest || !v.NoncurrentSince.IsZero() {
		s.Errorf("newest entry = %+v, want the latest without NoncurrentSince", *v)
	}
}

func (s *suite) expectEarlier(v *common.VersionInfo) {
	s.Helper()
	if v.IsLatest || v.DeleteMarker || v.NoncurrentSince.IsZero() {
		s.Errorf("earlier entry = %+v, want an earlier version with NoncurrentSince", *v)
	}
}

func (s *suite) expectIDs(got []common.VersionInfo, want ...string) {
	s.Helper()
	if !slices.Equal(ids(got), want) {
		s.Errorf("version IDs = %q, want %q", ids(got), want)
	}
}

// expectCurrent checks the object the calls without a version ID see.
func (s *suite) expectCurrent(key, content, contentType string) {
	s.Helper()
	ctx := context.Background()
	r, err := s.store.GetWithContext(ctx, key)
	if err != nil {
		s.Fatalf("GetWithContext %q: %v", key, err)
	}
	s.expectContent(r, content)
	md, err := s.store.GetMetadata(ctx, key)
	if err != nil {
		s.Fatalf("GetMetadata %q: %v", key, err)
	}
	s.expectMetadata(md, content, contentType)
}

func (s *suite) expectVersion(key, versionID, content, contentType string) {
	s.Helper()
	ctx := context.Background()
	r, err := s.store.GetVersion(ctx, key, versionID)
	if err != nil {
		s.Fatalf("GetVersion %q %q: %v", key, versionID, err)
	}
	s.expectContent(r, content)
	md, err := s.store.GetVersionMetadata(ctx, key, versionID)
	if err != nil {
		s.Fatalf("GetVersionMetadata %q %q: %v", key, versionID, err)
	}
	s.expectMetadata(md, content, contentType)
	if md.VersionID != versionID {
		s.Errorf("version ID in the metadata = %q, want %q", md.VersionID, versionID)
	}
}

func (s *suite) expectContent(r io.ReadCloser, want string) {
	s.Helper()
	got, err := io.ReadAll(r)
	if err := errors.Join(err, r.Close()); err != nil {
		s.Fatalf("read: %v", err)
	}
	if string(got) != want {
		s.Errorf("content = %q, want %q", got, want)
	}
}

func (s *suite) expectMetadata(md *common.Metadata, content, contentType string) {
	s.Helper()
	if md.ContentType != contentType || md.Size != int64(len(content)) {
		s.Errorf("metadata = %+v, want the type %q and the size %d", *md, contentType, len(content))
	}
}

func (s *suite) expectNoObject(key string) {
	s.Helper()
	ctx := context.Background()
	if exists, err := s.store.Exists(ctx, key); err != nil || exists {
		s.Errorf("Exists of a deleted key = %v, %v", exists, err)
	}
	if _, err := s.store.GetWithContext(ctx, key); common.Classify(err) != common.CodeNotFound {
		s.Errorf("GetWithContext of a deleted key = %v, want not found", err)
	}
}

// expectRefused checks that reading, restoring and removing the version answer
// want. The store has no retention floor, so no removal is refused for one.
func (s *suite) expectRefused(key, versionID string, want error) {
	s.Helper()
	ctx := context.Background()
	if _, err := s.store.GetVersion(ctx, key, versionID); !errors.Is(err, want) {
		s.Errorf("GetVersion %q %q = %v, want %v", key, versionID, err, want)
	}
	if _, err := s.store.GetVersionMetadata(ctx, key, versionID); !errors.Is(err, want) {
		s.Errorf("GetVersionMetadata %q %q = %v, want %v", key, versionID, err, want)
	}
	if _, err := s.store.RestoreVersion(ctx, key, versionID); !errors.Is(err, want) {
		s.Errorf("RestoreVersion %q %q = %v, want %v", key, versionID, err, want)
	}
	if err := s.store.RemoveVersion(ctx, key, versionID); !errors.Is(err, want) {
		s.Errorf("RemoveVersion %q %q = %v, want %v", key, versionID, err, want)
	}
}

func ids(versions []common.VersionInfo) []string {
	out := make([]string, len(versions))
	for i := range versions {
		out[i] = versions[i].VersionID
	}
	return out
}
