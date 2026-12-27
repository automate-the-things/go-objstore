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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// ChangeEvent represents a single change in the change log.
type ChangeEvent struct {
	Key       string          `json:"key"`
	Operation string          `json:"operation"` // "put", "delete"
	Timestamp time.Time       `json:"timestamp"`
	ETag      string          `json:"etag,omitempty"`
	Size      int64           `json:"size,omitempty"`
	Processed map[string]bool `json:"processed"` // policyID -> processed

	// raw is set only for a damaged change log line, one that does not decode,
	// and holds its exact bytes. Such an entry never leaves the change log.
	raw []byte
}

// ChangeLog is the interface for tracking object changes.
type ChangeLog interface {
	// RecordChange records a new change event.
	RecordChange(event ChangeEvent) error

	// GetUnprocessed returns all events not yet processed by the given policy.
	GetUnprocessed(policyID string) ([]ChangeEvent, error)

	// MarkProcessed marks an event as processed by the given policy.
	MarkProcessed(key, policyID string) error

	// Rotate rotates the log file, creating a new one and archiving the old.
	Rotate() error

	// Close closes the change log and releases resources.
	Close() error
}

// JSONLChangeLog implements ChangeLog using JSON Lines format.
// Each line in the file is a JSON-encoded ChangeEvent.
// Thread-safe with mutex protection and atomic writes.
type JSONLChangeLog struct {
	file     *os.File
	filePath string
	mutex    sync.Mutex
	maxSize  int64
	closed   bool
	logger   adapters.Logger // nil: damaged lines are kept but not reported
}

// maxLineSize is the longest change log line that can be read.
const maxLineSize = 1024 * 1024 // 1MB

// NewJSONLChangeLog creates a new JSONL-based change log.
// maxSize is the maximum file size before rotation is triggered.
func NewJSONLChangeLog(filePath string, maxSize int64) (*JSONLChangeLog, error) {
	file, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- filePath from configuration, not user input
	if err != nil {
		return nil, fmt.Errorf("failed to open change log file: %w", err)
	}

	return &JSONLChangeLog{
		file:     file,
		filePath: filePath,
		maxSize:  maxSize,
	}, nil
}

// SetLogger sets the logger that damaged lines are reported to. Without one,
// damaged lines are still kept in the file but nothing is reported.
func (cl *JSONLChangeLog) SetLogger(logger adapters.Logger) {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()
	cl.logger = logger
}

// ensureFile lazily (re)opens the log file when a prior rotation or rewrite
// failed and left the handle nil. A changelog that has been explicitly closed
// stays closed. Must be called with the mutex held.
func (cl *JSONLChangeLog) ensureFile() error {
	if cl.closed {
		return ErrChangeLogClosed
	}
	if cl.file != nil {
		return nil
	}
	file, err := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		return fmt.Errorf("failed to reopen change log file: %w", err)
	}
	cl.file = file
	return nil
}

// RecordChange records a new change event to the log.
// Thread-safe and performs atomic writes with sync.
func (cl *JSONLChangeLog) RecordChange(event ChangeEvent) error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	if err := cl.ensureFile(); err != nil {
		return err
	}

	// Initialize Processed map if nil
	if event.Processed == nil {
		event.Processed = make(map[string]bool)
	}

	// Set timestamp if not already set
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	// Marshal event to JSON
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}

	// Write to file with newline
	_, err = cl.file.Write(append(data, '\n'))
	if err != nil {
		return fmt.Errorf("failed to write event: %w", err)
	}

	// Sync to disk for durability
	if err := cl.file.Sync(); err != nil {
		return fmt.Errorf("failed to sync file: %w", err)
	}

	// Check if rotation is needed
	info, err := cl.file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}

	if info.Size() >= cl.maxSize {
		return cl.rotate()
	}

	return nil
}

// GetUnprocessed returns all events not yet processed by the given policy.
// A damaged line is reported to the logger and does not stop the other events
// from being returned. Thread-safe read operation.
func (cl *JSONLChangeLog) GetUnprocessed(policyID string) ([]ChangeEvent, error) {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	lines, err := cl.readLines()
	if err != nil {
		return nil, err
	}

	var events []ChangeEvent
	for _, event := range lines {
		if event.raw == nil && !event.Processed[policyID] {
			events = append(events, event)
		}
	}

	return events, nil
}

// MarkProcessed marks an event as processed by the given policy.
// A damaged line is reported to the logger and stays in the file unchanged.
// Thread-safe operation that rewrites the entire file.
func (cl *JSONLChangeLog) MarkProcessed(key, policyID string) error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	// A read error must not lead to a rewrite: the lines after it would be lost.
	lines, err := cl.readLines()
	if err != nil {
		return err
	}

	for i := range lines {
		event := &lines[i]
		if event.raw != nil || event.Key != key {
			continue
		}
		if event.Processed == nil {
			event.Processed = make(map[string]bool)
		}
		event.Processed[policyID] = true
	}

	// Rewrite file atomically
	return cl.rewriteFile(lines)
}

// readLines reads the whole log file, one entry per line, and reports each
// damaged line to the logger (must be called with mutex held).
func (cl *JSONLChangeLog) readLines() ([]ChangeEvent, error) {
	if err := cl.ensureFile(); err != nil {
		return nil, err
	}

	// Seek to beginning
	if _, err := cl.file.Seek(0, 0); err != nil {
		return nil, fmt.Errorf("failed to seek to start: %w", err)
	}

	var lines []ChangeEvent
	scanner := bufio.NewScanner(cl.file)
	scanner.Buffer(make([]byte, maxLineSize), maxLineSize)
	scanner.Split(splitLines)

	for scanner.Scan() {
		var event ChangeEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			// The non-nil prefix keeps raw set for an empty line too.
			event = ChangeEvent{raw: append([]byte{}, scanner.Bytes()...)}
			cl.reportDamagedLine(len(lines) + 1)
		}
		lines = append(lines, event)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error scanning change log: %w", err)
	}

	return lines, nil
}

// reportDamagedLine logs the 1-based number of a line that does not decode.
// The decode error is left out because it can quote the content of the line.
func (cl *JSONLChangeLog) reportDamagedLine(number int) {
	if cl.logger == nil {
		return
	}
	cl.logger.Warn(context.Background(), "Damaged change log line kept, its change is not replicated",
		adapters.Field{Key: fieldPath, Value: cl.filePath},
		adapters.Field{Key: "line", Value: number})
}

// splitLines is bufio.ScanLines without the removal of a trailing carriage
// return, so that a damaged line can be written back byte for byte.
func splitLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// Rotate rotates the log file.
func (cl *JSONLChangeLog) Rotate() error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()
	return cl.rotate()
}

// rotate performs the actual rotation (must be called with mutex held).
func (cl *JSONLChangeLog) rotate() error {
	if err := cl.ensureFile(); err != nil {
		return err
	}

	// Close current file
	if err := cl.file.Close(); err != nil {
		return fmt.Errorf("failed to close file for rotation: %w", err)
	}
	cl.file = nil

	// Create backup filename with timestamp
	backupPath := fmt.Sprintf("%s.%d", cl.filePath, time.Now().Unix())

	// Rename current file to backup
	if err := os.Rename(cl.filePath, backupPath); err != nil {
		// Try to reopen the original file to maintain consistency. On failure
		// cl.file stays nil and the next operation retries via ensureFile.
		file, openErr := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
		if openErr != nil {
			return fmt.Errorf("%w: rename: %v, reopen: %v", ErrChangeLogRenameReopen, err, openErr)
		}
		cl.file = file
		return fmt.Errorf("failed to rename file: %w", err)
	}

	// Open new file. On failure cl.file stays nil and the next operation
	// retries via ensureFile.
	file, err := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("failed to create new file: %w", err)
	}

	cl.file = file
	return nil
}

// rewriteFile rewrites the entire file with the given events atomically, a
// damaged line with its original bytes
// (must be called with mutex held). It writes to a sibling temp file, fsyncs
// it, renames it over the log file, then reopens the log file for appending.
// A crash between write and rename leaves the original file intact.
func (cl *JSONLChangeLog) rewriteFile(events []ChangeEvent) error {
	dir := filepath.Dir(cl.filePath)
	tmp, err := os.CreateTemp(dir, ".changelog-tmp-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpName := tmp.Name()

	// Clean up on any error before rename.
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	// Write all events to the temp file.
	for _, event := range events {
		data := event.raw
		if data == nil {
			var err error
			if data, err = json.Marshal(event); err != nil {
				return fmt.Errorf("failed to marshal event: %w", err)
			}
		}
		if _, err := tmp.Write(append(data, '\n')); err != nil {
			return fmt.Errorf("failed to write event: %w", err)
		}
	}

	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("failed to sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp file: %w", err)
	}

	// Atomic replace.
	if err := os.Rename(tmpName, cl.filePath); err != nil {
		return fmt.Errorf("failed to rename temp file: %w", err)
	}
	committed = true

	// Reopen the canonical file for subsequent appends. On failure cl.file is
	// cleared so the next operation retries the open via ensureFile instead of
	// writing to a closed handle.
	_ = cl.file.Close()
	cl.file = nil
	newFile, err := os.OpenFile(cl.filePath, os.O_APPEND|os.O_RDWR, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		return fmt.Errorf("failed to reopen log file: %w", err)
	}
	cl.file = newFile
	return nil
}

// Close closes the change log file. Subsequent operations return
// ErrChangeLogClosed.
func (cl *JSONLChangeLog) Close() error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	cl.closed = true
	if cl.file != nil {
		err := cl.file.Close()
		cl.file = nil
		return err
	}
	return nil
}
