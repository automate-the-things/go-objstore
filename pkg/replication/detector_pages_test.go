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
	"slices"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errTooManyPages = errors.New("asked for too many pages")

// pagedStorage answers each continuation token with a fixed page. It fails
// after ten calls, so a caller that loops ends with errTooManyPages.
type pagedStorage struct {
	*mockStorage
	pages map[string]*common.ListResult
	calls int
}

func (p *pagedStorage) ListWithOptions(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	p.calls++
	if p.calls > 10 {
		return nil, errTooManyPages
	}
	return p.pages[opts.ContinueFrom], nil
}

func testPage(key, next string, truncated bool) *common.ListResult {
	return &common.ListResult{
		Objects:   []*common.ObjectInfo{{Key: key, Metadata: &common.Metadata{Size: 1}}},
		NextToken: next,
		Truncated: truncated,
	}
}

func TestDetectChanges_StalledListing(t *testing.T) {
	tests := []struct {
		name  string
		pages map[string]*common.ListResult
		calls int
	}{
		{
			name: "repeated token",
			pages: map[string]*common.ListResult{
				"":  testPage("a", "a", true),
				"a": testPage("b", "a", true),
			},
			calls: 2,
		},
		{
			name:  "truncated without a token",
			pages: map[string]*common.ListResult{"": testPage("a", "", true)},
			calls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := &pagedStorage{mockStorage: newMockStorage(), pages: tt.pages}

			keys, err := NewChangeDetector(source, newMockStorage()).DetectChanges(context.Background(), "")
			if !errors.Is(err, ErrListingStalled) {
				t.Fatalf("DetectChanges error = %v, want ErrListingStalled", err)
			}
			if keys != nil {
				t.Errorf("DetectChanges keys = %v, want none", keys)
			}
			if source.calls != tt.calls {
				t.Errorf("source was listed %d times, want %d", source.calls, tt.calls)
			}
		})
	}
}

func TestDetectChanges_ReadsEveryPage(t *testing.T) {
	source := &pagedStorage{mockStorage: newMockStorage(), pages: map[string]*common.ListResult{
		"":  testPage("a", "a", true),
		"a": testPage("b", "b", true),
		"b": testPage("c", "", false),
	}}

	keys, err := NewChangeDetector(source, newMockStorage()).DetectChanges(context.Background(), "")
	if err != nil {
		t.Fatalf("DetectChanges: %v", err)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(keys, want) {
		t.Errorf("DetectChanges keys = %v, want %v", keys, want)
	}
}
