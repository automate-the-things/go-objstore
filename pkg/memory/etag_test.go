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
	"context"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestETagChangesWithinOneSecond writes objects of one size back to back, so
// all writes share a second.
func TestETagChangesWithinOneSecond(t *testing.T) {
	const writes = 20
	ctx := context.Background()

	put := func(t *testing.T, m *Memory) {
		if err := m.PutWithContext(ctx, "k", strings.NewReader("data")); err != nil {
			t.Fatal(err)
		}
	}
	complete := func(t *testing.T, m *Memory) {
		id, err := m.InitiateMultipartUpload(ctx, "k", nil)
		if err != nil {
			t.Fatal(err)
		}
		info, err := m.UploadPart(ctx, "k", id, 1, strings.NewReader("data"), 4)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.CompleteMultipartUpload(ctx, "k", id, []common.CompletedPart{{PartNumber: 1, ETag: info.ETag}}); err != nil {
			t.Fatal(err)
		}
	}

	for name, write := range map[string]func(*testing.T, *Memory){"put": put, "multipart": complete} {
		t.Run(name, func(t *testing.T) {
			m, ok := New().(*Memory)
			if !ok {
				t.Fatal("New() is not a *Memory")
			}
			seen := map[string]bool{}
			for range writes {
				write(t, m)
				md, err := m.GetMetadata(ctx, "k")
				if err != nil {
					t.Fatal(err)
				}
				if seen[md.ETag] {
					t.Fatalf("ETag %q returned for two writes", md.ETag)
				}
				seen[md.ETag] = true

				res, err := m.ListWithOptions(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Objects) != 1 || res.Objects[0].Metadata.ETag != md.ETag {
					t.Fatalf("listing = %+v, want one object with ETag %q", res.Objects, md.ETag)
				}
			}
		})
	}
}
