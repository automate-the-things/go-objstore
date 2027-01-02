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

package versiontest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// fault names the one rule of the contract a fake breaks.
type fault string

const (
	noFault           fault = ""
	onByDefault       fault = "versioning is on by default"
	dropOnPut         fault = "a put drops the earlier version"
	dropOnDelete      fault = "a delete drops the earlier version"
	noMarkerOnDelete  fault = "a delete leaves no marker"
	dropOnSwitch      fault = "the switch drops the version stored before it"
	dropOnSuspend     fault = "suspending drops the earlier versions"
	issuesSuspended   fault = "a suspended store goes on issuing version IDs"
	renamesSuspended  fault = "a suspended store gives the replaced entry a new ID"
	dropsSuspended    fault = "a put on a suspended store drops the earlier versions"
	returnsToOff      fault = "the state returns to off"
	keepsCallerID     fault = "a put keeps the version ID of the caller"
	restoresNothing   fault = "a restore changes nothing"
	restoresNoMeta    fault = "a restore loses the metadata"
	reusesSourceID    fault = "a restore gives the copy the ID of its source"
	hidesCopy         fault = "the copy of a restore cannot be read by its ID"
	hidesSource       fault = "the source of a restore cannot be read any more"
	answersCurrent    fault = "an unknown version reads the current object"
	oldestFirst       fault = "the list starts with the oldest version"
	endlessPages      fault = "the list never ends"
	noNoncurrentSince fault = "an earlier version has no NoncurrentSince"
	removesUnknown    fault = "removing an unknown version answers no error"
	removesNewest     fault = "a refused removal takes the newest version away"
)

type entry struct {
	info common.VersionInfo
	data []byte
}

// fakeStore keeps versions in memory. It has the calls the suite uses; any
// other call of Storage panics.
type fakeStore struct {
	common.Storage
	fault   fault
	state   common.VersioningState
	lastID  map[string]int     // by key, or only "" when the keys share the numbers
	history map[string][]entry // by key, newest first
	hidden  string             // an ID that answers as unknown
	renamed map[string]bool    // by key, set by the first put of renamesSuspended

	// perKey numbers the versions of each key from 1, so that two keys have
	// the same IDs.
	perKey bool
}

func newFake(f fault) *fakeStore {
	s := &fakeStore{fault: f, state: common.VersioningOff, lastID: map[string]int{}, history: map[string][]entry{}, renamed: map[string]bool{}}
	if f == onByDefault {
		s.state = common.VersioningEnabled
	}
	return s
}

// push makes e the newest entry of the key, as the state says.
func (f *fakeStore) push(key string, e entry) string {
	id := common.NullVersionID
	suspended := f.state == common.VersioningSuspended
	if f.state == common.VersioningEnabled || suspended && (f.fault == issuesSuspended || f.fault == renamesSuspended) {
		counter := ""
		if f.perKey {
			counter = key
		}
		f.lastID[counter]++
		id = "v" + strconv.Itoa(f.lastID[counter])
	}
	e.info.Key, e.info.VersionID = key, id
	if f.fault != keepsCallerID || e.info.Metadata.VersionID == "" {
		e.info.Metadata.VersionID = id
	}

	old := f.history[key]
	if id == common.NullVersionID {
		old = slices.DeleteFunc(old, func(o entry) bool { return o.info.VersionID == id })
	}
	if suspended && f.fault == renamesSuspended {
		if f.renamed[key] {
			old = old[1:]
		}
		f.renamed[key] = true
	}
	if f.state == common.VersioningOff || suspended && f.fault == dropsSuspended {
		old = nil
	}
	f.retire(old)
	f.history[key] = append([]entry{e}, old...)
	return id
}

// retire marks the newest of the entries as replaced or deleted.
func (f *fakeStore) retire(entries []entry) {
	if len(entries) > 0 && entries[0].info.NoncurrentSince.IsZero() && f.fault != noNoncurrentSince {
		entries[0].info.NoncurrentSince = time.Now()
	}
}

func (f *fakeStore) PutWithMetadata(_ context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	b, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	if f.fault == dropOnPut {
		delete(f.history, key)
	}
	md := *metadata
	md.Size, md.LastModified = int64(len(b)), time.Now()
	f.push(key, entry{info: common.VersionInfo{Metadata: &md}, data: b})
	return nil
}

func (f *fakeStore) DeleteWithContext(_ context.Context, key string) error {
	switch {
	case f.state == common.VersioningOff:
		delete(f.history, key)
	case f.fault == noMarkerOnDelete:
		f.retire(f.history[key])
	default:
		if f.fault == dropOnDelete {
			delete(f.history, key)
		}
		md := &common.Metadata{LastModified: time.Now()}
		f.push(key, entry{info: common.VersionInfo{DeleteMarker: true, Metadata: md}})
	}
	return nil
}

// current returns the current object of the key.
func (f *fakeStore) current(key string) (entry, error) {
	h := f.history[key]
	if len(h) == 0 || h[0].info.DeleteMarker || !h[0].info.NoncurrentSince.IsZero() {
		return entry{}, common.ErrKeyNotFound
	}
	return h[0], nil
}

func (f *fakeStore) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	e, err := f.current(key)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(e.data)), nil
}

func (f *fakeStore) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	e, err := f.current(key)
	return e.info.Metadata, err
}

func (f *fakeStore) Exists(_ context.Context, key string) (bool, error) {
	_, err := f.current(key)
	return err == nil, nil
}

func (f *fakeStore) Versioning(context.Context) (common.VersioningState, error) {
	return f.state, nil
}

func (f *fakeStore) SetVersioning(_ context.Context, state common.VersioningState) error {
	if f.fault == returnsToOff && state == common.VersioningOff {
		f.state = state
		return nil
	}
	if state != common.VersioningEnabled && state != common.VersioningSuspended {
		return fmt.Errorf("%w: state %q", common.ErrInvalidArgument, state)
	}
	if f.fault == dropOnSwitch && f.state == common.VersioningOff {
		clear(f.history)
	}
	if f.fault == dropOnSuspend && state == common.VersioningSuspended {
		for key, h := range f.history {
			f.history[key] = h[:1]
		}
	}
	f.state = state
	return nil
}

// ListVersions uses the offset of the next entry as its token.
func (f *fakeStore) ListVersions(_ context.Context, opts *common.ListVersionsOptions) (*common.ListVersionsResult, error) {
	keys := make([]string, 0, len(f.history))
	for key := range f.history {
		if strings.HasPrefix(key, opts.Prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var all []common.VersionInfo
	for _, key := range keys {
		var infos []common.VersionInfo
		for i, e := range f.history[key] {
			e.info.IsLatest = i == 0 && e.info.NoncurrentSince.IsZero()
			infos = append(infos, e.info)
		}
		if f.fault == oldestFirst {
			slices.Reverse(infos)
		}
		all = append(all, infos...)
	}

	start := 0
	if opts.ContinueFrom != "" {
		n, err := strconv.Atoi(opts.ContinueFrom)
		if err != nil {
			return nil, err
		}
		start = n
	}
	if f.fault == endlessPages {
		return &common.ListVersionsResult{NextToken: "0", Truncated: true}, nil
	}
	end := min(start+opts.MaxResults, len(all))
	res := &common.ListVersionsResult{Versions: all[start:end]}
	if end < len(all) {
		res.NextToken, res.Truncated = strconv.Itoa(end), true
	}
	return res, nil
}

// version returns one version that has content.
func (f *fakeStore) version(key, versionID string) (entry, error) {
	if f.fault == answersCurrent {
		return f.current(key)
	}
	if versionID == "" {
		return entry{}, fmt.Errorf("%w: empty version ID", common.ErrInvalidArgument)
	}
	if versionID == f.hidden {
		return entry{}, common.ErrVersionNotFound
	}
	for _, e := range f.history[key] {
		if e.info.VersionID == versionID && !e.info.DeleteMarker {
			return e, nil
		}
	}
	return entry{}, common.ErrVersionNotFound
}

func (f *fakeStore) GetVersion(_ context.Context, key, versionID string) (io.ReadCloser, error) {
	e, err := f.version(key, versionID)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(e.data)), nil
}

func (f *fakeStore) GetVersionMetadata(_ context.Context, key, versionID string) (*common.Metadata, error) {
	e, err := f.version(key, versionID)
	return e.info.Metadata, err
}

func (f *fakeStore) RestoreVersion(_ context.Context, key, versionID string) (string, error) {
	e, err := f.version(key, versionID)
	if err != nil || f.fault == restoresNothing {
		return versionID, err
	}
	md := *e.info.Metadata
	if f.fault == restoresNoMeta {
		md = common.Metadata{Size: md.Size}
	}
	id := f.push(key, entry{info: common.VersionInfo{Metadata: &md}, data: e.data})
	switch f.fault {
	case reusesSourceID:
		f.history[key][0].info.VersionID, md.VersionID = versionID, versionID
		return versionID, nil
	case hidesCopy:
		f.hidden = id
	case hidesSource:
		f.hidden = versionID
	}
	return id, nil
}

// RemoveVersion removes a version or a delete marker. The fake has no retention
// floor. When the latest entry goes, the one before it becomes the latest.
func (f *fakeStore) RemoveVersion(_ context.Context, key, versionID string) error {
	h := f.history[key]
	i := slices.IndexFunc(h, func(e entry) bool { return e.info.VersionID == versionID })
	if versionID == "" || i < 0 {
		if f.fault == removesNewest && len(h) > 0 {
			f.history[key] = h[1:]
		}
		switch {
		case f.fault == removesUnknown:
			return nil
		case versionID == "":
			return fmt.Errorf("%w: empty version ID", common.ErrInvalidArgument)
		default:
			return common.ErrVersionNotFound
		}
	}
	latest := i == 0 && h[0].info.NoncurrentSince.IsZero()
	h = slices.Delete(h, i, i+1)
	if latest && len(h) > 0 {
		h[0].info.NoncurrentSince = time.Time{}
	}
	f.history[key] = h
	return nil
}

// recorder is a reporter that keeps the failures of a case.
type recorder struct {
	failures []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

// failedCases runs every case against its own store and returns the names of
// the cases that fail.
func failedCases(open func() common.Storage, opts ...Option) []string {
	var failed []string
	for _, c := range cases() {
		r := &recorder{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.run(newSuite(r, open(), opts...))
		}()
		<-done
		if len(r.failures) > 0 {
			failed = append(failed, c.name)
		}
	}
	return failed
}

func TestRunPassesOnFake(t *testing.T) {
	t.Run("with delete markers", func(t *testing.T) {
		Run(t, func(*testing.T) common.Storage { return newFake(noFault) })
	})
	t.Run("without delete markers", func(t *testing.T) {
		Run(t, func(*testing.T) common.Storage { return newFake(noMarkerOnDelete) }, WithoutDeleteMarkers())
	})
	t.Run("numbered per key", func(t *testing.T) {
		Run(t, func(*testing.T) common.Storage {
			f := newFake(noFault)
			f.perKey = true
			return f
		})
	})
}

// A fake that breaks one rule fails the case that holds the rule.
func TestSuiteFailsOnBrokenRule(t *testing.T) {
	tests := []struct {
		fault fault
		want  string
	}{
		{onByDefault, "off by default"},
		{dropOnPut, "replaced object"},
		{keepsCallerID, "replaced object"},
		{restoresNothing, "replaced object"},
		{restoresNoMeta, "replaced object"},
		{reusesSourceID, "replaced object"},
		{reusesSourceID, "deleted object"},
		{reusesSourceID, "stored before the switch"},
		{hidesCopy, "replaced object"},
		{hidesSource, "replaced object"},
		{oldestFirst, "replaced object"},
		{endlessPages, "replaced object"},
		{noNoncurrentSince, "replaced object"},
		{dropOnDelete, "deleted object"},
		{noMarkerOnDelete, "deleted object"},
		{dropOnSwitch, "stored before the switch"},
		{dropOnSuspend, "suspending removes nothing"},
		{issuesSuspended, "suspending removes nothing"},
		{renamesSuspended, "suspending removes nothing"},
		{dropsSuspended, "suspending removes nothing"},
		{returnsToOff, "state never returns to off"},
		{answersCurrent, "unknown version"},
		{removesUnknown, "unknown version"},
		{removesNewest, "unknown version"},
	}
	for _, tt := range tests {
		t.Run(tt.want+": "+string(tt.fault), func(t *testing.T) {
			failed := failedCases(func() common.Storage { return newFake(tt.fault) })
			if !slices.Contains(failed, tt.want) {
				t.Errorf("failed cases = %q, want %q among them", failed, tt.want)
			}
		})
	}
}

// A removal on the fake takes away the one version it names, and the version
// before the latest becomes the current object again.
func TestFakeRemovesVersion(t *testing.T) {
	s := newSuite(t, newFake(noFault))
	s.switchTo(common.VersioningEnabled)
	s.put(testKey, firstContent, firstType)
	s.put(testKey, secondContent, secondType)
	got := ids(s.expectHistory(testKey, 2))
	if err := s.store.RemoveVersion(context.Background(), testKey, got[0]); err != nil {
		t.Fatalf("RemoveVersion: %v", err)
	}
	s.expectRefused(testKey, got[0], common.ErrVersionNotFound)
	s.expectIDs(s.expectHistory(testKey, 1), got[1])
	s.expectCurrent(testKey, firstContent, firstType)
}

// plainStore is a Storage without the capability.
type plainStore struct{ common.Storage }

func TestSuiteFailsWithoutCapability(t *testing.T) {
	failed := failedCases(func() common.Storage { return plainStore{} })
	if len(failed) != len(cases()) {
		t.Errorf("failed cases = %q, want all", failed)
	}
}
