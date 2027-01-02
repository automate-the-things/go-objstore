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
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/Azure/azure-pipeline-go/pipeline"
	"github.com/Azure/azure-storage-blob-go/azblob"
)

// mapNotFound translates an Azure BlobNotFound storage error into an error
// wrapping common.ErrKeyNotFound and the storage error; all other errors are
// returned unchanged.
func mapNotFound(err error, key string) error {
	var stgErr azblob.StorageError
	if errors.As(err, &stgErr) && stgErr.ServiceCode() == azblob.ServiceCodeBlobNotFound {
		return fmt.Errorf("%w: %s: %w", common.ErrKeyNotFound, key, err)
	}
	return err
}

// metadataBlob is implemented by a blob whose upload carries the content type,
// the content encoding and the custom metadata. It is kept apart from BlobAPI so
// that a blob without it still serves objects without metadata.
type metadataBlob interface {
	UploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error
}

// UploadWithMetadata uploads the blob. Its metadata is part of the request that
// commits the blocks, so the blob never exists without it.
func (b blobWrapper) UploadWithMetadata(ctx context.Context, r io.Reader, headers azblob.BlobHTTPHeaders, metadata map[string]string) error {
	_, err := azblob.UploadStreamToBlockBlob(ctx, r, b.BlockBlobURL, azblob.UploadStreamToBlockBlobOptions{
		BlobHTTPHeaders: headers,
		Metadata:        metadata,
	})
	return err
}

// storedBytes is a pipeline whose answers hold the stored bytes. Without the
// header the HTTP client asks for gzip by itself and unpacks a blob that has this
// content encoding, which fails for an encrypted one.
type storedBytes struct{ pipeline.Pipeline }

func (p storedBytes) Do(ctx context.Context, method pipeline.Factory, request pipeline.Request) (pipeline.Response, error) {
	request.Header.Set("Accept-Encoding", "identity")
	return p.Pipeline.Do(ctx, method, request)
}

// metadataName matches the names that the service takes for custom metadata: a C#
// identifier, and only ASCII because the name is part of an HTTP header.
var metadataName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// blobMetadata returns custom metadata with the names in lower case, as
// GetMetadata gives them back: the service does not tell names apart by case. A
// name that the service refuses, and two names that differ only in case, are an
// error that wraps common.ErrInvalidArgument.
func blobMetadata(custom map[string]string) (map[string]string, error) {
	names := make(map[string]string, len(custom))
	for name, value := range custom {
		if !metadataName.MatchString(name) {
			return nil, fmt.Errorf("%w: azure does not take the metadata name %q: use ASCII letters, digits and underscores, with no digit first",
				common.ErrInvalidArgument, name)
		}
		lower := strings.ToLower(name)
		if _, ok := names[lower]; ok {
			return nil, fmt.Errorf("%w: azure does not tell two metadata names apart that are both %q in lower case",
				common.ErrInvalidArgument, lower)
		}
		names[lower] = value
	}
	return names, nil
}

// PutWithContext stores an object in the backend with context support.
func (a *Azure) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return a.PutWithMetadata(ctx, key, data, nil)
}

// PutWithMetadata stores an object with associated metadata. The content type,
// the content encoding and the custom metadata are part of the upload, so the
// object never exists without them. The names of custom metadata are stored in
// lower case. A name that the service does not take is refused before the upload
// with an error that wraps common.ErrInvalidArgument.
func (a *Azure) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if metadata == nil {
		metadata = &common.Metadata{}
	}
	custom, err := blobMetadata(metadata.Custom)
	if err != nil {
		return err
	}
	blob := a.container.NewBlockBlob(key)
	if len(custom) == 0 && metadata.ContentType == "" && metadata.ContentEncoding == "" {
		return blob.UploadFromReader(ctx, data)
	}
	uploader, ok := blob.(metadataBlob)
	if !ok {
		return fmt.Errorf("%w: the azure blob cannot store metadata with its content", common.ErrNotSupported)
	}
	headers := azblob.BlobHTTPHeaders{
		ContentType:     metadata.ContentType,
		ContentEncoding: metadata.ContentEncoding,
	}
	return uploader.UploadWithMetadata(ctx, data, headers, custom)
}

// GetWithContext retrieves an object from the backend with context support.
// A missing key returns an error that wraps common.ErrKeyNotFound.
func (a *Azure) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	r, err := a.container.NewBlockBlob(key).NewReader(ctx)
	if err != nil {
		return nil, mapNotFound(err, key)
	}
	return r, nil
}

// GetMetadata retrieves only the metadata for an object.
// Callers are guaranteed a non-nil *common.Metadata on success.
// A missing blob yields an error wrapping common.ErrKeyNotFound.
func (a *Azure) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	blob := a.container.NewBlockBlob(key)
	props, err := blob.GetProperties(ctx)
	if err != nil {
		return nil, mapNotFound(err, key)
	}
	metadata := &common.Metadata{
		ContentType:     props.ContentType,
		ContentEncoding: props.ContentEncoding,
		Size:            props.Size,
		LastModified:    props.LastModified,
		ETag:            props.ETag,
	}
	if len(props.Metadata) > 0 {
		metadata.Custom = make(map[string]string, len(props.Metadata))
		for k, v := range props.Metadata {
			metadata.Custom[k] = v
		}
	}
	return metadata, nil
}

// UpdateMetadata updates the metadata for an existing object.
// Matching the local and S3 backends, the object's metadata is replaced
// rather than merged: custom metadata and HTTP headers not present in the
// supplied metadata are cleared. A missing blob yields an error wrapping
// common.ErrKeyNotFound.
func (a *Azure) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if metadata == nil {
		metadata = &common.Metadata{}
	}
	blob := a.container.NewBlockBlob(key)
	if err := blob.SetMetadata(ctx, metadata.Custom); err != nil {
		return mapNotFound(err, key)
	}
	headers := azblob.BlobHTTPHeaders{
		ContentType:     metadata.ContentType,
		ContentEncoding: metadata.ContentEncoding,
	}
	if err := blob.SetHTTPHeaders(ctx, headers); err != nil {
		return mapNotFound(err, key)
	}
	return nil
}

// DeleteWithContext removes an object from the backend with context support.
func (a *Azure) DeleteWithContext(ctx context.Context, key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	blob := a.container.NewBlockBlob(key)
	return blob.Delete(ctx)
}

// Exists checks if an object exists in the backend.
// Returns false,nil only for a BlobNotFound condition; propagates all other errors.
func (a *Azure) Exists(ctx context.Context, key string) (bool, error) {
	if err := common.ValidateKey(key); err != nil {
		return false, err
	}
	blob := a.container.NewBlockBlob(key)
	if _, err := blob.GetProperties(ctx); err != nil {
		if errors.Is(mapNotFound(err, key), common.ErrKeyNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ListWithContext returns a list of keys with context support.
func (a *Azure) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	return a.listKeys(ctx, prefix)
}

// ListWithOptions returns a paginated list of objects with full metadata.
// Note: This is a simplified implementation that uses the existing List method.
func (a *Azure) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if opts == nil {
		opts = &common.ListOptions{}
	}

	// Use the existing list method
	keys, err := a.listKeys(ctx, opts.Prefix)
	if err != nil {
		return nil, err
	}

	result := &common.ListResult{
		Objects:        make([]*common.ObjectInfo, 0, len(keys)),
		CommonPrefixes: []string{},
	}

	// Handle pagination manually
	startIdx := 0
	if opts.ContinueFrom != "" {
		for i, key := range keys {
			if key == opts.ContinueFrom {
				startIdx = i + 1
				break
			}
		}
	}

	maxResults := opts.MaxResults
	if maxResults <= 0 {
		maxResults = 1000
	}

	endIdx := startIdx + maxResults
	if endIdx > len(keys) {
		endIdx = len(keys)
	}

	selectedKeys := keys[startIdx:endIdx]

	// Convert to ObjectInfo
	for _, key := range selectedKeys {
		objInfo := &common.ObjectInfo{
			Key:      key,
			Metadata: nil, // Metadata retrieval not implemented in wrapper
		}
		result.Objects = append(result.Objects, objInfo)
	}

	// Set pagination info
	if endIdx < len(keys) {
		result.Truncated = true
		result.NextToken = keys[endIdx-1]
	}

	return result, nil
}
