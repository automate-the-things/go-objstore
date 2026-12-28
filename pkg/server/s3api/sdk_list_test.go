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

package s3api

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestSDKClient_ListV1(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		want := []string{"a b+c", "a.txt", "a/1", "a/2", "b&c"}
		for _, key := range want {
			put(t, store, key, "body", nil)
		}
		client := sdkClient(t, newServer(t, m, nil).Server)
		list := func(in s3.ListObjectsInput) *s3.ListObjectsOutput {
			t.Helper()
			in.Bucket = aws.String("bucket")
			page, err := client.ListObjects(t.Context(), &in)
			if err != nil {
				t.Fatalf("ListObjects: %v", err)
			}
			return page
		}

		var got []string
		in := s3.ListObjectsInput{MaxKeys: aws.Int32(2)}
		count := 0
		for more := true; more && count < 10; count++ {
			page := list(in)
			for _, object := range page.Contents {
				got = append(got, aws.ToString(object.Key))
				if aws.ToInt64(object.Size) != 4 || object.Owner == nil {
					t.Errorf("object = %+v", object)
				}
			}
			in.Marker, more = page.NextMarker, aws.ToBool(page.IsTruncated)
		}
		if count != 3 || !slices.Equal(got, want) {
			t.Errorf("%d pages list %q, want 3 with %q", count, got, want)
		}

		page := list(s3.ListObjectsInput{Delimiter: aws.String("/"), Marker: aws.String("a"), EncodingType: types.EncodingTypeUrl})
		if len(page.Contents) != 3 || aws.ToString(page.Contents[0].Key) != "a%20b%2Bc" || page.EncodingType != types.EncodingTypeUrl ||
			len(page.CommonPrefixes) != 1 || aws.ToString(page.CommonPrefixes[0].Prefix) != "a/" {
			t.Errorf("encoded page = %+v", page)
		}
	})
}

func TestSDKClient_PagedList(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		want := []string{"a b+c", "a.txt", "a/1", "a/2", "b&c"}
		for _, key := range want {
			put(t, store, key, "body", nil)
		}
		client := sdkClient(t, newServer(t, m, nil).Server)
		pages := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: aws.String("bucket")},
			func(o *s3.ListObjectsV2PaginatorOptions) {
				o.Limit = 2
				o.StopOnDuplicateToken = true
			})
		var got []string
		count := 0
		for ; pages.HasMorePages(); count++ {
			page, err := pages.NextPage(t.Context())
			if err != nil {
				t.Fatalf("page %d: %v", count+1, err)
			}
			for _, object := range page.Contents {
				got = append(got, aws.ToString(object.Key))
				if aws.ToInt64(object.Size) != 4 || aws.ToString(object.ETag) == "" || object.LastModified == nil {
					t.Errorf("object = %+v", object)
				}
			}
		}
		if count != 3 || !slices.Equal(got, want) {
			t.Errorf("%d pages list %q, want 3 with %q", count, got, want)
		}
	})
}
