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

// Package replication provides change-log-based object replication.
//
// A watcher detects source changes and records them to a durable change log; a
// syncer copies the affected objects to destination backends. A persistent
// manager coordinates replication policies and resumes progress across restarts.
//
// A replica keeps the revision of the source it was copied from, its
// modification time and its ETag, in the custom metadata entry
// "replication_source_revision". A full pass compares the source with that
// entry. Two kinds of objects are copied without it: one whose custom metadata
// is near the 2 KB that S3 takes or near the largest number of entries, and one
// with an entry of that name that holds something else, which the copy keeps.
// Between two stores of the same provider such an object is compared by the time
// and the ETag of the replica itself. Between two providers these do not tell
// whether the replica is current, so each full pass copies the object again: one
// copy for each such object and pass. A replica that was there before the first
// pass is copied once and then has the entry.
package replication
