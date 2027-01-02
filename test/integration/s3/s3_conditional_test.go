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

//go:build integration && awss3

package s3

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	backend "github.com/jeremyhahn/go-objstore/pkg/s3"
	testcommon "github.com/jeremyhahn/go-objstore/test/integration/common"
)

// endpointStore returns the s3 backend for a bucket it creates on the
// emulator. extra is added to the settings.
func endpointStore(t *testing.T, bucket string, extra map[string]string) common.Storage {
	t.Helper()
	testcommon.CreateS3Bucket(t, bucket)
	settings := map[string]string{
		"bucket":         bucket,
		"region":         "us-east-1",
		"endpoint":       "http://floci:4566",
		"forcePathStyle": "true",
	}
	for k, v := range extra {
		settings[k] = v
	}
	st, err := factory.NewStorage("s3", settings, testcommon.Creds(t, "test", "test"))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// untypedStore shows the content type S3 gives to an object that was stored
// without one as no content type, which is what the shared suite expects.
type untypedStore struct {
	common.Storage
	common.ConditionalPutter
}

func (u untypedStore) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	md, err := u.Storage.GetMetadata(ctx, key)
	if err == nil && (md.ContentType == "binary/octet-stream" || md.ContentType == "application/octet-stream") {
		md.ContentType = ""
	}
	return md, err
}

func TestS3PutIfAbsent(t *testing.T) {
	n := 0
	conditionaltest.Run(t, func(t *testing.T) common.Storage {
		n++
		st := endpointStore(t, fmt.Sprintf("put-if-absent-%d", n), map[string]string{backend.ConditionalPutSetting: "true"})
		cp, ok := st.(common.ConditionalPutter)
		if !ok {
			t.Fatalf("%T does not implement common.ConditionalPutter", st)
		}
		return untypedStore{Storage: st, ConditionalPutter: cp}
	})
}

func TestS3PutIfAbsentUnstatedEndpoint(t *testing.T) {
	st := endpointStore(t, "put-if-absent-unstated", nil)
	cp, ok := st.(common.ConditionalPutter)
	if !ok {
		t.Fatalf("%T does not implement common.ConditionalPutter", st)
	}
	const key = "dir/key"
	err := cp.PutIfAbsent(context.Background(), key, strings.NewReader("body"), nil)
	if !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrNotSupported)
	}
	conditionaltest.RequireAbsent(t, st, key)
}
