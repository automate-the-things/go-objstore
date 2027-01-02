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
	"strconv"
	"time"
)

// VersioningState tells whether a store keeps the earlier versions of its
// objects.
type VersioningState string

const (
	// VersioningOff is the state of a store on which versioning was never
	// switched on. A put replaces the object and a delete removes it.
	VersioningOff VersioningState = "off"

	// VersioningEnabled is the state of a store that keeps the earlier
	// version on every put and every delete.
	VersioningEnabled VersioningState = "enabled"

	// VersioningSuspended is the state of a store that holds the versions it
	// has and gives no new version IDs.
	VersioningSuspended VersioningState = "suspended"
)

// NullVersionID is the version ID of an object that was stored before
// versioning was switched on.
const NullVersionID = "null"

// SettingRetentionFloorDays is the Configure setting that holds the retention
// floor of a store: the whole number of days in which no version can be
// removed for good. A backend that cannot hold a floor refuses the setting
// with ErrRetentionFloorNotSupported.
const SettingRetentionFloorDays = "retentionFloorDays"

// RejectRetentionFloor reads SettingRetentionFloorDays for a backend that
// cannot hold a retention floor. An absent setting and 0 set no floor. A
// positive whole number is refused with ErrRetentionFloorNotSupported and any
// other value with ErrInvalidArgument.
func RejectRetentionFloor(settings map[string]string) error {
	raw, ok := settings[SettingRetentionFloorDays]
	if !ok {
		return nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		return fmt.Errorf("%w: %s must be a whole number of days, got %q", ErrInvalidArgument, SettingRetentionFloorDays, raw)
	}
	if days > 0 {
		return fmt.Errorf("%w: %s is %d", ErrRetentionFloorNotSupported, SettingRetentionFloorDays, days)
	}
	return nil
}

// VersionedStorage keeps the earlier versions of the objects of a store. Keys
// are object keys, validated by ValidateKey exactly as Put validates them.
//
// A version ID is given by the store and is opaque. An empty version ID never
// stands for the current object: a call that takes a version ID refuses it
// with ErrInvalidArgument.
//
// It is an optional capability. Callers detect it with a type assertion on
// the Storage; Storage is not widened.
type VersionedStorage interface {
	// Versioning returns the versioning state of the store.
	Versioning(ctx context.Context) (VersioningState, error)

	// SetVersioning switches versioning to VersioningEnabled or
	// VersioningSuspended; any other state is refused with
	// ErrInvalidArgument. Once versioning was on it can be suspended and
	// never removed, so the state does not return to VersioningOff.
	// Suspending removes nothing: every version stays readable. It returns
	// ErrRetentionFloor when a store with a retention floor is to be
	// suspended.
	SetVersioning(ctx context.Context, state VersioningState) error

	// ListVersions returns a page of the versions and delete markers of the
	// store, sorted by key and, within a key, from the newest to the oldest.
	// Nil options set no prefix and the default page size.
	//
	// A deleted key is listed by its delete marker and its earlier versions.
	// The gcs and azure providers have no delete marker, so there a deleted
	// key is listed by its earlier versions and none of them is the latest.
	ListVersions(ctx context.Context, opts *ListVersionsOptions) (*ListVersionsResult, error)

	// GetVersion returns the content of one version, current or earlier. It
	// returns ErrVersionNotFound when the key has no such version, and for a
	// delete marker, which has no content. The caller closes the reader.
	GetVersion(ctx context.Context, key, versionID string) (io.ReadCloser, error)

	// GetVersionMetadata returns the metadata of one version, with its
	// VersionID. It returns ErrVersionNotFound as GetVersion does.
	GetVersionMetadata(ctx context.Context, key, versionID string) (*Metadata, error)

	// RestoreVersion makes a copy of one version, content and metadata, the
	// current object of the key and returns the version ID of the copy. It
	// acts as a put: the object it replaces is kept or replaced as the state
	// of the store says, and the restored version stays in the history. It
	// returns ErrVersionNotFound as GetVersion does.
	RestoreVersion(ctx context.Context, key, versionID string) (newVersionID string, err error)

	// RemoveVersion removes one version or delete marker for good. It
	// returns ErrRetentionFloor while the retention floor of the store holds
	// the version, and ErrVersionNotFound when the key has no such version.
	RemoveVersion(ctx context.Context, key, versionID string) error
}

// VersionInfo describes one version of an object or one delete marker.
type VersionInfo struct {
	Key       string
	VersionID string // NullVersionID for a version stored before the switch

	// IsLatest is true for the newest entry of the key. When that entry is a
	// delete marker, the key has no current object.
	IsLatest bool

	// DeleteMarker is true for the entry a delete leaves.
	DeleteMarker bool

	// NoncurrentSince is the time the version was replaced or deleted. It is
	// zero for the latest entry.
	NoncurrentSince time.Time

	// Metadata is the metadata of the version. For a delete marker it holds
	// the version ID and, as LastModified, the time of the delete.
	Metadata *Metadata
}

// ListVersionsOptions specifies options for listing versions.
type ListVersionsOptions struct {
	// Prefix limits the list to keys that start with it.
	Prefix string

	// MaxResults is the largest number of entries in a page. 0 means the
	// default of the backend.
	MaxResults int

	// ContinueFrom is the NextToken of the page before. Empty starts from
	// the beginning.
	ContinueFrom string
}

// ListVersionsResult is one page of versions.
type ListVersionsResult struct {
	// Versions holds the versions and delete markers of the page.
	Versions []VersionInfo

	// NextToken continues the list. Empty when there is no further page.
	NextToken string

	// Truncated is true when there is a further page.
	Truncated bool
}
