// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"errors"
	"fmt"
	"io"
	"time"
)

// errNoRESTMetadata reports a successful answer that describes no object.
var errNoRESTMetadata = errors.New("the server answered without object metadata")

// restMetadata matches the answer of GET /metadata/{key}: the fields of a list
// entry and the content type.
type restMetadata struct {
	restObjectInfo
	ContentType string `json:"content_type,omitempty"`
}

// decodeRESTMetadata reads the answer of GET /metadata/{key}. An answer that
// does not describe an object, or does not say its size, is an error, never empty
// metadata.
func decodeRESTMetadata(r io.Reader) (*Metadata, error) {
	var info restMetadata
	if err := decodeBodyFields(r, &info, "metadata answer", "key", "size"); err != nil {
		return nil, fmt.Errorf("decode object metadata: %w", err)
	}
	if info.Key == "" {
		return nil, errNoRESTMetadata
	}

	metadata := &Metadata{
		ContentType: info.ContentType,
		Size:        info.Size,
		ETag:        info.ETag,
		Custom:      info.Metadata,
	}
	if info.Modified != "" {
		modified, err := time.Parse(time.RFC3339, info.Modified)
		if err != nil {
			return nil, fmt.Errorf("decode object metadata: %w", err)
		}
		metadata.LastModified = modified
	}
	return metadata, nil
}
