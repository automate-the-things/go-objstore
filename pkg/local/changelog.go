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

package local

import "time"

// ChangeEvent represents a single change in the change log.
type ChangeEvent struct {
	Key       string          `json:"key"`
	Operation string          `json:"operation"` // "put", "delete"
	Timestamp time.Time       `json:"timestamp"`
	ETag      string          `json:"etag,omitempty"`
	Size      int64           `json:"size,omitempty"`
	Processed map[string]bool `json:"processed"` // policyID -> processed
}

// ChangeLog is the interface for tracking object changes.
// This allows the replication package to inject a change logger.
type ChangeLog interface {
	// RecordChange records a new change event. A Local calls it while it holds the
	// changed object, also against other processes, and every other change of that
	// object waits for RecordChange to return.
	//
	// An implementation can read the store. It must not change an object below the
	// directory of the store that calls it, or of any other store with a change log,
	// whatever handle it uses: neither the body nor the metadata. It must not wait
	// for another goroutine or process that makes such a change either. Two changes
	// that are recorded at the same time could then wait for each other and never
	// end.
	//
	// A Local returns an error for such a change, and makes none, when RecordChange
	// makes it in the goroutine in which it was called and a store with a change log
	// changes an object below the same directory at that time. For the store that
	// calls RecordChange that is always so.
	RecordChange(event ChangeEvent) error
}
