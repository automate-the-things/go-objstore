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

package replication

import (
	"context"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ChangeDetector detects changes between source and destination storage backends.
type ChangeDetector struct {
	source common.Storage
	dest   common.Storage
	// otherProvider says that source and dest are stores of different
	// providers. An ETag means something only to the provider that made it, so
	// theirs are not compared.
	otherProvider bool
}

// NewChangeDetector creates a new ChangeDetector.
func NewChangeDetector(source, dest common.Storage) *ChangeDetector {
	return &ChangeDetector{
		source: source,
		dest:   dest,
	}
}

// DetectChanges compares source and destination to find objects that need syncing.
// It compares the source with the source revision that the replica was copied
// from, and the size and the LastModified time of both. A replica without that
// revision has its ETag compared when both stores are of the same provider.
// Between two providers it is out of date, unless the source tells neither an
// ETag nor a time.
// Returns a list of keys that have changed or are new, or for which the metadata
// cannot tell.
func (cd *ChangeDetector) DetectChanges(ctx context.Context, prefix string) ([]string, error) {
	var changedKeys []string

	opts := &common.ListOptions{
		Prefix:     prefix,
		MaxResults: 1000,
	}

	for {
		result, err := cd.source.ListWithOptions(ctx, opts)
		if err != nil {
			return nil, err
		}

		for _, obj := range result.Objects {
			destMeta, err := cd.dest.GetMetadata(ctx, obj.Key)
			// If error occurs getting dest metadata, assume object doesn't exist or needs sync
			if err != nil || cd.changed(obj.Metadata, destMeta) {
				changedKeys = append(changedKeys, obj.Key)
			}
		}

		if !result.Truncated {
			break
		}
		opts.ContinueFrom = result.NextToken
	}

	return changedKeys, nil
}

// changed reports whether the source must be copied again. The ETag of a replica
// is its own at a provider that makes one for each write, so the ETag of the
// source is compared with the one it had when it was copied.
func (cd *ChangeDetector) changed(src, dest *common.Metadata) bool {
	if same, known := copiedRevision(src, dest); known {
		return !same || differs(src, dest)
	}
	if cd.otherProvider {
		// Nothing tells which revision of the source the replica holds.
		return differs(src, dest) || revisionTag(src.ETag) != "" || !src.LastModified.IsZero()
	}
	return hasChanged(src, dest)
}

// hasChanged compares source and destination metadata of the same provider to
// determine if sync is needed.
func hasChanged(src, dest *common.Metadata) bool {
	if src != nil && dest != nil && src.ETag != "" && dest.ETag != "" && src.ETag != dest.ETag {
		return true
	}
	return differs(src, dest)
}

// differs compares what means the same at every provider: the size and the
// time. It says true when these cannot tell whether the source was replaced
// after the copy was made.
func differs(src, dest *common.Metadata) bool {
	if dest == nil {
		return true // Object doesn't exist at destination
	}
	if src == nil {
		return true // Source metadata is unknown: sync rather than miss a change
	}
	if src.Size != dest.Size {
		return true
	}
	return !olderThan(src.LastModified, dest.LastModified)
}

// olderThan reports whether an object last modified at src was surely in place
// when its copy was written at dest. A store that cuts its times to seconds or
// milliseconds gives a replacement made just after the copy a time at or before
// that of the copy, so such a time must be of an earlier second or millisecond.
func olderThan(src, dest time.Time) bool {
	if src.IsZero() {
		return dest.IsZero() // no store tells times, so the size decides
	}
	for _, precision := range []time.Duration{time.Second, time.Millisecond} {
		if src.Nanosecond()%int(precision) == 0 {
			return src.Before(dest.Truncate(precision))
		}
	}
	return !src.After(dest)
}
