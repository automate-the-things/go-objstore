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

package common

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// ErrArchiveMetadataUnsupported is returned by Archive when the object carries
// client-side encryption metadata (encryption_*) and the destination cannot
// store object metadata: the archived ciphertext could never be decrypted.
//
// It wraps ErrNotSupported, so Classify reports CodeUnimplemented.
var ErrArchiveMetadataUnsupported = fmt.Errorf("archive destination cannot store the object's encryption metadata: %w", ErrNotSupported)

// metadataArchiver is an Archiver that can also store object metadata.
// Storage backends satisfy it through PutWithMetadata.
type metadataArchiver interface {
	Archiver
	PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *Metadata) error
}

const (
	clientEncryptionPrefix = "encryption_"
	atRestEncryptionPrefix = "at_rest_encryption_"
)

// hasClientEncryption reports whether metadata records client-side
// encryption (the encryption_* keys written by the encrypted storage wrapper).
func hasClientEncryption(metadata *Metadata) bool {
	if metadata == nil {
		return false
	}
	// Case-insensitive: S3 returns user metadata keys canonicalised
	// ("Encryption_key_id").
	for k := range metadata.Custom {
		if strings.HasPrefix(strings.ToLower(k), clientEncryptionPrefix) {
			return true
		}
	}
	return false
}

// ArchiveCopy writes data, the content of key as read from the source
// backend, to destination.
//
// An object with client-side encryption metadata is only usable together
// with that metadata, so it is written with PutWithMetadata, carrying its
// content type, content encoding and custom metadata. The source's
// at_rest_encryption_* keys are dropped: the source read has already removed
// its at-rest layer, and the destination applies its own. A destination that
// cannot store metadata is refused with ErrArchiveMetadataUnsupported before
// anything is written. Other objects are copied with Put, as before.
func ArchiveCopy(ctx context.Context, key string, data io.Reader, metadata *Metadata, destination Archiver) error {
	if destination == nil {
		return ErrArchiveDestinationNil
	}
	if !hasClientEncryption(metadata) {
		return destination.Put(key, data)
	}
	// The encryption wrapper would encrypt the ciphertext again under its own
	// key and replace encryption_key_id with that key, so the copy could
	// never be decrypted (#243).
	if _, wrapped := destination.(*encryptedStorage); wrapped {
		return fmt.Errorf("%w: %s (destination is an encrypted storage wrapper)", ErrArchiveMetadataUnsupported, key)
	}
	md, ok := destination.(metadataArchiver)
	if !ok {
		return fmt.Errorf("%w: %s (destination %T)", ErrArchiveMetadataUnsupported, key, destination)
	}
	return md.PutWithMetadata(ctx, key, data, archivedMetadata(metadata))
}

// archivedMetadata is the metadata the archived copy carries: the source's
// descriptive fields and custom keys, without at-rest keys or the
// size/ETag/timestamp the destination computes itself. Client "encryption_*"
// names are written lowercased; other custom names are kept as they are.
func archivedMetadata(src *Metadata) *Metadata {
	out := &Metadata{
		ContentType:     src.ContentType,
		ContentEncoding: src.ContentEncoding,
		Custom:          make(map[string]string, len(src.Custom)),
	}
	for k, v := range src.Custom {
		lower := strings.ToLower(k)
		if strings.HasPrefix(lower, atRestEncryptionPrefix) {
			continue
		}
		if strings.HasPrefix(lower, clientEncryptionPrefix) {
			// The encryption wrapper reads only the lowercase names: a
			// source that canonicalises them (S3 "Encryption_key_id")
			// would otherwise give a copy read with the default key. An
			// exact lowercase entry in the source wins over another case.
			if _, exact := src.Custom[lower]; exact && lower != k {
				continue
			}
			k = lower
		}
		out.Custom[k] = v
	}
	return out
}
