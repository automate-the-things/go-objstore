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

//go:build gcpstorage

package gcs

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestGCS_FailedPutKeepsObject: the writer of the fake service, like the one
// of the real client, stores what it was given on Close unless its context is
// canceled. A source that fails after some bytes must not replace the object.
func TestGCS_FailedPutKeepsObject(t *testing.T) {
	const (
		bucket = "bucket-one"
		key    = "dir/key"
		before = "the old bytes"
		after  = "the new bytes"
	)
	errSource := errors.New("source failed")

	for _, put := range []struct {
		name string
		call func(g *GCS, data io.Reader) error
	}{
		{"Put", func(g *GCS, data io.Reader) error {
			return g.Put(key, data)
		}},
		{"PutWithContext", func(g *GCS, data io.Reader) error {
			return g.PutWithContext(context.Background(), key, data)
		}},
		{"PutWithMetadata", func(g *GCS, data io.Reader) error {
			return g.PutWithMetadata(context.Background(), key, data, &common.Metadata{ContentType: "text/plain"})
		}},
	} {
		for _, tt := range []struct {
			name   string
			source io.Reader
			err    error
			want   string
		}{
			{"source fails", io.MultiReader(strings.NewReader(after[:7]), iotest.ErrReader(errSource)), errSource, before},
			{"source succeeds", strings.NewReader(after), nil, after},
		} {
			t.Run(put.name+"/"+tt.name, func(t *testing.T) {
				st := newSvcStore(bucket)
				st.buckets[bucket].objects[key] = &svcObj{data: []byte(before)}
				g := &GCS{client: st.client(), bucket: bucket}

				if err := put.call(g, tt.source); !errors.Is(err, tt.err) {
					t.Errorf("error = %v, want %v", err, tt.err)
				}
				obj, ok := st.object(bucket, key)
				if !ok {
					t.Fatal("the object is gone")
				}
				if got := string(obj.data); got != tt.want {
					t.Errorf("stored %q, want %q", got, tt.want)
				}
			})
		}
	}
}
