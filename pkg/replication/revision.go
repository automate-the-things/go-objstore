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
	"maps"
	"net/url"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// sourceRevisionKey names the custom metadata entry in which a replica keeps
// the revision of the source it was copied from. The entry is written together
// with the copy, so it also tells a later pass that a copy is out of date when
// the pass that made it could not finish. The name is valid as a metadata name
// at every provider.
const sourceRevisionKey = "replication_source_revision"

// A replica gets its source revision only when its custom metadata stays within
// these limits. S3 takes at most 2 KB and the library at most
// common.MaxMetadataEntries entries. Both leave room for the entries that an
// encrypted destination adds.
const (
	maxMarkedBytes   = 1536
	maxMarkedEntries = common.MaxMetadataEntries - 10
)

// revisionTag returns an ETag as a source revision holds it. A store can quote
// the ETag in one answer and not in another.
func revisionTag(etag string) string {
	return url.QueryEscape(strings.Trim(etag, `"`))
}

// withSourceRevision returns the metadata to write with a copy of an object
// that had the metadata src before its data was read. It does not change src.
// A source that is itself a replica has an entry about its own source, which
// does not go to the copy. An entry of that name that does not hold a revision
// is the user's own: the copy keeps it and gets no revision.
func withSourceRevision(src *common.Metadata) *common.Metadata {
	copied := *src
	copied.Custom = maps.Clone(src.Custom)
	users := false
	maps.DeleteFunc(copied.Custom, func(name, value string) bool {
		if !strings.EqualFold(name, sourceRevisionKey) {
			return false
		}
		_, _, revision := parseRevision(value)
		users = users || !revision
		return revision
	})
	if users {
		return &copied
	}

	tag := revisionTag(src.ETag)
	if tag == "" && src.LastModified.IsZero() {
		return &copied // nothing tells the revisions of this source apart
	}
	revision := ";" + tag
	if !src.LastModified.IsZero() {
		revision = src.LastModified.UTC().Format(time.RFC3339Nano) + revision
	}

	size := len(sourceRevisionKey) + len(revision)
	for name, value := range copied.Custom {
		size += len(name) + len(value)
	}
	if size > maxMarkedBytes || len(copied.Custom) >= maxMarkedEntries {
		return &copied
	}
	if copied.Custom == nil {
		copied.Custom = make(map[string]string, 1)
	}
	copied.Custom[sourceRevisionKey] = revision
	return &copied
}

// parseRevision returns the time and the ETag in value, each as
// withSourceRevision writes it or empty. ok is false when value is not in the
// form that withSourceRevision writes.
func parseRevision(value string) (stamp, tag string, ok bool) {
	stamp, tag, ok = strings.Cut(value, ";")
	if !ok || stamp == "" && tag == "" {
		return "", "", false
	}
	if stamp != "" {
		modified, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || modified.UTC().Format(time.RFC3339Nano) != stamp {
			return "", "", false
		}
	}
	if etag, err := url.QueryUnescape(tag); err != nil || url.QueryEscape(etag) != tag {
		return "", "", false
	}
	return stamp, tag, true
}

// copiedRevision compares the source with the revision that its replica was
// copied from. known is false when the replica does not tell that revision, or
// tells nothing that the source tells too.
func copiedRevision(src, dest *common.Metadata) (same, known bool) {
	if src == nil || dest == nil {
		return false, false
	}
	stamp, tag, ok := parseRevision(dest.Custom[sourceRevisionKey])
	if !ok {
		return false, false
	}
	if now := revisionTag(src.ETag); tag != "" && now != "" {
		if tag != now {
			return false, true
		}
		known = true
	}
	if copied, err := time.Parse(time.RFC3339Nano, stamp); err == nil && !src.LastModified.IsZero() {
		if !sameTime(copied, src.LastModified) {
			return false, true
		}
		known = true
	}
	return known, known
}

// sameTime reports whether two times of one object are the same. A store can
// cut the time to seconds or milliseconds in one answer and not in another, so
// the times are compared as exactly as the coarser of them is.
func sameTime(a, b time.Time) bool {
	for _, precision := range []time.Duration{time.Second, time.Millisecond} {
		if a.Nanosecond()%int(precision) == 0 || b.Nanosecond()%int(precision) == 0 {
			return a.Truncate(precision).Equal(b.Truncate(precision))
		}
	}
	return a.Equal(b)
}
