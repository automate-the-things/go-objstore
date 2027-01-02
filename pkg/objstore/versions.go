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
	"fmt"
	"io"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/validation"
)

// asVersioned asserts the versioning capability of a storage. It returns
// common.ErrVersioningNotSupported when the storage does not offer it.
func asVersioned(storage common.Storage) (common.VersionedStorage, error) {
	vs, ok := storage.(common.VersionedStorage)
	if !ok {
		return nil, common.ErrVersioningNotSupported
	}
	return vs, nil
}

// versionedFor validates a backend name and returns the versioning capability
// of the named backend, or of the default backend when the name is empty.
func versionedFor(backendName string) (common.VersionedStorage, error) {
	if err := validateBackendArg(backendName); err != nil {
		return nil, err
	}
	storage, err := namedBackend(backendName)
	if err != nil {
		return nil, err
	}
	return asVersioned(storage)
}

// versionedForKey validates a key reference and a version ID and returns the
// versioning capability of the backend the reference selects, with the key
// inside that backend.
func versionedForKey(keyRef, versionID string) (common.VersionedStorage, string, error) {
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return nil, "", fmt.Errorf("invalid key reference: %w", err)
	}
	if versionID == "" {
		return nil, "", fmt.Errorf("%w: version ID cannot be empty", common.ErrInvalidArgument)
	}
	storage, key, err := getStorageForKey(keyRef)
	if err != nil {
		return nil, "", err
	}
	vs, err := asVersioned(storage)
	if err != nil {
		return nil, "", err
	}
	return vs, key, nil
}

// Versioning returns the versioning state of the named backend, or of the
// default backend when the name is empty. Like every call in this file it
// returns common.ErrVersioningNotSupported when the backend does not keep
// versions.
func Versioning(ctx context.Context, backendName string) (common.VersioningState, error) {
	vs, err := versionedFor(backendName)
	if err != nil {
		return "", err
	}
	return vs.Versioning(ctx)
}

// SetVersioning switches versioning of the named backend, or of the default
// backend when the name is empty, to common.VersioningEnabled or
// common.VersioningSuspended. Any other state is refused with
// common.ErrInvalidArgument and does not reach the backend. Suspending removes
// no version.
func SetVersioning(ctx context.Context, backendName string, state common.VersioningState) error {
	if state != common.VersioningEnabled && state != common.VersioningSuspended {
		return fmt.Errorf("%w: versioning cannot be set to %q", common.ErrInvalidArgument, state)
	}
	vs, err := versionedFor(backendName)
	if err != nil {
		return err
	}
	return vs.SetVersioning(ctx, state)
}

// ListVersions returns a page of the versions and delete markers of the named
// backend, or of the default backend when the name is empty.
func ListVersions(ctx context.Context, backendName string, opts *common.ListVersionsOptions) (*common.ListVersionsResult, error) {
	if opts != nil {
		if err := validation.ValidatePrefix(opts.Prefix); err != nil {
			return nil, fmt.Errorf("invalid prefix in options: %w", err)
		}
	}
	vs, err := versionedFor(backendName)
	if err != nil {
		return nil, err
	}
	return vs.ListVersions(ctx, opts)
}

// GetVersion returns the content of one version of the key reference. The
// reference selects the backend as it does for GetWithContext. The caller
// closes the reader.
func GetVersion(ctx context.Context, keyRef, versionID string) (io.ReadCloser, error) {
	vs, key, err := versionedForKey(keyRef, versionID)
	if err != nil {
		return nil, err
	}
	return vs.GetVersion(ctx, key, versionID)
}

// GetVersionMetadata returns the metadata of one version of the key reference.
func GetVersionMetadata(ctx context.Context, keyRef, versionID string) (*common.Metadata, error) {
	vs, key, err := versionedForKey(keyRef, versionID)
	if err != nil {
		return nil, err
	}
	return vs.GetVersionMetadata(ctx, key, versionID)
}

// RestoreVersion makes a copy of one version the current object of the key
// reference and returns the version ID of the copy.
func RestoreVersion(ctx context.Context, keyRef, versionID string) (string, error) {
	vs, key, err := versionedForKey(keyRef, versionID)
	if err != nil {
		return "", err
	}
	return vs.RestoreVersion(ctx, key, versionID)
}

// RemoveVersion removes one version or delete marker of the key reference for
// good. It returns common.ErrRetentionFloor while the retention floor of the
// backend holds the version.
func RemoveVersion(ctx context.Context, keyRef, versionID string) error {
	vs, key, err := versionedForKey(keyRef, versionID)
	if err != nil {
		return err
	}
	return vs.RemoveVersion(ctx, key, versionID)
}
