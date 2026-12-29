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
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// errChangeLogDamaged marks a complete line of the change log that cannot be
// read. The line can hold a change that no policy has processed yet, so the
// log is neither rewritten nor rotated until somebody has repaired it.
var errChangeLogDamaged = errors.New("change log is damaged")

// errChangeEventIncomplete refuses an event that the log could not read back.
var errChangeEventIncomplete = errors.New("change event has no key or no operation")

// errChangeKeyInvalid is returned when an event has a key that is not valid UTF-8. JSON
// has no form for one, so the log would name another object.
var errChangeKeyInvalid = errors.New("the key of the change event is not valid UTF-8")

// errOperationUnsupported refuses an event that no sync can apply.
var errOperationUnsupported = errors.New("change event has an operation other than put and delete")

// errLineUnreadable is the error of parseLine for a line that is no event and does
// not become one when more bytes follow.
var errLineUnreadable = errors.New("line cannot be read")

// errLineCutOff is the error of parseLine for the start of a line whose end is
// missing.
var errLineCutOff = errors.New("line is cut off")

// errChangeEventTooLong refuses an event for the same reason as errChangeEventIncomplete.
var errChangeEventTooLong = errors.New("change event is too long")

// errPolicyIDInvalid refuses a policy whose marks the log could not read back.
var errPolicyIDInvalid = errors.New("policy id is not valid UTF-8")

// errPoliciesTooLong refuses policies whose marks do not fit into each event: an
// event that one of them can never mark would stay pending and hold up the rotation.
var errPoliciesTooLong = errors.New("the policy ids are too long to mark an event for each of them")

// errPoliciesDamaged refuses a list of policies that can lack one of them: the
// rotation would not wait for that policy.
var errPoliciesDamaged = errors.New("the policies of the change log are not a JSON array of ids")

// errChangeEventRotated is the error for an event that was applied but has left
// the log before it could be marked as processed.
var errChangeEventRotated = errors.New("the event is no longer in the change log, which was rotated after the event was read")

// errSegmentExists refuses a rotation that would replace a segment.
var errSegmentExists = errors.New("the change log has this segment already")

// errRotationNotDurable marks a rotation that moved the log and then failed. A
// power loss can take the new log file, so no event may be reported as recorded.
var errRotationNotDurable = errors.New("the change log is rotated, but its new file is not durable")

// maxEventSize is how many bytes an event has at most when it is recorded. An
// object key has at most 1024, so no event comes near it.
const maxEventSize = 4 << 20

// maxAckSize is how many bytes the policies that process an event later can add
// to its line. It does not depend on the size of the event, and policies that need
// more are refused, so each event that is accepted can also be acknowledged.
const maxAckSize = 4 << 20

// maxLineSize is how many bytes a line of the log has at most, without its
// newline. A longer line is a log that has lost its newlines, and it can be as
// large as the log, so it is never read into memory as a whole.
const maxLineSize = maxEventSize + maxAckSize

// renameLog renames a file of the change log. Tests replace it. It is not a
// field, because a function would end that change logs can be compared with ==.
var renameLog = os.Rename

// readLogDir lists the directory of a change log. Tests replace it.
var readLogDir = os.ReadDir

// syncLog makes a new event durable. Tests replace it.
var syncLog = (*os.File).Sync

// syncDir makes the names in a directory durable: after a power loss a file that
// was created before is still found. Tests replace it. Windows cannot sync a
// directory, so there the file system alone decides when a name is durable.
var syncDir = func(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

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
//
// Any number of change logs can be open on the same path. Each operation holds
// a lock from its first look at the file to its last write, so no operation
// undoes what another one has stored. The lock covers all change logs in this
// process, and other processes by a lock on the file <log>.lock, which stays in
// place. On a platform or a file system without file locks NewJSONLChangeLog
// returns an error. NewSingleProcessJSONLChangeLog opens the log there, for a
// log that only one process uses.
type JSONLChangeLog struct {
	file     *os.File
	filePath string
	mutex    contextMutex
	maxSize  int64
	closed   bool

	// closeIdle closes the file after each operation. Windows does not rename
	// a file that is open, or rename another one over it, no matter which
	// change log or process has it open.
	closeIdle bool

	// singleProcess says that no other process uses the log, so the log also
	// works where the file lock cannot be taken.
	singleProcess bool

	// dirSynced says that the directory was synced after file was opened. Until
	// then a power loss can take the name of the file, with all that is in it.
	dirSynced bool

	// known has what was found in the segments. It is a pointer, because a map
	// would end that change logs can be compared with ==. It is nil until a segment
	// was read.
	known *knownSegments
}

// NewJSONLChangeLog creates a new JSONL-based change log.
// A log of maxSize bytes or more is rotated. After a call of SetPolicies it moves to
// a backup as soon as every policy that was named has processed all its events. Until
// then it grows beyond maxSize, because a policy does not look for events in a backup.
// Without a call of SetPolicies nobody knows which policies need the events, and after
// one without a policy the next one is not known yet. The log then moves at once to a segment, the file <log>.seg000001 and so on. The segments
// still belong to the log: GetUnprocessed and MarkProcessed also work on the events
// in them, and they stay until SetPolicies names the policies or Rotate is called.
// The path is resolved once, here: the change log and the files beside it stay
// where they are when the process changes its working directory or somebody
// changes a symbolic link in the path.
// Where the lock against other processes cannot be taken, the error says so. It
// is errors.ErrUnsupported when the platform or the file system has no file locks.
func NewJSONLChangeLog(filePath string, maxSize int64) (*JSONLChangeLog, error) {
	return newJSONLChangeLog(filePath, maxSize, runtime.GOOS == "windows")
}

// NewSingleProcessJSONLChangeLog is NewJSONLChangeLog for a log that no other
// process uses. The caller has to make sure of that. The log also works where
// the lock against other processes cannot be taken. Any number of change logs
// in this process can still be open on the same path.
func NewSingleProcessJSONLChangeLog(filePath string, maxSize int64) (*JSONLChangeLog, error) {
	return openJSONLChangeLog(filePath, maxSize, runtime.GOOS == "windows", true)
}

func newJSONLChangeLog(filePath string, maxSize int64, closeIdle bool) (*JSONLChangeLog, error) {
	return openJSONLChangeLog(filePath, maxSize, closeIdle, false)
}

func openJSONLChangeLog(filePath string, maxSize int64, closeIdle, singleProcess bool) (*JSONLChangeLog, error) {
	// Also for an absolute path: filepath.Dir cleans link/../log to the directory
	// of the link, and the system opens the log in another one.
	filePath, err := absolutePath(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve change log file: %w", err)
	}

	if closeIdle {
		// Another writer can be about to rename the file.
		lockPath := filePath
		if target, err := filepath.EvalSymlinks(filePath); err == nil {
			lockPath = target
		}
		unlock, err := lockChangeLog(context.Background(), lockPath, singleProcess)
		if err != nil {
			return nil, fmt.Errorf("failed to lock change log: %w", err)
		}
		defer unlock()
	}

	file, err := os.OpenFile(filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- filePath from configuration, not user input
	if err != nil {
		return nil, fmt.Errorf("failed to open change log file: %w", err)
	}

	// A rewrite or a rotation renames the file. Through a symbolic link that
	// would replace the link and leave the log in two files, so the log works
	// on the file that the link names.
	if info, err := os.Lstat(filePath); err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(filePath)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("failed to resolve change log file: %w", err), file.Close())
		}
		filePath = target
	}

	cl := &JSONLChangeLog{
		file:          file,
		filePath:      filePath,
		maxSize:       maxSize,
		closeIdle:     closeIdle,
		singleProcess: singleProcess,
	}
	if closeIdle {
		cl.closeFile()
		return cl, nil
	}
	// A log that cannot be locked is refused here and not at the first change.
	unlock, err := cl.lockLog(context.Background())
	if err != nil {
		return nil, errors.Join(err, cl.Close())
	}
	unlock()
	return cl, nil
}

// closeFile closes the log file. Everything in it is already synced, so an error
// changes nothing. The next operation opens it again via ensureFile.
func (cl *JSONLChangeLog) closeFile() {
	if cl.file != nil {
		_ = cl.file.Close()
		cl.file = nil
	}
}

// ensureFile lazily (re)opens the log file when it was closed after the last
// operation, or when a prior rotation or rewrite failed and left the handle nil. A changelog that has been explicitly closed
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
	cl.file, cl.dirSynced = file, false
	return nil
}

// syncNames makes the name of the open log file durable. The file can be new,
// or another handle can have renamed it into place and failed to sync, so each
// handle does this once for each file that it opens.
func (cl *JSONLChangeLog) syncNames() error {
	if cl.dirSynced {
		return nil
	}
	if err := cl.syncLogDir(); err != nil {
		return err
	}
	cl.dirSynced = true
	return nil
}

// syncLogDir makes the names of all files of the log durable.
func (cl *JSONLChangeLog) syncLogDir() error {
	if err := syncDir(filepath.Dir(cl.filePath)); err != nil {
		return fmt.Errorf("failed to sync the directory of the change log: %w", err)
	}
	return nil
}

// lockLog takes the lock that all writers of the log share and makes sure that
// the open file is the one at the path of the log: another writer can have
// renamed it before the lock was taken. Nothing that was read from the file
// before lockLog is valid after it. When the context ends during the wait for the other
// writers, its error is returned. Must be called with the mutex held.
func (cl *JSONLChangeLog) lockLog(ctx context.Context) (unlock func(), err error) {
	if cl.closed {
		return nil, ErrChangeLogClosed
	}
	if !cl.closeIdle { // otherwise the file is opened only with the lock held
		if err := cl.ensureFile(); err != nil {
			return nil, err
		}
	}
	unlockPath, err := lockChangeLog(ctx, cl.filePath, cl.singleProcess)
	if err != nil {
		return nil, fmt.Errorf("failed to lock change log: %w", err)
	}
	unlock = func() {
		if cl.closeIdle {
			cl.closeFile()
		}
		unlockPath()
	}
	if err := cl.refreshFile(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// refreshFile opens the log file when it is not open, or when the path of the
// log no longer names the open file.
func (cl *JSONLChangeLog) refreshFile() error {
	if cl.file == nil {
		return cl.ensureFile()
	}
	opened, err := cl.file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}
	current, err := os.Stat(cl.filePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to stat file: %w", err)
	}
	if err == nil && os.SameFile(opened, current) {
		return nil
	}
	cl.closeFile()
	return cl.ensureFile()
}

// RecordChange records a new change event to the log and syncs it to disk.
// An event without a key or with an operation other than "put" and "delete" is an
// error, and so is one that takes more than 4 MiB in the log or whose key or
// policy id is not valid UTF-8. A log that has reached its maximum size first moves to
// a segment, unless SetPolicies has named a policy. The new event is pending, so nothing
// moves to a backup here but when the event is marked as processed. Safe for
// concurrent use.
func (cl *JSONLChangeLog) RecordChange(event ChangeEvent) error {
	if event.Key == "" || event.Operation == "" {
		return errChangeEventIncomplete
	}
	if !supportedOperation(event.Operation) {
		return errOperationUnsupported
	}
	if !utf8.ValidString(event.Key) {
		return errChangeKeyInvalid
	}
	for policyID := range event.Processed {
		if err := checkPolicyID(policyID); err != nil {
			return err
		}
	}

	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(context.Background())
	if err != nil {
		return err
	}
	defer unlock()

	// Initialize Processed map if nil
	if event.Processed == nil {
		event.Processed = make(map[string]bool)
	}

	// Set timestamp if not already set
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	// Marshal event to JSON
	data, err := json.Marshal(struct {
		ChangeEvent
		ID string `json:"id"`
	}{event, rand.Text()})
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}
	if len(data) > maxEventSize {
		return errChangeEventTooLong
	}

	if err := cl.endLastLine(); err != nil {
		return fmt.Errorf("failed to write event: %w", err)
	}

	err = cl.rotateFull()
	if errors.Is(err, errRotationNotDurable) {
		return err
	}
	if err != nil {
		// The event can still be recorded in the full log.
		slog.Warn("The change log is not rotated", "error", err)
	}
	if err := cl.ensureFile(); err != nil {
		return err
	}
	// Before the write, so that a failure leaves no event that the caller
	// believes is not recorded.
	if err := cl.syncNames(); err != nil {
		return err
	}

	// Write to file with newline
	_, err = cl.file.Write(append(data, '\n'))
	if err != nil {
		return fmt.Errorf("failed to write event: %w", err)
	}

	// Sync to disk for durability
	if err := syncLog(cl.file); err != nil {
		return fmt.Errorf("failed to sync file: %w", err)
	}

	return nil
}

// endLastLine makes sure that the next event starts on a new line (must be
// called with the log locked). After a crash or a failed write the last line
// can lack its newline. A whole event gets the newline. A fragment would turn
// into a damaged line that stops the replication, so it moves to the file
// <log>.partial, where it can still be looked at. So does a last line that is
// longer than any event. A line that is damaged and not cut off, and an event with an
// operation that is not supported, stay, and the next sync names their line.
func (cl *JSONLChangeLog) endLastLine() error {
	info, err := cl.file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}
	size := info.Size()
	if size == 0 {
		return nil
	}
	last := make([]byte, 1)
	if _, err := cl.file.ReadAt(last, size-1); err != nil {
		return fmt.Errorf("failed to read the last line: %w", err)
	}
	if last[0] == '\n' {
		return nil
	}

	start, err := cl.lastLineStart(size)
	if err != nil {
		return fmt.Errorf("failed to read the last line: %w", err)
	}
	length := size - start
	if length <= maxLineSize {
		line := make([]byte, length)
		if _, err := cl.file.ReadAt(line, start); err != nil {
			return fmt.Errorf("failed to read the last line: %w", err)
		}
		if _, err := parseLine(line); !errors.Is(err, errLineCutOff) {
			if _, err := cl.file.Write([]byte{'\n'}); err != nil {
				return fmt.Errorf("failed to end the last line: %w", err)
			}
			return nil
		}
	}

	partialPath := cl.filePath + ".partial"
	if err := appendLine(partialPath, io.NewSectionReader(cl.file, start, length)); err != nil {
		return fmt.Errorf("failed to save the cut-off last line: %w", err)
	}
	// Windows does not truncate through a handle that is open for appending.
	// os.Truncate uses one of its own.
	if err := os.Truncate(cl.filePath, start); err != nil {
		return fmt.Errorf("failed to remove the cut-off last line: %w", err)
	}
	slog.Warn("The last line of the change log was cut off and is moved to another file",
		"file", cl.filePath, "moved_to", partialPath, "bytes", length)
	return nil
}

// lastLineRead is how much lastLineStart reads at once.
const lastLineRead = 4096

// lastLineStart returns where the last line of the log starts. The log has size
// bytes and no newline at its end. It is read from the end, because a log can
// be large.
func (cl *JSONLChangeLog) lastLineStart(size int64) (int64, error) {
	buffer := make([]byte, lastLineRead)
	for end := size; end > 0; {
		part := buffer[:min(end, lastLineRead)]
		end -= int64(len(part))
		if _, err := cl.file.ReadAt(part, end); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(part, '\n'); i >= 0 {
			return end + int64(i) + 1, nil
		}
	}
	return 0, nil
}

// appendLine copies a line to the end of a file, adds the newline and syncs the
// file and its directory to disk, so the caller can remove the line from where
// it was. When that fails, the file gets its old size back: the caller tries
// again at the next change, and each try could leave a large part.
func appendLine(path string, line io.Reader) error {
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600) // #nosec G304 -- path from configuration
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	if _, err = io.Copy(file, line); err == nil {
		_, err = file.Write([]byte{'\n'})
	}
	err = errors.Join(err, file.Sync(), file.Close())
	if err == nil {
		// Also when the file is not new: the directory was not synced if that
		// failed the last time.
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return errors.Join(err, os.Truncate(path, info.Size()))
	}
	return nil
}

// GetUnprocessed returns all events not yet processed by the given policy.
// A line that cannot be read is an error: the change in it must not be lost
// without a word. The exception is a last line without a newline, which a
// crash in the middle of RecordChange leaves: it is logged as a warning.
// Only the returned events are kept in memory, not the whole log.
// The events in the segments of the log come first, so the order is that in which
// the events were recorded.
// It only reads: the rotation by size does not wait for a policy because of it,
// but for the policies that SetPolicies has named.
// Safe for concurrent use.
func (cl *JSONLChangeLog) GetUnprocessed(policyID string) ([]ChangeEvent, error) {
	var events []ChangeEvent
	err := cl.scanPending(context.Background(), policyID, false, func(event pendingEvent) {
		events = append(events, event.ChangeEvent)
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// pendingEvent is an event that a policy has not processed yet, with its id, the
// number of its segment, which is 0 in the active log, and the number of its line in
// that file. A line keeps its number when the active log moves to a segment. After a
// rotation to a backup another event can have the numbers, but not the id.
type pendingEvent struct {
	ChangeEvent
	id      string
	segment int
	line    int
}

// pending is GetUnprocessed for a sync, with the place of each event for
// acknowledge. When the log has a list of policies, the policy is added to it, so
// the log is not rotated by its size before the policy has processed the events.
func (cl *JSONLChangeLog) pending(ctx context.Context, policyID string) ([]pendingEvent, error) {
	var events []pendingEvent
	err := cl.scanPending(ctx, policyID, true, func(event pendingEvent) {
		events = append(events, event)
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// scanPending locks the log and hands each event that the policy has not
// processed yet to use. With enroll it first adds the policy to the list. When the context
// ends before the log is locked, its error is returned.
func (cl *JSONLChangeLog) scanPending(ctx context.Context, policyID string, enroll bool, use func(event pendingEvent)) error {
	if err := checkPolicyID(policyID); err != nil {
		return err
	}
	if err := cl.mutex.lockUntilDone(ctx); err != nil {
		return fmt.Errorf("failed to lock change log: %w", err)
	}
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	if enroll {
		if err := cl.enrollPolicy(policyID); err != nil {
			return err
		}
	}

	usePending := func(segment int) func(event loggedEvent) {
		line := 0
		return func(event loggedEvent) {
			line++
			if !event.Processed[policyID] {
				use(pendingEvent{ChangeEvent: event.ChangeEvent, id: event.id, segment: segment, line: line})
			}
		}
	}
	segments, err := cl.segments()
	if err != nil {
		return err
	}
	for _, segment := range segments {
		if done, ok := cl.knownSegment(segment); ok && done.by(policyID) {
			continue
		}
		if err := cl.scanSegment(segment, usePending(segment)); err != nil {
			return err
		}
	}
	fragment, err := cl.scanLog(usePending(0))
	if err != nil {
		return err
	}
	if len(fragment) > 0 {
		slog.Warn("The last line of the change log is cut off and is not used",
			"file", cl.filePath, "bytes", len(fragment))
	}
	return nil
}

// loggedEvent is an event with its id and its line in the log, without the
// newline. RecordChange gives each event an id of its own. The id is empty in a
// line from a version that wrote none.
type loggedEvent struct {
	ChangeEvent
	id   string // as in the line, with its quotes
	line []byte
}

// scanLog is scanFile for the active log (must be called with the log locked).
func (cl *JSONLChangeLog) scanLog(use func(event loggedEvent)) (fragment []byte, err error) {
	return scanFile(cl.file, cl.filePath, use)
}

// scanFile reads a file of the log one line at a time and hands each event to use
// (must be called with the log locked). The line of the event is valid only until use
// returns, so the memory for a scan does not grow with the log.
// The fragment is the last line when it has no newline and is cut off. Any other
// line that cannot be read is an error with the file and the line number.
// The error leaves out the cause, because the messages of encoding/json quote
// the content of the line. A line that is too long is damaged also without a
// newline: no crash leaves one, and it can hold many changes.
func scanFile(file *os.File, path string, use func(event loggedEvent)) (fragment []byte, err error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to seek to start: %w", err)
	}

	reader := bufio.NewReader(file)
	var line []byte
	for number := 1; ; number++ {
		line, err = readLine(reader, line[:0])
		if errors.Is(err, errLineTooLong) {
			return nil, fmt.Errorf("%w: %s: line %d is longer than %d bytes", errChangeLogDamaged, path, number, maxLineSize)
		}
		atEnd := errors.Is(err, io.EOF)
		if err != nil && !atEnd {
			return nil, fmt.Errorf("failed to read change log: %w", err)
		}
		if len(line) == 0 {
			return nil, nil
		}

		event, err := parseLine(line)
		switch {
		case err == nil:
			event.line = bytes.TrimSuffix(line, []byte{'\n'})
			use(event)
		case errors.Is(err, errOperationUnsupported):
			return nil, fmt.Errorf("%w: %s: line %d has an operation other than put and delete", errChangeLogDamaged, path, number)
		case atEnd && errors.Is(err, errLineCutOff):
			return line, nil
		default:
			return nil, fmt.Errorf("%w: %s: line %d cannot be read", errChangeLogDamaged, path, number)
		}
		if atEnd {
			return nil, nil
		}
	}
}

// errLineTooLong is the error of readLine for a line over maxLineSize.
var errLineTooLong = errors.New("line is too long")

// readLine appends the next line, with its newline, to buf. At the end of the
// input the error is io.EOF, also for a last line without a newline. A line that
// is too long is not read to its end.
func readLine(reader *bufio.Reader, buf []byte) ([]byte, error) {
	for {
		part, err := reader.ReadSlice('\n')
		buf = append(buf, part...)
		if len(bytes.TrimSuffix(buf, []byte{'\n'})) > maxLineSize {
			return buf, errLineTooLong
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

// parseLine decodes one line of the log. The log is always written as valid
// UTF-8, and encoding/json would replace a damaged byte in a key without an
// error, so a line that is not valid UTF-8 is refused. So is a line without one
// of the fields that every event has, such as null or {}. Other fields may be
// missing, and unknown ones, from a later version, are allowed. The error is
// errOperationUnsupported for a whole event that no sync can apply,
// errLineCutOff for the start of a line, and errLineUnreadable for any other line
// that is refused.
func parseLine(line []byte) (event loggedEvent, err error) {
	var written struct {
		Key       json.RawMessage `json:"key"`
		ID        json.RawMessage `json:"id"`
		Processed writtenMarks    `json:"processed"`
	}
	if !utf8.Valid(line) || json.Unmarshal(line, &event.ChangeEvent) != nil || json.Unmarshal(line, &written) != nil {
		if cutOff(line) {
			return loggedEvent{}, errLineCutOff
		}
		return loggedEvent{}, errLineUnreadable
	}
	if event.Key == "" || event.Operation == "" || event.Timestamp.IsZero() || written.Processed == nil ||
		!isExact(written.Key) || !isExact(written.Processed) {
		return loggedEvent{}, errLineUnreadable
	}
	if !supportedOperation(event.Operation) {
		return loggedEvent{}, errOperationUnsupported
	}
	event.id = string(written.ID)
	return event, nil
}

// writtenMarks is the text of each processed field of a line. The decoder adds the
// marks of all of them to one map, so the text of the last one is not enough.
type writtenMarks []byte

// UnmarshalJSON adds the text of one more field.
func (m *writtenMarks) UnmarshalJSON(text []byte) error {
	*m = append(*m, text...)
	return nil
}

// isExact tells whether each string in valid JSON text stands for exactly one Go string.
// An escape for one half of a surrogate pair stands for no character. The decoder puts
// U+FFFD in its place, which is a valid character of another key or policy id.
func isExact(text []byte) bool {
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			continue
		}
		first, ok := escapedUnit(text[i:])
		if !ok {
			i++ // a short escape, such as \\ or \n
			continue
		}
		i += len(`\uffff`) - 1
		if !utf16.IsSurrogate(first) {
			continue
		}
		second, ok := escapedUnit(text[i+1:])
		if !ok || utf16.DecodeRune(first, second) == utf8.RuneError {
			return false
		}
		i += len(`\uffff`)
	}
	return true
}

// escapedUnit returns the UTF-16 code unit of the \u escape that text begins with.
func escapedUnit(text []byte) (rune, bool) {
	if len(text) < len(`\uffff`) || text[0] != '\\' || text[1] != 'u' {
		return 0, false
	}
	unit, err := strconv.ParseUint(string(text[2:len(`\uffff`)]), 16, 16)
	return rune(unit), err == nil
}

// cutOff tells whether the line is the start of a JSON text whose end is missing.
// After a crash the file can be longer than what was written to it. The rest then
// reads as zeros, which no JSON text has, so they do not count.
func cutOff(line []byte) bool {
	var value json.RawMessage
	err := json.NewDecoder(bytes.NewReader(bytes.TrimRight(line, "\x00"))).Decode(&value)
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// supportedOperation tells whether a sync can apply the operation.
func supportedOperation(operation string) bool {
	return operation == operationPut || operation == operationDelete
}

// processedEvents collects which policies have processed every event of a file.
type processedEvents struct {
	events   int
	policies map[string]bool
}

func (p *processedEvents) add(event ChangeEvent) {
	p.events++
	if p.events == 1 {
		p.policies = maps.Clone(event.Processed)
	}
	maps.DeleteFunc(p.policies, func(policyID string, _ bool) bool { return !event.Processed[policyID] })
}

// by tells whether each of the policies has processed every event.
func (p processedEvents) by(policyIDs ...string) bool {
	return p.events == 0 || !slices.ContainsFunc(policyIDs, func(policyID string) bool { return !p.policies[policyID] })
}

// knownSegments keeps what was found in each segment, so that a segment is not
// read again for a policy that has nothing left to do in it. The segments stay as
// long as nobody has named the policies, so there can be many.
type knownSegments struct {
	states map[int]segmentState
}

// segmentState is what a segment had in it when it was the file that info names.
type segmentState struct {
	info os.FileInfo
	done processedEvents
}

// segmentPath is the name of a segment. It is no longer than that of a backup, so
// it asks for no shorter name of the log.
func (cl *JSONLChangeLog) segmentPath(segment int) string {
	return fmt.Sprintf("%s.seg%06d", cl.filePath, segment)
}

// segments returns the numbers of the segments, the oldest first (must be called
// with the log locked). A segment is a full log that was moved out of the way while
// nobody had named the policies that need its events. The segments and the active log
// together have every event since the last rotation to a backup, without a gap: a
// policy that found an old delete but not the later put would delete a live object.
// The oldest segments move to backups first, and each move is durable before the next
// one. So the first number can be any, also after a crash, but a number that is missing
// between two others is damage: the error names the file, and no caller uses the rest.
// A name counts as the file system reads it: where changes.jsonl opens a log that is
// called Changes.jsonl, the segments of both spellings are those of one log.
func (cl *JSONLChangeLog) segments() ([]int, error) {
	entries, err := readLogDir(filepath.Dir(cl.filePath))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look for the segments of the change log: %w", err)
	}
	var segments []int
	for _, entry := range entries {
		suffix := filepath.Ext(entry.Name())
		if len(suffix) <= len(".seg") || !strings.EqualFold(suffix[:len(".seg")], ".seg") {
			continue
		}
		segment, err := strconv.Atoi(suffix[len(".seg"):])
		if err != nil || segment <= 0 {
			continue
		}
		if entry.Name() != filepath.Base(cl.segmentPath(segment)) {
			// The file system decides whether this is another spelling of the
			// name or a segment of another log.
			if _, err := os.Lstat(cl.segmentPath(segment)); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, fmt.Errorf("failed to look for a segment of the change log: %w", err)
			}
		}
		segments = append(segments, segment)
	}
	slices.Sort(segments)
	segments = slices.Compact(segments)
	for i, segment := range segments[min(1, len(segments)):] {
		if missing := segments[i] + 1; missing != segment {
			return nil, fmt.Errorf("%w: the segment %s is missing", errChangeLogDamaged, cl.segmentPath(missing))
		}
	}
	return segments, nil
}

// scanSegment is scanFile for a segment. A log moves to a segment only with a whole
// last line, so a cut-off one is damage.
func (cl *JSONLChangeLog) scanSegment(segment int, use func(event loggedEvent)) error {
	path := cl.segmentPath(segment)
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("failed to open a segment of the change log: %w", err)
	}
	defer func() { _ = file.Close() }() // it was only read

	var done processedEvents
	fragment, err := scanFile(file, path, func(event loggedEvent) {
		done.add(event.ChangeEvent)
		use(event)
	})
	if err != nil {
		return err
	}
	if len(fragment) > 0 {
		return fmt.Errorf("%w: %s: the last line cannot be read", errChangeLogDamaged, path)
	}
	cl.rememberSegment(segment, done)
	return nil
}

// rememberSegment keeps what was found in the segment.
func (cl *JSONLChangeLog) rememberSegment(segment int, done processedEvents) {
	info, err := os.Stat(cl.segmentPath(segment))
	if err != nil {
		return // it is read again
	}
	if cl.known == nil {
		cl.known = &knownSegments{states: make(map[int]segmentState)}
	}
	cl.known.states[segment] = segmentState{info: info, done: done}
}

// knownSegment returns what an earlier look found in the segment. It is not ok when
// the file was not read yet or has changed since, also by another process.
func (cl *JSONLChangeLog) knownSegment(segment int) (done processedEvents, ok bool) {
	if cl.known == nil {
		return processedEvents{}, false
	}
	state, ok := cl.known.states[segment]
	if !ok {
		return processedEvents{}, false
	}
	info, err := os.Stat(cl.segmentPath(segment))
	if err != nil || !os.SameFile(info, state.info) || info.Size() != state.info.Size() || !info.ModTime().Equal(state.info.ModTime()) {
		delete(cl.known.states, segment)
		return processedEvents{}, false
	}
	return state.done, true
}

// readSegment returns what is in the segment and reads it only when that is not known.
func (cl *JSONLChangeLog) readSegment(segment int) (processedEvents, error) {
	if done, ok := cl.knownSegment(segment); ok {
		return done, nil
	}
	var done processedEvents
	err := cl.scanSegment(segment, func(event loggedEvent) { done.add(event.ChangeEvent) })
	return done, err
}

// setProcessed returns a line of the log with another value in its processed
// field. All other bytes stay as they are, so a field that only a later version
// knows is not lost.
func setProcessed(line []byte, processed map[string]bool) ([]byte, error) {
	value, err := json.Marshal(processed)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	if _, err := decoder.Token(); err != nil { // the opening brace
		return nil, err
	}
	var changed []byte
	copied := 0
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var old json.RawMessage
		if err := decoder.Decode(&old); err != nil {
			return nil, err
		}
		// encoding/json also ignores the case of a field name.
		if field, ok := name.(string); !ok || !strings.EqualFold(field, "processed") {
			continue
		}
		end := int(decoder.InputOffset())
		changed = append(changed, line[copied:end-len(old)]...)
		changed = append(changed, value...)
		copied = end
	}
	return append(changed, line[copied:]...), nil
}

// MarkProcessed marks every event of the key that is in the log now as processed
// by the given policy.
// Safe for concurrent use. It rewrites the active file, and each segment that has
// such an event, and changes nothing but the processed field of the events. A line
// that cannot be read is an error and leaves the files as they are. A cut-off last
// line stays in the file. A log that has reached its maximum size moves to a backup
// when no event in it is left to process for this policy and for those that
// SetPolicies has named, and to a segment while SetPolicies has named none.
// Syncer.SyncIncremental does not use it for this change log: it marks only the
// events that it has read, not one that was recorded in the meantime.
func (cl *JSONLChangeLog) MarkProcessed(key, policyID string) error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(context.Background())
	if err != nil {
		return err
	}
	defer unlock()

	return cl.markEvents(key, policyID, nil)
}

// acknowledge marks an event from pending as processed by the policy, and with
// it the earlier events of the same key: the policy has read them too, and this
// event replaces what they have done to the object. A later event stays pending.
// The event is also found when the log has moved to a segment since it was read. When
// its line is in a backup, nothing is marked and the error is errChangeEventRotated.
// Nothing is marked either when the context ends before the log is locked, and the error
// is that of the context. A rewrite that has begun is not interrupted.
func (cl *JSONLChangeLog) acknowledge(ctx context.Context, event pendingEvent, policyID string) error {
	if err := cl.mutex.lockUntilDone(ctx); err != nil {
		return fmt.Errorf("failed to lock change log: %w", err)
	}
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	return cl.markEvents(event.Key, policyID, &event)
}

// sameChange tells whether the fields of two events are the same apart from who
// has processed them. Two events can have the same fields, so the id decides
// where there is one.
func sameChange(a, b ChangeEvent) bool {
	return a.Key == b.Key && a.Operation == b.Operation && a.Timestamp.Equal(b.Timestamp) &&
		a.ETag == b.ETag && a.Size == b.Size
}

// markEvents rewrites the log with the events of the key marked as processed by
// the policy (must be called with the log locked). It marks them up to the event
// last, or all of them when last is nil. Then it rotates the log when that is due.
func (cl *JSONLChangeLog) markEvents(key, policyID string, last *pendingEvent) error {
	if err := checkPolicyID(policyID); err != nil {
		return err
	}
	policies, policiesErr := cl.readPolicies()
	rewrites, err := cl.replaceMarked(logRewrite{key: key, policyIDs: []string{policyID}, last: last, policies: policies})
	if err != nil {
		return err
	}
	if err := cl.rotateMarked(rewrites, policies, policyID, policiesErr); err != nil {
		// The events are marked. An error would say that they are not.
		slog.Warn("The change log is not rotated", "error", err)
	}
	return nil
}

// replaceMarked replaces the files of the log that have an event to mark (must be called
// with the log locked) and returns what it has written, the oldest file first.
// Each new file is written line by line beside the old one. They replace the old ones
// only when all of them were written and last was found in its line. After any error
// before that the log is as it was. The oldest file is replaced first, and its new
// name is on disk before the next one is replaced. So an error or a power loss in
// between leaves only later events pending, which the policy then processes again.
func (cl *JSONLChangeLog) replaceMarked(mark logRewrite) ([]*logRewrite, error) {
	segments, err := cl.segments()
	if err != nil {
		return nil, err
	}
	rewrites, err := cl.rewriteFiles(segments, mark)
	defer func() {
		for _, rewrite := range rewrites {
			if rewrite.tmpName != "" {
				_ = os.Remove(rewrite.tmpName)
			}
		}
	}()
	if err != nil {
		return nil, err
	}
	if len(segments) > 0 {
		// An earlier call, also one of another process, can have marked a segment and
		// then failed to sync its name. That mark has to be durable before a newer one.
		if err := cl.syncLogDir(); err != nil {
			return nil, err
		}
	}
	for _, rewrite := range rewrites {
		tmpName := rewrite.tmpName
		rewrite.tmpName = "" // replaceLog and replaceSegment remove it
		if rewrite.segment == 0 {
			err = cl.replaceLog(tmpName)
		} else {
			err = cl.replaceSegment(rewrite.segment, tmpName, rewrite.done)
		}
		if err != nil {
			return nil, err
		}
	}
	return rewrites, nil
}

// rewriteFiles writes the new files for replaceMarked and returns them, the oldest
// first, also when there is an error. It leaves out a segment without an event to
// mark. The active log is always written when no last event is given.
func (cl *JSONLChangeLog) rewriteFiles(segments []int, mark logRewrite) ([]*logRewrite, error) {
	newest, err := cl.rewriteNewest(segments, mark)
	if err != nil {
		return nil, err
	}

	mark.last = nil // everything in an older file is before the last event
	var rewrites []*logRewrite
	for _, segment := range segments {
		if newest.segment != 0 && segment >= newest.segment {
			break
		}
		if done, ok := cl.knownSegment(segment); ok && done.by(mark.policyIDs...) {
			continue
		}
		found := false
		err := cl.scanSegment(segment, func(event loggedEvent) {
			found = found || mark.covers(event.Key) && slices.ContainsFunc(mark.policyIDs, func(policyID string) bool {
				return !event.Processed[policyID]
			})
		})
		if err != nil {
			return append(rewrites, newest), err
		}
		if !found {
			continue
		}
		rewrite, err := cl.writeMarked(segment, mark)
		if err != nil {
			return append(rewrites, newest), err
		}
		rewrites = append(rewrites, rewrite)
	}
	return append(rewrites, newest), nil
}

// rewriteNewest writes the new file for the last file that has an event to mark. For
// an event from the active log that is the active log, or a segment when the log has
// moved there since. The number of the segment is then not known to the event.
func (cl *JSONLChangeLog) rewriteNewest(segments []int, mark logRewrite) (*logRewrite, error) {
	if mark.last == nil {
		return cl.writeMarked(0, mark)
	}
	if segment := mark.last.segment; segment != 0 {
		if !slices.Contains(segments, segment) {
			return nil, errChangeEventRotated
		}
		return cl.writeMarked(segment, mark)
	}
	rewrite, err := cl.writeMarked(0, mark)
	for _, segment := range slices.Backward(segments) {
		if !errors.Is(err, errChangeEventRotated) {
			break
		}
		rewrite, err = cl.writeMarked(segment, mark)
	}
	return rewrite, err
}

// writeMarked writes the new file for a segment, or for the active log when the
// number is 0, beside the old one.
func (cl *JSONLChangeLog) writeMarked(segment int, mark logRewrite) (*logRewrite, error) {
	rewrite := &mark
	rewrite.segment = segment
	tmpName, err := cl.createTemp(func(out *bufio.Writer) error {
		rewrite.out = out
		var fragment []byte
		var err error
		if segment == 0 {
			fragment, err = cl.scanLog(rewrite.add)
		} else {
			err = cl.scanSegment(segment, rewrite.add)
		}
		if err != nil {
			return err
		}
		rewrite.cut = len(fragment) > 0
		return rewrite.finish(fragment)
	})
	if err != nil {
		return nil, err
	}
	rewrite.tmpName = tmpName
	return rewrite, nil
}

// logRewrite writes the lines of a file of the log to out, with the events that replaceMarked
// has to mark changed. It keeps no event, so its memory does not grow with the log.
// A failed write needs no check here: out keeps the error and returns it from Flush.
type logRewrite struct {
	key       string
	all       bool     // every key, not only key
	policyIDs []string // the policies that get the marks
	last      *pendingEvent
	policies  []string // those that need the log, nil without a list
	segment   int      // 0 for the active log
	tmpName   string   // from createTemp
	out       *bufio.Writer

	lines int
	size  int64
	cut   bool // the last line is cut off
	done  processedEvents
	err   error
}

// covers tells whether the events of the key are to be marked.
func (r *logRewrite) covers(key string) bool {
	return r.all || key == r.key
}

// add takes the next event of the log. After an error it writes nothing more.
func (r *logRewrite) add(event loggedEvent) {
	r.lines++
	if r.last != nil && r.lines == r.last.line &&
		(event.id != r.last.id || !sameChange(event.ChangeEvent, r.last.ChangeEvent)) {
		r.err = errChangeEventRotated
	}
	if r.err != nil {
		return
	}

	line := event.line
	if r.covers(event.Key) && (r.last == nil || r.lines <= r.last.line) {
		if event.Processed == nil {
			event.Processed = make(map[string]bool)
		}
		for _, policyID := range r.policyIDs {
			event.Processed[policyID] = true
		}
		marked, err := setProcessed(line, event.Processed)
		if err == nil && len(marked) > maxLineSize && r.policies != nil {
			// The marks of policies that no longer need the log take the space.
			maps.DeleteFunc(event.Processed, func(policyID string, _ bool) bool {
				return !slices.Contains(r.policyIDs, policyID) && !slices.Contains(r.policies, policyID)
			})
			marked, err = setProcessed(line, event.Processed)
		}
		if err == nil && len(marked) > maxLineSize {
			err = errChangeEventTooLong
		}
		if err != nil {
			r.err = fmt.Errorf("failed to mark event: %w", err)
			return
		}
		line = marked
	}
	r.done.add(event.ChangeEvent)

	_, _ = r.out.Write(line)
	_ = r.out.WriteByte('\n')
	r.size += int64(len(line)) + 1
}

// finish ends the rewrite after the last event with the cut-off last line, if the
// log has one. The error says why the new log must not replace the old one.
func (r *logRewrite) finish(fragment []byte) error {
	if r.last != nil && r.lines < r.last.line {
		return errChangeEventRotated
	}
	if r.err != nil {
		return r.err
	}
	_, _ = r.out.Write(fragment)
	r.size += int64(len(fragment))
	return nil
}

// rotateMarked rotates the log when that is due after markEvents has replaced files
// of it (must be called with the log locked). Without a list of policies nobody knows
// who needs the events: a log from an earlier version has no list, and its events name
// only the policies that have processed one of them. An empty list says that the next
// policy is not known yet, and a sync that reads the log before it is added needs every
// event. So in both cases a full log
// moves to a segment, and no segment moves to a backup. With a policy in the list, a
// file moves to a backup when each policy of the list and policyID, which has marked the
// events, have processed every event in it and in the older files. The error policiesErr
// is that of readPolicies.
func (cl *JSONLChangeLog) rotateMarked(
	rewrites []*logRewrite, policies []string, policyID string, policiesErr error,
) error {
	newest := rewrites[len(rewrites)-1]
	full := newest.segment == 0 && newest.size >= cl.maxSize && !newest.cut
	if errors.Is(policiesErr, os.ErrNotExist) || (policiesErr == nil && len(policies) == 0) {
		if !full || newest.lines == 0 {
			return nil
		}
		return cl.rotateToSegment(newest.done)
	}
	if policiesErr != nil {
		if !full {
			return nil
		}
		return policiesErr
	}

	policies = append(policies, policyID)
	full = full && newest.done.by(policies...)
	processed := slices.ContainsFunc(rewrites, func(rewrite *logRewrite) bool {
		return rewrite.segment != 0 && rewrite.done.by(policies...)
	})
	if !full && !processed {
		return nil
	}
	left, err := cl.retireSegments(policies)
	if err != nil || left || !full {
		return err
	}
	return cl.rotate()
}

// rotateFull moves the log to a segment before the next event is written, when it is
// full and no policy is named (must be called with the log locked). That is so before
// the first call of SetPolicies and after one without a policy: no acknowledgement then
// moves the log. A log with a line that cannot be read stays where it is.
func (cl *JSONLChangeLog) rotateFull() error {
	info, err := cl.file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}
	if info.Size() == 0 || info.Size() < cl.maxSize {
		return nil
	}
	policies, err := cl.readPolicies()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(policies) > 0 {
		return nil
	}
	var done processedEvents
	if _, err := cl.scanLog(func(event loggedEvent) { done.add(event.ChangeEvent) }); err != nil {
		return err
	}
	return cl.rotateToSegment(done)
}

// rotateToSegment moves the log to a new segment (must be called with the log locked).
// The last line has to be a whole one. No event leaves the log by this.
func (cl *JSONLChangeLog) rotateToSegment(done processedEvents) error {
	segments, err := cl.segments()
	if err != nil {
		return err
	}
	next := 1
	if len(segments) > 0 {
		next = segments[len(segments)-1] + 1
	}
	// A rename replaces what has the name.
	if _, err := os.Lstat(cl.segmentPath(next)); err == nil {
		return fmt.Errorf("%w: %s", errSegmentExists, cl.segmentPath(next))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to look for a segment of the change log: %w", err)
	}
	// A cut-off last line may just have been removed. After the move nothing
	// syncs this file again, and a power loss that brought the line back would
	// make the segment a damaged one.
	if err := syncLog(cl.file); err != nil {
		return fmt.Errorf("failed to sync the full change log: %w", err)
	}
	if err := cl.moveLog(cl.segmentPath(next)); err != nil {
		return err
	}
	cl.rememberSegment(next, done)
	slog.Info("The full change log has moved to a segment, which stays until SetPolicies names the policies",
		"file", cl.filePath, "segment", cl.segmentPath(next))
	if err := cl.ensureFile(); err != nil {
		return fmt.Errorf("%w: %w", errRotationNotDurable, err)
	}
	if err := cl.syncNames(); err != nil {
		return fmt.Errorf("%w: %w", errRotationNotDurable, err)
	}
	return nil
}

// retireSegments moves each segment to a backup in which every policy has processed
// all events (must be called with the log locked). It begins with the oldest one and
// ends at the first one that has to stay, so that the log keeps no gap. It tells
// whether a segment is left.
func (cl *JSONLChangeLog) retireSegments(policies []string) (left bool, err error) {
	segments, err := cl.segments()
	if err != nil {
		return true, err
	}
	for _, segment := range segments {
		done, err := cl.readSegment(segment)
		if err != nil {
			return true, err
		}
		if !done.by(policies...) {
			return true, nil
		}
		if err := cl.retireSegment(segment); err != nil {
			return true, err
		}
	}
	return false, nil
}

// retireSegment moves the oldest segment to a backup. The name is on disk before
// anything newer moves, so a power loss leaves no gap either.
func (cl *JSONLChangeLog) retireSegment(segment int) error {
	backupPath, err := cl.freeBackupPath()
	if err != nil {
		return fmt.Errorf("failed to find a name for the backup: %w", err)
	}
	if err := renameLog(cl.segmentPath(segment), backupPath); err != nil {
		return fmt.Errorf("failed to rename a segment of the change log: %w", err)
	}
	return cl.syncLogDir()
}

// SetPolicies names the policies that need the events of the log, in the file
// <log>.policy, and replaces the names from an earlier call. After such a call the log
// moves to a backup by its size, and only when each of these policies has processed
// every event. Without one, or while no policy is named, it moves to segments, which
// stay and still belong to the log. The call moves the segments to backups that these policies have processed, and
// the others follow when that is done. So name all policies that use the log, also those of
// other processes and those that did not run yet, before the first sync and after
// each change of the policies. A policy that is left out holds up the rotation no
// longer; end its syncs first, because Syncer.SyncIncremental adds its policy to
// the names.
// A policy that the list does not have yet begins after the events that the log has
// now. They are marked as processed by it, so it applies no delete from before its
// time, and a full sync after the call brings the objects. An event that is recorded
// after the call reaches it. So does a policy that a sync adds begin. A policy that the
// list has already keeps its pending events. So do all policies of a call that finds no list, or a
// damaged one, because it does not say which of them are new. In that case name the
// policies that use the log already, or none, and add the new one with a second call.
// Policies whose ids do not fit together into the 4 MiB that an event has for them
// are an error. After an error the call has to be repeated. Safe for concurrent use.
func (cl *JSONLChangeLog) SetPolicies(policyIDs []string) error {
	policies := make([]string, 0, len(policyIDs))
	for _, policyID := range policyIDs {
		if !slices.Contains(policies, policyID) {
			policies = append(policies, policyID)
		}
	}

	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	named, err := cl.readPolicies()
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errPoliciesDamaged) {
		// Nobody knows which policies are new. One that is not would lose its
		// pending events.
		return cl.namePolicies(policies, nil)
	}
	if err != nil {
		return err
	}
	added := slices.DeleteFunc(slices.Clone(policies), func(policyID string) bool {
		return slices.Contains(named, policyID)
	})
	return cl.namePolicies(policies, added)
}

// namePolicies replaces the list of policies and moves the segments to backups that
// they have processed (must be called with the log locked). The events that the log
// has now were recorded before the added policies began: a delete among them can be of
// an object that such a policy has never replicated. So they are marked as processed
// by the added policies, which a sync of any version understands. The marks come first.
// When the list cannot be stored after that, the policies are still new to the next call.
func (cl *JSONLChangeLog) namePolicies(policies, added []string) error {
	if err := checkPolicies(policies); err != nil {
		return err
	}
	if len(added) > 0 {
		if _, err := cl.replaceMarked(logRewrite{all: true, policyIDs: added, policies: policies}); err != nil {
			return fmt.Errorf("failed to begin a new policy after the events of the change log: %w", err)
		}
	}
	if err := cl.storePolicies(policies); err != nil {
		return err
	}
	if len(policies) == 0 {
		return nil // a policy can still be added by its sync
	}
	if _, err := cl.retireSegments(policies); err != nil {
		// The names are stored. An error would say that they are not.
		slog.Warn("The segments of the change log are not moved to backups", "error", err)
	}
	return nil
}

// policiesPath is the file with the ids of the policies that need the log, as a
// JSON array. SetPolicies makes it. An event does not say which policies wait for
// it, and a new log after a rotation says nothing about any. The suffix is no longer
// than that of the other files, so it asks for no shorter name of the log.
func (cl *JSONLChangeLog) policiesPath() string {
	return cl.filePath + ".policy"
}

// readPolicies returns the policies that need the log. The error is
// os.ErrNotExist when nobody has named them yet. Any content but a JSON array of
// ids is an error, and only SetPolicies replaces it: it does not say who needs the
// log.
func (cl *JSONLChangeLog) readPolicies() ([]string, error) {
	data, err := os.ReadFile(cl.policiesPath())
	if err != nil {
		return nil, fmt.Errorf("failed to read the policies of the change log: %w", err)
	}
	// encoding/json takes null for an empty list or an empty id, and replaces
	// a damaged byte or half a surrogate pair in an id, all without an error.
	var ids []*string
	if err := json.Unmarshal(data, &ids); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errPoliciesDamaged, cl.policiesPath(), err)
	}
	if ids == nil || slices.Contains(ids, nil) || !utf8.Valid(data) || !isExact(data) {
		return nil, fmt.Errorf("%w: %s", errPoliciesDamaged, cl.policiesPath())
	}
	policies := make([]string, 0, len(ids))
	for _, id := range ids {
		policies = append(policies, *id)
	}
	return policies, nil
}

// checkPolicyID refuses a policy id whose marks the log could not read back.
func checkPolicyID(policyID string) error {
	if !utf8.ValidString(policyID) { // JSON would store another id
		return errPolicyIDInvalid
	}
	return nil
}

// checkPolicies refuses policies that cannot all mark an event of any size.
func checkPolicies(policies []string) error {
	processed := make(map[string]bool, len(policies))
	for _, policyID := range policies {
		if err := checkPolicyID(policyID); err != nil {
			return err
		}
		processed[policyID] = true
	}
	marks, err := json.Marshal(processed)
	if err != nil {
		return fmt.Errorf("failed to marshal the policies of the change log: %w", err)
	}
	if len(marks) > maxAckSize {
		return errPoliciesTooLong
	}
	return nil
}

// enrollPolicy adds a policy that starts a sync to the list of policies (must be
// called with the log locked). The policy begins after the events that the log has now,
// as with SetPolicies. It does not begin a list: with this policy alone the
// list would lack the others, and the rotation would not wait for them. After an
// error the policy is not registered, also when its id is already in the file.
// In each case the directory is synced: an acknowledgement that failed to do so has
// marked its events, and the sync must not take them for settled before that is durable.
func (cl *JSONLChangeLog) enrollPolicy(policyID string) error {
	policies, err := cl.readPolicies()
	if errors.Is(err, os.ErrNotExist) {
		if err := checkPolicies([]string{policyID}); err != nil {
			return err
		}
		return cl.syncLogDir()
	}
	if err != nil {
		return err
	}
	if slices.Contains(policies, policyID) {
		if err := checkPolicies(policies); err != nil {
			return fmt.Errorf("%w: %s", err, cl.policiesPath())
		}
		return cl.syncPolicies()
	}
	slog.Warn("A sync has added its policy to the change log. The policy begins after the changes that the log has now, "+
		"so it needs a full sync", "file", cl.filePath, "policy", policyID)
	return cl.namePolicies(append(policies, policyID), []string{policyID})
}

// storePolicies replaces the list of policies (must be called with the log locked).
func (cl *JSONLChangeLog) storePolicies(policies []string) error {
	if err := checkPolicies(policies); err != nil {
		return err
	}
	data, err := json.Marshal(policies)
	if err != nil {
		return fmt.Errorf("failed to store the policies of the change log: %w", err)
	}
	tmpName, err := cl.writeTemp(append(data, '\n'))
	if err != nil {
		return fmt.Errorf("failed to store the policies of the change log: %w", err)
	}
	if err := os.Rename(tmpName, cl.policiesPath()); err != nil {
		return errors.Join(fmt.Errorf("failed to store the policies of the change log: %w", err), os.Remove(tmpName))
	}
	return cl.syncPolicies()
}

// syncPolicies makes the name of the list durable. It is also needed for a list that
// is not new: the directory was not synced if that failed the last time, in this
// change log or in another one.
func (cl *JSONLChangeLog) syncPolicies() error {
	if err := syncDir(filepath.Dir(cl.filePath)); err != nil {
		return fmt.Errorf("failed to store the policies of the change log: %w", err)
	}
	return nil
}

// Rotate moves the whole log to a backup now, whatever its size, and each of its
// segments to one of its own. Events that a
// policy has not processed move with it, and no sync looks for them there. So
// stop all writes to the source, sync every policy until GetUnprocessed returns
// nothing for it, rotate, and only then allow writes again: an event recorded
// between the last sync and Rotate would be lost. The rotation by size never
// moves such an event. A log with a line that cannot be read is not rotated, because
// the damage would then be out of sight.
func (cl *JSONLChangeLog) Rotate() error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	return cl.rotate()
}

// rotate moves the segments and the active log to backups (must be called with the log
// locked).
func (cl *JSONLChangeLog) rotate() error {
	if err := cl.ensureFile(); err != nil {
		return err
	}

	// The check only looks for damage and keeps no event. Nothing moves before all
	// files were checked.
	segments, err := cl.segments()
	if err != nil {
		return err
	}
	for _, segment := range segments {
		if _, err := cl.readSegment(segment); err != nil {
			return err
		}
	}
	fragment, err := cl.scanLog(func(loggedEvent) {})
	if err != nil {
		return err
	}
	if len(segments) > 0 {
		// An earlier call can have moved an older segment and then failed to sync that.
		if err := cl.syncLogDir(); err != nil {
			return err
		}
	}
	for _, segment := range segments {
		if err := cl.retireSegment(segment); err != nil {
			return err
		}
	}

	backupPath, err := cl.freeBackupPath()
	if err != nil {
		return fmt.Errorf("failed to find a name for the backup: %w", err)
	}
	if err := cl.moveLog(backupPath); err != nil {
		return err
	}

	if len(fragment) > 0 {
		slog.Warn("The last line of the rotated change log is cut off",
			"file", backupPath, "bytes", len(fragment))
	}

	// Open new file. On failure cl.file stays nil and the next operation
	// retries via ensureFile.
	file, err := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("failed to create new file: %w", err)
	}

	cl.file, cl.dirSynced = file, false
	return nil
}

// moveLog closes the active log and renames it (must be called with the log locked).
// The caller opens the new one. After a failed rename the old one is open again.
func (cl *JSONLChangeLog) moveLog(path string) error {
	// Close current file
	if err := cl.file.Close(); err != nil {
		return fmt.Errorf("failed to close file for rotation: %w", err)
	}
	cl.file = nil

	if err := renameLog(cl.filePath, path); err != nil {
		// Try to reopen the original file to maintain consistency. On failure
		// cl.file stays nil and the next operation retries via ensureFile.
		file, openErr := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
		if openErr != nil {
			return fmt.Errorf("%w: rename: %v, reopen: %v", ErrChangeLogRenameReopen, err, openErr)
		}
		cl.file, cl.dirSynced = file, false
		return fmt.Errorf("failed to rename file: %w", err)
	}
	return nil
}

// freeBackupPath returns the name for the next backup: the path of the log with
// the time in seconds, and a number when a backup from the same second exists.
// The rename would replace that backup and lose the changes in it, so a name is
// free only when the system says that nothing has it. Any other answer is an
// error.
func (cl *JSONLChangeLog) freeBackupPath() (string, error) {
	first := fmt.Sprintf("%s.%d", cl.filePath, time.Now().Unix())
	path := first
	for n := 1; ; n++ {
		_, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		path = fmt.Sprintf("%s.%d", first, n)
	}
}

// replaceLog puts a file from createTemp in the place of the log file atomically
// (must be called with the log locked), then opens it for appending and syncs its
// name. A crash before the rename leaves the original file intact, and so does an
// error of the rename, which also removes the temp file. After an error of the sync
// the new file is in place, but a power loss can bring the original one back.
func (cl *JSONLChangeLog) replaceLog(tmpName string) error {
	// Atomic replace. The log file is closed first, because Windows does not
	// rename a file over an open one. On failure it stays closed and the next
	// operation opens it again via ensureFile.
	cl.closeFile()
	if err := renameLog(tmpName, cl.filePath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("failed to rename temp file: %w", err)
	}
	if err := cl.ensureFile(); err != nil {
		return err
	}
	return cl.syncNames()
}

// replaceSegment is replaceLog for a segment, which is not open. It keeps what is now
// in the segment.
func (cl *JSONLChangeLog) replaceSegment(segment int, tmpName string, done processedEvents) error {
	if err := renameLog(tmpName, cl.segmentPath(segment)); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("failed to rename temp file: %w", err)
	}
	cl.rememberSegment(segment, done)
	return cl.syncLogDir()
}

// tempBufferSize is how much createTemp collects before it writes to the file.
const tempBufferSize = 64 << 10

// writeTemp is createTemp for content that is in memory.
func (cl *JSONLChangeLog) writeTemp(content []byte) (name string, err error) {
	return cl.createTemp(func(out *bufio.Writer) error {
		_, _ = out.Write(content) // Flush returns the error
		return nil
	})
}

// createTemp creates a file beside the log with what write puts out, syncs it and
// returns its name. No file is left behind on an error.
func (cl *JSONLChangeLog) createTemp(write func(out *bufio.Writer) error) (name string, err error) {
	tmp, err := os.CreateTemp(filepath.Dir(cl.filePath), ".changelog-tmp-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	out := bufio.NewWriterSize(tmp, tempBufferSize)
	if err := write(out); err != nil {
		return "", err
	}
	if err := out.Flush(); err != nil {
		return "", fmt.Errorf("failed to write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("failed to sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("failed to close temp file: %w", err)
	}
	return tmp.Name(), nil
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
