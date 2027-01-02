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

package cli

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// pagedStore lists its objects by key in pages. It resumes by looking up the
// key the token names, and fails the test when that key is gone.
type pagedStore struct {
	*metadataStorage
	t          *testing.T
	pages      int
	archived   []string
	archiveErr error                                      // the answer of every conditional archive
	listed     func(page int, r *common.ListResult) error // changes a page, or fails it
}

// newPagedStore returns a store that holds an expired object under each key.
func newPagedStore(t *testing.T, keys ...string) *pagedStore {
	t.Helper()
	s := &pagedStore{metadataStorage: newMetadataStorage(), t: t}
	for _, key := range keys {
		s.data[key] = []byte("old")
		s.metadata[key] = &common.Metadata{Size: 3, LastModified: time.Now().Add(-48 * time.Hour)}
	}
	return s
}

func (s *pagedStore) keys() []string {
	keys := make([]string, 0, len(s.data))
	for key := range s.data {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (s *pagedStore) ListWithOptions(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	keys := s.keys()
	if opts.ContinueFrom != "" {
		at := slices.Index(keys, opts.ContinueFrom)
		if at < 0 {
			s.t.Errorf("the object %q was gone when the listing resumed from it", opts.ContinueFrom)
		}
		keys = keys[at+1:]
	}
	result := &common.ListResult{}
	if len(keys) > opts.MaxResults {
		keys = keys[:opts.MaxResults]
		result.Truncated = true
		result.NextToken = keys[len(keys)-1]
	}
	for _, key := range keys {
		result.Objects = append(result.Objects, &common.ObjectInfo{Key: key, Metadata: s.metadata[key]})
	}
	s.pages++
	if s.listed != nil {
		if err := s.listed(s.pages, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *pagedStore) ArchiveIfUnmodified(_ context.Context, key string, _ time.Time, _ common.Archiver) error {
	s.archived = append(s.archived, key)
	return s.archiveErr
}

func (s *pagedStore) command() *CommandContext {
	return &CommandContext{Storage: s, Config: &Config{Backend: BackendLocal}}
}

func deletePolicy(id, prefix string) common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: id, Prefix: prefix, Retention: time.Hour, Action: "delete"}
}
