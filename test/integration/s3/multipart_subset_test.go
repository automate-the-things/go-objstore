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

//go:build integration

package s3

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestS3_Multipart_CompleteSubset uploads the parts 1, 2 and 3 and completes the
// upload with 1 and 3. The object must hold the bytes of those two parts and
// nothing of part 2.
func TestS3_Multipart_CompleteSubset(t *testing.T) {
	st := newPatternStore(t, "objstore-s3-subset")
	mu, ok := st.(common.MultipartUploader)
	if !ok {
		t.Fatalf("s3 storage %T does not implement common.MultipartUploader", st)
	}

	const key = "multipart/subset.bin"
	ctx := context.Background()
	id, err := mu.InitiateMultipartUpload(ctx, key, nil)
	if err != nil {
		t.Fatalf("InitiateMultipartUpload failed: %v", err)
	}
	completed := false
	t.Cleanup(func() {
		if completed {
			_ = st.Delete(key)
			return
		}
		_ = mu.AbortMultipartUpload(ctx, key, id)
	})

	// Every part but the last has the minimum size of S3. The pattern differs
	// from block to block, so a part in the wrong place shows.
	payloads := make([][]byte, 0, 3)
	parts := make([]common.CompletedPart, 0, 3)
	for i, size := range []int64{common.MinPartSize, common.MinPartSize, 1 << 20} {
		off := int64(i) * common.MinPartSize
		payload, err := io.ReadAll(&patternReader{off: off, size: off + size})
		if err != nil {
			t.Fatal(err)
		}
		info, err := mu.UploadPart(ctx, key, id, i+1, bytes.NewReader(payload), size)
		if err != nil {
			t.Fatalf("UploadPart %d failed: %v", i+1, err)
		}
		payloads = append(payloads, payload)
		parts = append(parts, common.CompletedPart{PartNumber: info.PartNumber, ETag: info.ETag})
	}

	if err := mu.CompleteMultipartUpload(ctx, key, id, []common.CompletedPart{parts[0], parts[2]}); err != nil {
		t.Fatalf("CompleteMultipartUpload with the parts 1 and 3 failed: %v", err)
	}
	completed = true

	rc, err := st.Get(key)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("reading the object back failed after %d bytes: %v", len(got), err)
	}
	want := append(bytes.Clone(payloads[0]), payloads[2]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes that are not the parts 1 and 3, want %d bytes", len(got), len(want))
	}
}
