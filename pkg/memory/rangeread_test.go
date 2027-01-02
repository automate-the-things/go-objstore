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

package memory

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestRangeRead(t *testing.T) {
	storagetest.RunRangeRead(t, func(t *testing.T) common.Storage { return New() })
}

// TestRangeRead_ReusedMetadata checks that an object keeps its own ETag and
// size when the caller uses one Metadata value for several calls.
func TestRangeRead_ReusedMetadata(t *testing.T) {
	ctx := context.Background()
	shared := &common.Metadata{Custom: map[string]string{"owner": "first"}}
	tests := []struct {
		name  string
		write func(m *Memory) error // gives "first" the metadata shared
	}{
		{"put", func(m *Memory) error {
			return m.PutWithMetadata(ctx, "first", strings.NewReader("12345"), shared)
		}},
		{"UpdateMetadata", func(m *Memory) error {
			if err := m.Put("first", strings.NewReader("12345")); err != nil {
				return err
			}
			return m.UpdateMetadata(ctx, "first", shared)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := New().(*Memory)
			shared.Custom["owner"] = "first"
			if err := tt.write(m); err != nil {
				t.Fatal(err)
			}
			want := shared.ETag
			shared.Custom["owner"] = "second"
			if err := m.PutWithMetadata(ctx, "second", strings.NewReader("1234567890"), shared); err != nil {
				t.Fatal(err)
			}

			res, err := m.GetRange(ctx, "first", common.ByteRange{})
			if err != nil {
				t.Fatal(err)
			}
			if want == "" || res.ETag != want || res.Size != 5 {
				t.Errorf("size %d ETag %q, want 5 and %q", res.Size, res.ETag, want)
			}
			md, err := m.GetMetadata(ctx, "first")
			if err != nil {
				t.Fatal(err)
			}
			if md.ETag != want || md.Size != 5 || md.Custom["owner"] != "first" {
				t.Errorf("metadata = %+v, want size 5, ETag %q and owner first", md, want)
			}
		})
	}
}

// TestRangeRead_MetadataSharedByWriters checks that the size and the ETag of an
// object are the ones of its bytes when several goroutines write objects of
// different sizes with one Metadata value.
func TestRangeRead_MetadataSharedByWriters(t *testing.T) {
	const writers, rounds = 8, 50
	ctx := context.Background()
	m := New().(*Memory)
	shared := &common.Metadata{Custom: map[string]string{"owner": "all"}}
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			key := fmt.Sprintf("k%d", i)
			for range rounds {
				if err := m.PutWithMetadata(ctx, key, bytes.NewReader(make([]byte, i+1)), shared); err != nil {
					t.Error(err)
				}
				if err := m.UpdateMetadata(ctx, key, shared); err != nil {
					t.Error(err)
				}
				if err := m.PutWithMetadata(ctx, key, bytes.NewReader(make([]byte, i+1)), shared); err != nil {
					t.Error(err)
				}
				res, err := m.GetRange(ctx, key, common.ByteRange{})
				if err != nil {
					t.Error(err)
					continue
				}
				if want := int64(i + 1); res.Size != want || !strings.HasSuffix(res.ETag, fmt.Sprintf("-%d", want)) {
					t.Errorf("%s: size %d ETag %q, want those of %d bytes", key, res.Size, res.ETag, want)
				}
				_ = res.Body.Close()
			}
		})
	}
	wg.Wait()
}
