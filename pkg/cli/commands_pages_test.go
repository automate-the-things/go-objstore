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
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

var errTooManyPages = errors.New("asked for too many pages")

// listPages answers each continuation token with a fixed page. It fails after
// ten calls, so a caller that loops ends with errTooManyPages.
type listPages struct {
	pages    map[string]*common.ListResult
	prefixes []string
}

func (p *listPages) list(opts *common.ListOptions) (*common.ListResult, error) {
	p.prefixes = append(p.prefixes, opts.Prefix)
	if len(p.prefixes) > 10 {
		return nil, errTooManyPages
	}
	return p.pages[opts.ContinueFrom], nil
}

type pagedStorage struct {
	*mockStorage
	listPages
}

func (s *pagedStorage) ListWithOptions(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	return s.list(opts)
}

type pagedClient struct {
	mockClient
	listPages
}

func (c *pagedClient) List(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	return c.list(opts)
}

func testPage(key, next string, truncated bool) *common.ListResult {
	return &common.ListResult{
		Objects: []*common.ObjectInfo{{
			Key:      key,
			Metadata: &common.Metadata{Size: 1, LastModified: time.Now().Add(-48 * time.Hour)},
		}},
		NextToken: next,
		Truncated: truncated,
	}
}

func threePages() map[string]*common.ListResult {
	return map[string]*common.ListResult{
		"":    testPage("p/a", "p/a", true),
		"p/a": testPage("p/b", "p/b", true),
		"p/b": testPage("p/c", "", false),
	}
}

func stalledPages() map[string]map[string]*common.ListResult {
	return map[string]map[string]*common.ListResult{
		"repeated token": {
			"":    testPage("p/a", "p/a", true),
			"p/a": testPage("p/b", "p/a", true),
		},
		"truncated without a token": {
			"": testPage("p/a", "", true),
		},
	}
}

// pagedContexts returns a context on a local store and one on a remote client
// that both answer with pages.
func pagedContexts(pages map[string]*common.ListResult) map[string]struct {
	cmd  *CommandContext
	list *listPages
} {
	storage := &pagedStorage{mockStorage: newMockStorage(), listPages: listPages{pages: pages}}
	remote := &pagedClient{listPages: listPages{pages: pages}}
	return map[string]struct {
		cmd  *CommandContext
		list *listPages
	}{
		"local":  {&CommandContext{Storage: storage}, &storage.listPages},
		"remote": {&CommandContext{Client: remote}, &remote.listPages},
	}
}

func TestListCommand_ReadsEveryPage(t *testing.T) {
	for name, tc := range pagedContexts(threePages()) {
		t.Run(name, func(t *testing.T) {
			objects, err := tc.cmd.ListCommand("p/")
			if err != nil {
				t.Fatalf("ListCommand: %v", err)
			}
			var keys []string
			for _, obj := range objects {
				keys = append(keys, obj.Key)
			}
			if want := []string{"p/a", "p/b", "p/c"}; !slices.Equal(keys, want) {
				t.Errorf("ListCommand keys = %v, want %v", keys, want)
			}
			if want := []string{"p/", "p/", "p/"}; !slices.Equal(tc.list.prefixes, want) {
				t.Errorf("listed prefixes = %q, want %q", tc.list.prefixes, want)
			}
		})
	}
}

func TestListCommand_StalledListing(t *testing.T) {
	for stall, pages := range stalledPages() {
		for name, tc := range pagedContexts(pages) {
			t.Run(name+"/"+stall, func(t *testing.T) {
				objects, err := tc.cmd.ListCommand("")
				if !errors.Is(err, replication.ErrListingStalled) {
					t.Fatalf("ListCommand error = %v, want ErrListingStalled", err)
				}
				if objects != nil {
					t.Errorf("ListCommand objects = %v, want none", objects)
				}
			})
		}
	}
}

func deletePolicy() []common.LifecyclePolicy {
	return []common.LifecyclePolicy{{ID: "old", Prefix: "p/", Retention: 24 * time.Hour, Action: "delete"}}
}

func newPagedStorage(pages map[string]*common.ListResult) *pagedStorage {
	storage := &pagedStorage{mockStorage: newMockStorage(), listPages: listPages{pages: pages}}
	for _, key := range []string{"p/a", "p/b", "p/c"} {
		storage.data[key] = []byte("x")
	}
	return storage
}

func TestApplyLocalPolicies_ReadsEveryPage(t *testing.T) {
	storage := newPagedStorage(threePages())

	if err := (&CommandContext{Storage: storage}).applyLocalPolicies(deletePolicy()); err != nil {
		t.Fatalf("applyLocalPolicies: %v", err)
	}
	if len(storage.data) != 0 {
		t.Errorf("%d objects left after the delete policy, want 0", len(storage.data))
	}
}

func TestApplyLocalPolicies_StalledListingChangesNothing(t *testing.T) {
	for stall, pages := range stalledPages() {
		t.Run(stall, func(t *testing.T) {
			storage := newPagedStorage(pages)

			err := (&CommandContext{Storage: storage}).applyLocalPolicies(deletePolicy())
			if !errors.Is(err, replication.ErrListingStalled) {
				t.Fatalf("applyLocalPolicies error = %v, want ErrListingStalled", err)
			}
			if len(storage.data) != 3 {
				t.Errorf("%d objects left, want 3", len(storage.data))
			}
		})
	}
}
