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

//go:build awss3

package s3

import (
	"context"
	"net/url"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// S3 URL-decodes the copy source, so what UpdateMetadata sends must decode to
// the bucket and key, on the single copy and on every part copy.
func TestS3_UpdateMetadata_CopySourceIsEscaped(t *testing.T) {
	sizes := map[string]int64{"small": 1024, "over 5 GiB": maxCopyObjectSize + 1}
	for name, size := range sizes {
		for _, key := range []string{"a%2Fb", "a b+c.txt", "dir/ü"} {
			t.Run(name+"/"+key, func(t *testing.T) {
				fake := newPartCopyFake(size)
				s := &S3{svc: fake, bucket: "test-bucket"}
				if err := s.UpdateMetadata(context.Background(), key, nil); err != nil {
					t.Fatalf("UpdateMetadata: %v", err)
				}

				var sources []string
				if size > maxCopyObjectSize {
					for _, p := range fake.parts {
						sources = append(sources, aws.ToString(p.CopySource))
					}
				} else if fake.copyObjectInput != nil {
					sources = append(sources, aws.ToString(fake.copyObjectInput.CopySource))
				}
				if len(sources) == 0 {
					t.Fatal("no copy was sent")
				}
				for _, source := range sources {
					// QueryUnescape reads a bare "+" as a space, the strictest
					// decoding a server applies.
					got, err := url.QueryUnescape(source)
					if err != nil {
						t.Fatalf("copy source %q does not decode: %v", source, err)
					}
					if want := "test-bucket/" + key; got != want {
						t.Fatalf("copy source %q decodes to %q, want %q", source, got, want)
					}
				}
			})
		}
	}
}
