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
	"fmt"
	"io"
	"maps"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

// PutWithContext stores an object in the backend with context support.
func (g *GCS) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return g.PutWithMetadata(ctx, key, data, nil)
}

// PutWithMetadata stores an object with associated metadata.
func (g *GCS) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	// The attributes travel with the upload, so the object and its metadata
	// are created by one request: no reader sees the data without its
	// encryption metadata (or with an earlier version's), and a failed upload
	// leaves nothing behind (#243).
	var attrs storage.ObjectAttrs
	if metadata != nil {
		attrs.ContentType = metadata.ContentType
		attrs.ContentEncoding = metadata.ContentEncoding
		attrs.Metadata = maps.Clone(metadata.Custom)
	}
	// The writer's context is cancelled before Close when the copy fails:
	// Close on a live context finalizes the upload, which would replace a
	// valid object with the prefix read so far (#243).
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := g.client.Bucket(g.bucket).Object(key).NewAttrsWriter(wctx, attrs)
	if _, err := io.Copy(w, data); err != nil {
		cancel()
		// Close releases the aborted write stream; its error is the cancel.
		_ = w.Close()
		return err
	}
	// Close finalizes the GCS upload; capture its error.
	return w.Close()
}

// GetWithContext retrieves an object from the backend with context support.
// A missing key returns an error that wraps common.ErrKeyNotFound.
func (g *GCS) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	r, err := g.client.Bucket(g.bucket).Object(key).NewReader(ctx)
	if err != nil {
		return nil, objectError(err, key)
	}
	return r, nil
}

// GetMetadata retrieves only the metadata for an object.
// It performs a best-effort Attrs call to populate Size and ContentType;
// callers are guaranteed a non-nil *common.Metadata on success. A missing key
// returns an error that wraps common.ErrKeyNotFound.
func (g *GCS) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	meta, err := g.attrsMetadata(ctx, key)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, err
	}
	if err != nil {
		// Return the empty struct rather than nil so callers never dereference nil.
		return &common.Metadata{}, nil
	}
	return meta, nil
}

// attrsMetadata is GetMetadata without the fallback to empty metadata when
// the attributes cannot be read: Archive must know whether the object
// carries client-side encryption metadata (#243).
func (g *GCS) attrsMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	if err := common.ValidateKey(key); err != nil {
		return nil, err
	}
	obj := g.client.Bucket(g.bucket).Object(key)
	attrs, err := obj.Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, objectError(err, key)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read object attributes for %s: %w", key, err)
	}
	return metadataOf(attrs), nil
}

// metadataOf returns the metadata held in an object's attributes.
func metadataOf(attrs *storage.ObjectAttrs) *common.Metadata {
	meta := &common.Metadata{
		Size:            attrs.Size,
		ContentType:     attrs.ContentType,
		ContentEncoding: attrs.ContentEncoding,
	}
	if len(attrs.Metadata) > 0 {
		meta.Custom = maps.Clone(attrs.Metadata)
	}
	return meta
}

// UpdateMetadata updates the metadata for an existing object.
// Matching the local and S3 backends, the object's metadata is replaced
// rather than merged: custom metadata, content type and content encoding not
// present in the supplied metadata are cleared. A missing object yields an
// error wrapping common.ErrKeyNotFound.
func (g *GCS) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if metadata == nil {
		metadata = &common.Metadata{}
	}
	custom := metadata.Custom
	if custom == nil {
		// An empty (non-nil) map instructs GCS to delete all custom metadata,
		// preserving replace semantics.
		custom = map[string]string{}
	}
	uattrs := storage.ObjectAttrsToUpdate{
		ContentType:     metadata.ContentType,
		ContentEncoding: metadata.ContentEncoding,
		Metadata:        custom,
	}
	if _, err := g.client.Bucket(g.bucket).Object(key).Update(ctx, uattrs); err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		return err
	}
	return nil
}

// DeleteWithContext removes an object from the backend with context support.
func (g *GCS) DeleteWithContext(ctx context.Context, key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	obj := g.client.Bucket(g.bucket).Object(key)
	return obj.Delete(ctx)
}

// Exists checks if an object exists in the backend.
// Returns false,nil only for a not-found condition; propagates all other errors.
func (g *GCS) Exists(ctx context.Context, key string) (bool, error) {
	if err := common.ValidateKey(key); err != nil {
		return false, err
	}
	obj := g.client.Bucket(g.bucket).Object(key)
	_, err := obj.Attrs(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ListWithContext returns a list of keys with context support.
func (g *GCS) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	query := &storage.Query{Prefix: prefix}
	it := g.client.Bucket(g.bucket).Objects(ctx, query)

	for {
		attrs, err := it.Next()
		if err == iterator.Done { //nolint:err113 // iterator.Done is the standard sentinel error for GCS iterators
			break
		}
		if err != nil {
			return nil, err
		}
		if staged(attrs.Name) {
			continue
		}
		keys = append(keys, attrs.Name)
	}

	return keys, nil
}

// ListWithOptions returns a paginated list of objects with full metadata.
// Note: This is a simplified implementation using the existing List method.
func (g *GCS) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if opts == nil {
		opts = &common.ListOptions{}
	}

	query := &storage.Query{
		Prefix: opts.Prefix,
	}

	if opts.Delimiter != "" {
		query.Delimiter = opts.Delimiter
	}

	it := g.client.Bucket(g.bucket).Objects(ctx, query)

	result := &common.ListResult{
		Objects:        []*common.ObjectInfo{},
		CommonPrefixes: []string{},
	}

	count := 0
	maxResults := opts.MaxResults
	if maxResults <= 0 {
		maxResults = 1000
	}

	// Skip to continuation point if provided
	if opts.ContinueFrom != "" {
		for {
			attrs, err := it.Next()
			if err == iterator.Done { //nolint:err113 // iterator.Done is the standard sentinel error for GCS iterators
				break
			}
			if err != nil {
				return nil, err
			}
			if attrs.Name == opts.ContinueFrom {
				break
			}
		}
	}

	for {
		attrs, err := it.Next()
		if err == iterator.Done { //nolint:err113 // iterator.Done is the standard sentinel error for GCS iterators
			break
		}
		if err != nil {
			return nil, err
		}

		// Staged multipart state is never an object, and neither is the
		// prefix that holds it.
		if staged(attrs.Name) || staged(attrs.Prefix) {
			continue
		}

		// Check if this is a common prefix
		if attrs.Prefix != "" {
			if !contains(result.CommonPrefixes, attrs.Prefix) {
				result.CommonPrefixes = append(result.CommonPrefixes, attrs.Prefix)
			}
			continue
		}

		objInfo := &common.ObjectInfo{
			Key:      attrs.Name,
			Metadata: nil, // Metadata retrieval not fully implemented
		}
		result.Objects = append(result.Objects, objInfo)

		count++
		if count >= maxResults {
			result.Truncated = true
			result.NextToken = attrs.Name
			break
		}
	}

	return result, nil
}

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}
