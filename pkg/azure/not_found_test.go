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

//go:build azureblob

package azure

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// missingBlobAzure returns an Azure whose every blob read answers BlobNotFound.
func missingBlobAzure() *Azure {
	return &Azure{container: &mockContainerEnhanced{
		newBlockBlobFn: func(string) BlobAPI {
			return &mockBlob{readFn: func(context.Context) (io.ReadCloser, error) {
				return nil, &fakeStorageError{code: azblob.ServiceCodeBlobNotFound}
			}}
		},
	}}
}

func TestAzure_Get_MissingKeyIsErrKeyNotFound(t *testing.T) {
	_, err := missingBlobAzure().Get("missing")
	if !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("expected common.ErrKeyNotFound, got %v", err)
	}
}

func TestAzure_GetWithContext_MissingKeyIsErrKeyNotFound(t *testing.T) {
	_, err := missingBlobAzure().GetWithContext(context.Background(), "missing")
	if !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("expected common.ErrKeyNotFound, got %v", err)
	}
}

// A delete of a missing blob is common.ErrKeyNotFound. Any other error, such as
// a missing container, is returned as it is.
func TestAzure_Delete_MissingKeyIsErrKeyNotFound(t *testing.T) {
	oldDelete := azureDeleteFn
	t.Cleanup(func() { azureDeleteFn = oldDelete })
	u, err := url.Parse("https://account.blob.core.windows.net/container")
	if err != nil {
		t.Fatal(err)
	}
	pipeline := azblob.NewPipeline(azblob.NewAnonymousCredential(), azblob.PipelineOptions{})
	a := &Azure{container: containerWrapper{azblob.NewContainerURL(*u, pipeline)}}
	for name, remove := range map[string]func(string) error{
		"Delete":            a.Delete,
		"DeleteWithContext": func(key string) error { return a.DeleteWithContext(t.Context(), key) },
	} {
		t.Run(name, func(t *testing.T) {
			answer := &fakeStorageError{code: azblob.ServiceCodeBlobNotFound}
			azureDeleteFn = func(context.Context, azblob.BlockBlobURL) error { return answer }
			err := remove("logs/missing")
			if !errors.Is(err, common.ErrKeyNotFound) {
				t.Fatalf("expected common.ErrKeyNotFound, got %v", err)
			}
			if !strings.Contains(err.Error(), "logs/missing") {
				t.Errorf("the error does not name the key: %v", err)
			}
			var provider azblob.StorageError
			if !errors.As(err, &provider) || provider.ServiceCode() != azblob.ServiceCodeBlobNotFound {
				t.Errorf("the error does not hold the storage error: %v", err)
			}

			answer = &fakeStorageError{code: azblob.ServiceCodeContainerNotFound}
			if err := remove("logs/missing"); !errors.Is(err, answer) || errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("expected the container error alone, got %v", err)
			}
		})
	}
}
