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

package objstore

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func TestFacade_GetRange(t *testing.T) {
	mem := initBucketFacade(t)
	ctx := context.Background()
	if err := mem.Put("dir/k", strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}

	for _, keyRef := range []string{"mem:dir/k", "dir/k"} {
		res, err := GetRange(ctx, keyRef, common.ByteRange{Offset: 2, Length: 3})
		if err != nil {
			t.Fatalf("%s: %v", keyRef, err)
		}
		got, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("%s: %v", keyRef, err)
		}
		if err := res.Body.Close(); err != nil {
			t.Errorf("%s: close: %v", keyRef, err)
		}
		if string(got) != "234" || res.Offset != 2 || res.Length != 3 || res.Size != 10 {
			t.Errorf("%s: %q, offset %d length %d size %d", keyRef, got, res.Offset, res.Length, res.Size)
		}
	}
}

func TestFacade_GetRange_Errors(t *testing.T) {
	initBucketFacade(t)
	ctx := context.Background()

	if _, err := GetRange(ctx, "mem:../k", common.ByteRange{}); common.Classify(err) != common.CodeInvalidArgument {
		t.Errorf("invalid key reference: err = %v", err)
	}
	if _, err := GetRange(ctx, "nosuch:k", common.ByteRange{}); !errors.Is(err, ErrBackendNotFound) {
		t.Errorf("unknown backend: err = %v, want ErrBackendNotFound", err)
	}
	if _, err := GetRange(ctx, "mem:k", common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("missing key: err = %v, want ErrKeyNotFound", err)
	}
}

func TestFacade_GetRangeUnsupportedBackend(t *testing.T) {
	initBucketFacade(t)
	res, err := GetRange(context.Background(), "plain:k", common.ByteRange{Length: 1})
	if !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("err = %v, want ErrNotSupported", err)
	}
	if res != nil {
		t.Errorf("result = %+v, want nil", res)
	}
}

func TestFacade_GetRangeEncryptedBackendRefused(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	mem := memory.New()
	if err := mem.Put("k", strings.NewReader("sealed")); err != nil {
		t.Fatal(err)
	}
	wrapped := common.NewEncryptedStorage(mem, stubEncrypterFactory{})
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"enc": wrapped}, DefaultBackend: "enc"}); err != nil {
		t.Fatal(err)
	}

	res, err := GetRange(context.Background(), "enc:k", common.ByteRange{Length: 1})
	if !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("err = %v, want ErrNotSupported", err)
	}
	if res != nil {
		t.Errorf("result = %+v, want nil", res)
	}
}
