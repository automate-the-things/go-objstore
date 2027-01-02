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
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	testcommon "github.com/jeremyhahn/go-objstore/test/integration/common"
)

func TestS3_RangeRead(t *testing.T) {
	bucket := "objstore-s3-range"
	testcommon.CreateS3Bucket(t, bucket)

	storagetest.RunRangeRead(t, func(t *testing.T) common.Storage {
		st, err := factory.NewStorage("s3", map[string]string{
			"bucket":         bucket,
			"region":         "us-east-1",
			"endpoint":       "http://floci:4566",
			"forcePathStyle": "true",
		}, testcommon.Creds(t, "test", "test"))
		if err != nil {
			t.Fatal(err)
		}
		return st
	})
}
