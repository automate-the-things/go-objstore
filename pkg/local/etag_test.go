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

package local

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestETagChangesWithinOneSecond writes objects of one size back to back, so
// many writes share a second and some share a clock tick of the filesystem.
func TestETagChangesWithinOneSecond(t *testing.T) {
	const writes = 20
	ctx := context.Background()

	put := func(t *testing.T, l *Local) {
		if err := l.PutWithContext(ctx, "k", strings.NewReader("data")); err != nil {
			t.Fatal(err)
		}
	}
	complete := func(t *testing.T, l *Local) {
		id, err := l.InitiateMultipartUpload(ctx, "k", nil)
		if err != nil {
			t.Fatal(err)
		}
		info, err := l.UploadPart(ctx, "k", id, 1, strings.NewReader("data"), 4)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.CompleteMultipartUpload(ctx, "k", id, []common.CompletedPart{{PartNumber: 1, ETag: info.ETag}}); err != nil {
			t.Fatal(err)
		}
	}

	for name, write := range map[string]func(*testing.T, *Local){"put": put, "multipart": complete} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			seen := map[string]bool{}
			for range writes {
				write(t, l)
				md, err := l.GetMetadata(ctx, "k")
				if err != nil {
					t.Fatal(err)
				}
				if seen[md.ETag] {
					t.Fatalf("ETag %q returned for two writes", md.ETag)
				}
				seen[md.ETag] = true

				if got := listedETag(t, l); got != md.ETag {
					t.Fatalf("listed ETag = %q, stored ETag = %q", got, md.ETag)
				}
			}

			// Without the sidecar the ETag is built from the file, and is
			// the one the write stored.
			md, err := l.GetMetadata(ctx, "k")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "k"+metadataSuffix)); err != nil {
				t.Fatal(err)
			}
			if got := listedETag(t, l); got != md.ETag {
				t.Errorf("ETag from the file = %q, stored ETag = %q", got, md.ETag)
			}

			// The content did not change, so a metadata update keeps it too.
			if err := l.UpdateMetadata(ctx, "k", &common.Metadata{ContentType: "text/plain"}); err != nil {
				t.Fatal(err)
			}
			if got := listedETag(t, l); got != md.ETag {
				t.Errorf("ETag after a metadata update = %q, want %q", got, md.ETag)
			}
		})
	}
}

func listedETag(t *testing.T, l *Local) string {
	t.Helper()
	res, err := l.ListWithOptions(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Objects) != 1 {
		t.Fatalf("listed %d objects, want 1", len(res.Objects))
	}
	return res.Objects[0].Metadata.ETag
}
