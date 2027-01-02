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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// The functions in this file are the Go half of the exported object calls.
// They take no C types, because a Go test cannot use cgo. Each one records its
// failure for ObjstoreGetLastError and clears the last error on success.

// openStorage returns the storage behind handle. The registry holds any, so
// the assertion is checked: a panic here would kill the host process.
func openStorage(handle int) (common.Storage, error) {
	registered, err := getStorage(handle)
	if err != nil {
		return nil, err
	}
	storage, ok := registered.(common.Storage)
	if !ok {
		return nil, fmt.Errorf("%w: storage handle %d has no object calls", common.ErrNotSupported, handle)
	}
	return storage, nil
}

// status records err for ObjstoreGetLastError and returns the code that a C
// caller sees: 0 for nil, -1 for an error.
func status(err error) int32 {
	setLastError(err)
	if err != nil {
		return -1
	}
	return 0
}

// objectExists returns 1 when key exists, 0 when it does not and -1 on failure.
func objectExists(handle int, key string) int32 {
	storage, err := openStorage(handle)
	if err != nil {
		return status(err)
	}
	exists, err := storage.Exists(context.Background(), key)
	if err != nil {
		return status(err)
	}
	setLastError(nil)
	if exists {
		return 1
	}
	return 0
}

// objectPage is the JSON text of one listing page.
type objectPage struct {
	Objects        []*common.ObjectInfo `json:"objects"`
	CommonPrefixes []string             `json:"common_prefixes"`
}

// listObjects returns one page of a listing as JSON, and the backend's token
// for the next page, which is empty on the last one.
func listObjects(handle int, opts *common.ListOptions) (page, next string, ok bool) {
	storage, err := openStorage(handle)
	if err != nil {
		setLastError(err)
		return "", "", false
	}
	result, err := storage.ListWithOptions(context.Background(), opts)
	if err != nil {
		setLastError(err)
		return "", "", false
	}
	// A nil slice would become null in the JSON text.
	text, err := json.Marshal(objectPage{
		Objects:        append([]*common.ObjectInfo{}, result.Objects...),
		CommonPrefixes: append([]string{}, result.CommonPrefixes...),
	})
	if err != nil {
		setLastError(err)
		return "", "", false
	}
	setLastError(nil)
	return string(text), result.NextToken, true
}

// objectMetadata returns the metadata of key as JSON.
func objectMetadata(handle int, key string) (string, bool) {
	storage, err := openStorage(handle)
	if err != nil {
		setLastError(err)
		return "", false
	}
	metadata, err := storage.GetMetadata(context.Background(), key)
	if err != nil {
		setLastError(err)
		return "", false
	}
	text, err := json.Marshal(metadata)
	if err != nil {
		setLastError(err)
		return "", false
	}
	setLastError(nil)
	return string(text), true
}

// updateObjectMetadata replaces the metadata of key. It does not merge.
func updateObjectMetadata(handle int, key string, metadata *common.Metadata) int32 {
	storage, err := openStorage(handle)
	if err != nil {
		return status(err)
	}
	return status(storage.UpdateMetadata(context.Background(), key, metadata))
}

// putObjectWithMetadata stores data under key together with metadata.
func putObjectWithMetadata(handle int, key string, data []byte, metadata *common.Metadata) int32 {
	storage, err := openStorage(handle)
	if err != nil {
		return status(err)
	}
	return status(storage.PutWithMetadata(context.Background(), key, bytes.NewReader(data), metadata))
}

// archiveObject copies key to a new archiver of type destinationType. The
// credential reaches the archiver as in buildStorage: in protected memory that
// is destroyed before the copy starts. The caller owns credKey and credSecret
// and zeroizes them.
func archiveObject(handle int, key, destinationType string, settings map[string]string, credKey, credSecret []byte) int32 {
	storage, err := openStorage(handle)
	if err != nil {
		return status(err)
	}
	creds, release, err := protectCredentials(credKey, credSecret)
	if err != nil {
		return status(err)
	}
	archiver, err := factory.NewArchiver(destinationType, settings, creds)
	if err = errors.Join(err, release()); err == nil {
		err = storage.Archive(key, archiver)
	}
	return status(errors.Join(err, closeArchiver(archiver)))
}

// closeArchiver releases what an archiver owns. A local one has a goroutine
// and an open directory, and a Close method without a result.
func closeArchiver(archiver common.Archiver) error {
	switch closer := archiver.(type) {
	case io.Closer:
		return closer.Close()
	case interface{ Close() }:
		closer.Close()
	}
	return nil
}
