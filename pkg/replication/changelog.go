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
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// errChangeLogDamaged marks a complete line of the change log that cannot be
// read. The line can hold a change that no policy has processed yet, so the
// log is neither rewritten nor rotated until somebody has repaired it.
var errChangeLogDamaged = errors.New("change log is damaged")

// errChangeEventIncomplete refuses an event that the log could not read back.
var errChangeEventIncomplete = errors.New("change event has no key or no operation")

// errChangeEventTooLong refuses an event for the same reason.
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
	mutex    sync.Mutex
	maxSize  int64
	closed   bool

	// closeIdle closes the file after each operation. Windows does not rename
	// a file that is open, or rename another one over it, no matter which
	// change log or process has it open.
	closeIdle bool

	// singleProcess says that no other process uses the log, so the log also
	// works where the file lock cannot be taken.
	singleProcess bool

	// noPoliciesLogged says that the warning about a full log without a list of
	// policies was logged, so that it does not come with each acknowledgement.
	noPoliciesLogged bool
}

// NewJSONLChangeLog creates a new JSONL-based change log.
// A log of maxSize bytes or more is rotated as soon as every policy that SetPolicies
// has named has processed all its events. Until then it grows beyond maxSize, because
// a policy does not look for events in a backup. Without a call of SetPolicies nobody
// knows which policies need the log, so it is not rotated by its size at all.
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
		unlock, err := lockChangeLog(lockPath, singleProcess)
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
	unlock, err := cl.lockLog()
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
	cl.file = file
	return nil
}

// lockLog takes the lock that all writers of the log share and makes sure that
// the open file is the one at the path of the log: another writer can have
// renamed it before the lock was taken. Nothing that was read from the file
// before lockLog is valid after it. Must be called with the mutex held.
func (cl *JSONLChangeLog) lockLog() (unlock func(), err error) {
	if cl.closed {
		return nil, ErrChangeLogClosed
	}
	if !cl.closeIdle { // otherwise the file is opened only with the lock held
		if err := cl.ensureFile(); err != nil {
			return nil, err
		}
	}
	unlockPath, err := lockChangeLog(cl.filePath, cl.singleProcess)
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
// An event without a key or an operation is an error, and so is one that takes
// more than 4 MiB in the log. The new event is pending, so the log is not rotated
// here but when the event is marked as processed. Safe for concurrent use.
func (cl *JSONLChangeLog) RecordChange(event ChangeEvent) error {
	if event.Key == "" || event.Operation == "" {
		return errChangeEventIncomplete
	}

	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog()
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
// longer than any event.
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
		if _, ok := parseLine(line); ok {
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
// It only reads: the rotation by size does not wait for a policy because of it,
// but for the policies that SetPolicies has named.
// Safe for concurrent use.
func (cl *JSONLChangeLog) GetUnprocessed(policyID string) ([]ChangeEvent, error) {
	var events []ChangeEvent
	err := cl.scanPending(policyID, false, func(event pendingEvent) {
		events = append(events, event.ChangeEvent)
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// pendingEvent is an event that a policy has not processed yet, with its id and
// the number of its line in the log. A line keeps its number until the log is
// rotated. After that another event can have the number, but not the id.
type pendingEvent struct {
	ChangeEvent
	id   string
	line int
}

// pending is GetUnprocessed for a sync, with the place of each event for
// acknowledge. When the log has a list of policies, the policy is added to it, so
// the log is not rotated by its size before the policy has processed the events.
func (cl *JSONLChangeLog) pending(policyID string) ([]pendingEvent, error) {
	var events []pendingEvent
	err := cl.scanPending(policyID, true, func(event pendingEvent) {
		events = append(events, event)
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// scanPending locks the log and hands each event that the policy has not
// processed yet to use. With enroll it first adds the policy to the list.
func (cl *JSONLChangeLog) scanPending(policyID string, enroll bool, use func(event pendingEvent)) error {
	if err := checkPolicyID(policyID); err != nil {
		return err
	}
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog()
	if err != nil {
		return err
	}
	defer unlock()

	if enroll {
		if err := cl.enrollPolicy(policyID); err != nil {
			return err
		}
	}

	line := 0
	fragment, err := cl.scanLog(func(event loggedEvent) {
		line++
		if !event.Processed[policyID] {
			use(pendingEvent{ChangeEvent: event.ChangeEvent, id: event.id, line: line})
		}
	})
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

// scanLog reads the log one line at a time and hands each event to use (must be
// called with the log locked). The line of the event is valid only until use
// returns, so the memory for a scan does not grow with the log.
// The fragment is the last line when it has no newline and cannot be read. Any
// other line that cannot be read is an error with the file and the line number.
// The error leaves out the cause, because the messages of encoding/json quote
// the content of the line. A line that is too long is damaged also without a
// newline: no crash leaves one, and it can hold many changes.
func (cl *JSONLChangeLog) scanLog(use func(event loggedEvent)) (fragment []byte, err error) {
	if _, err := cl.file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("failed to seek to start: %w", err)
	}

	reader := bufio.NewReader(cl.file)
	var line []byte
	for number := 1; ; number++ {
		line, err = readLine(reader, line[:0])
		if errors.Is(err, errLineTooLong) {
			return nil, fmt.Errorf("%w: %s: line %d is longer than %d bytes", errChangeLogDamaged, cl.filePath, number, maxLineSize)
		}
		atEnd := errors.Is(err, io.EOF)
		if err != nil && !atEnd {
			return nil, fmt.Errorf("failed to read change log: %w", err)
		}
		if len(line) == 0 {
			return nil, nil
		}

		event, ok := parseLine(line)
		switch {
		case ok:
			event.line = bytes.TrimSuffix(line, []byte{'\n'})
			use(event)
		case atEnd:
			return line, nil
		default:
			return nil, fmt.Errorf("%w: %s: line %d cannot be read", errChangeLogDamaged, cl.filePath, number)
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
// missing, and unknown ones, from a later version, are allowed.
func parseLine(line []byte) (event loggedEvent, ok bool) {
	var written struct {
		ID        json.RawMessage `json:"id"`
		Processed json.RawMessage `json:"processed"`
	}
	if !utf8.Valid(line) || json.Unmarshal(line, &event.ChangeEvent) != nil || json.Unmarshal(line, &written) != nil {
		return loggedEvent{}, false
	}
	if event.Key == "" || event.Operation == "" || event.Timestamp.IsZero() || written.Processed == nil {
		return loggedEvent{}, false
	}
	event.id = string(written.ID)
	return event, true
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
// Safe for concurrent use. It rewrites the entire file and changes nothing but
// the processed field of the events. A line that cannot be read is an error and
// leaves the file as it is. A cut-off last line stays in the file. A log that has
// reached its maximum size is rotated when no event in it is left to process for
// this policy and for those that SetPolicies has named.
// Syncer.SyncIncremental does not use it for this change log: it marks only the
// events that it has read, not one that was recorded in the meantime.
func (cl *JSONLChangeLog) MarkProcessed(key, policyID string) error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog()
	if err != nil {
		return err
	}
	defer unlock()

	return cl.markEvents(key, policyID, nil)
}

// acknowledge marks an event from pending as processed by the policy, and with
// it the earlier events of the same key: the policy has read them too, and this
// event replaces what they have done to the object. A later event stays pending.
// When the log was rotated since the event was read, its line is in a backup. Then
// nothing is marked and the error is errChangeEventRotated.
func (cl *JSONLChangeLog) acknowledge(event pendingEvent, policyID string) error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog()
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
// The new log is written line by line to a file beside the old one and replaces it
// only when the whole log was read and last was found in its line. After any error
// before that the log is as it was.
func (cl *JSONLChangeLog) markEvents(key, policyID string, last *pendingEvent) error {
	if err := checkPolicyID(policyID); err != nil {
		return err
	}
	policies, policiesErr := cl.readPolicies()
	rewrite := logRewrite{key: key, policyID: policyID, last: last, policies: policies}
	cut := false
	tmpName, err := cl.createTemp(func(out *bufio.Writer) error {
		rewrite.out = out
		fragment, err := cl.scanLog(rewrite.add)
		if err != nil {
			return err
		}
		cut = len(fragment) > 0
		return rewrite.finish(fragment)
	})
	if err != nil {
		return err
	}
	if err := cl.replaceLog(tmpName); err != nil {
		return err
	}
	if rewrite.size < cl.maxSize || cut {
		return nil
	}
	if err := cl.rotateProcessed(&rewrite, policiesErr); err != nil {
		// The events are marked. An error would say that they are not.
		slog.Warn("The change log is not rotated", "error", err)
	}
	return nil
}

// logRewrite writes the lines of the log to out, with the events that markEvents
// has to mark changed. It keeps no event, so its memory does not grow with the log.
// A failed write needs no check here: out keeps the error and returns it from Flush.
type logRewrite struct {
	key, policyID string
	last          *pendingEvent
	policies      []string // from readPolicies, nil without a list
	out           *bufio.Writer

	lines int
	size  int64
	// processedBy has the policies that have processed every event so far.
	processedBy map[string]bool
	err         error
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
	if event.Key == r.key && (r.last == nil || r.lines <= r.last.line) {
		if event.Processed == nil {
			event.Processed = make(map[string]bool)
		}
		event.Processed[r.policyID] = true
		marked, err := setProcessed(line, event.Processed)
		if err == nil && len(marked) > maxLineSize && r.policies != nil {
			// The marks of policies that no longer need the log take the space.
			maps.DeleteFunc(event.Processed, func(policyID string, _ bool) bool {
				return policyID != r.policyID && !slices.Contains(r.policies, policyID)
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
	if r.lines == 1 {
		r.processedBy = event.Processed
	}
	maps.DeleteFunc(r.processedBy, func(policyID string, _ bool) bool { return !event.Processed[policyID] })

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

// rotateProcessed rotates the log that was just rewritten unless one of its events
// is still pending for a policy that needs it (must be called with the log locked).
// Without a list of policies it does not know who needs the events and keeps the
// log: a log from an earlier version has no list, and its events name only the
// policies that have processed one of them. The error policiesErr is that of
// readPolicies for the policies in rewrite.
func (cl *JSONLChangeLog) rotateProcessed(rewrite *logRewrite, policiesErr error) error {
	if errors.Is(policiesErr, os.ErrNotExist) {
		if !cl.noPoliciesLogged {
			cl.noPoliciesLogged = true
			slog.Warn("The change log has reached its maximum size and is not rotated until SetPolicies names its policies",
				"file", cl.filePath, "bytes", rewrite.size)
		}
		return nil
	}
	if policiesErr != nil {
		return policiesErr
	}
	// The policy that has just marked an event may not be in the list.
	for _, policyID := range append(rewrite.policies, rewrite.policyID) {
		if rewrite.lines > 0 && !rewrite.processedBy[policyID] {
			return nil
		}
	}
	return cl.rotate()
}

// SetPolicies names the policies that need the events of the log, in the file
// <log>.policy, and replaces the names from an earlier call. The log is rotated by
// its size only after such a call, and only when each of these policies has
// processed every event. So name all policies that use the log, also those of
// other processes and those that did not run yet, before the first sync and after
// each change of the policies. A policy that is left out holds up the rotation no
// longer; end its syncs first, because Syncer.SyncIncremental adds its policy to
// the names. Name a new policy before its first full sync: an event recorded during
// that sync then stays in the log.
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

	unlock, err := cl.lockLog()
	if err != nil {
		return err
	}
	defer unlock()
	return cl.storePolicies(policies)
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
	// a damaged byte in an id, all without an error.
	var ids []*string
	if err := json.Unmarshal(data, &ids); err != nil {
		return nil, fmt.Errorf("failed to read the policies of the change log: %s: %w", cl.policiesPath(), err)
	}
	if ids == nil || slices.Contains(ids, nil) || !utf8.Valid(data) {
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
// called with the log locked). It does not begin a list: with this policy alone the
// list would lack the others, and the rotation would not wait for them. After an
// error the policy is not registered, also when its id is already in the file.
func (cl *JSONLChangeLog) enrollPolicy(policyID string) error {
	policies, err := cl.readPolicies()
	if errors.Is(err, os.ErrNotExist) {
		return checkPolicies([]string{policyID})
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
	return cl.storePolicies(append(policies, policyID))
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

// Rotate moves the whole log to a backup now, whatever its size. Events that a
// policy has not processed move with it, and no sync looks for them there. So
// stop all writes to the source, sync every policy until GetUnprocessed returns
// nothing for it, rotate, and only then allow writes again: an event recorded
// between the last sync and Rotate would be lost. The rotation by size never
// moves such an event. A log with a line that cannot be read is not rotated, because
// the damage would then be out of sight.
func (cl *JSONLChangeLog) Rotate() error {
	cl.mutex.Lock()
	defer cl.mutex.Unlock()

	unlock, err := cl.lockLog()
	if err != nil {
		return err
	}
	defer unlock()
	return cl.rotate()
}

// rotate performs the actual rotation (must be called with the log locked).
func (cl *JSONLChangeLog) rotate() error {
	if err := cl.ensureFile(); err != nil {
		return err
	}

	// The check only looks for damage and keeps no event.
	fragment, err := cl.scanLog(func(loggedEvent) {})
	if err != nil {
		return err
	}

	backupPath, err := cl.freeBackupPath()
	if err != nil {
		return fmt.Errorf("failed to find a name for the backup: %w", err)
	}

	// Close current file
	if err := cl.file.Close(); err != nil {
		return fmt.Errorf("failed to close file for rotation: %w", err)
	}
	cl.file = nil

	// Rename current file to backup
	if err := renameLog(cl.filePath, backupPath); err != nil {
		// Try to reopen the original file to maintain consistency. On failure
		// cl.file stays nil and the next operation retries via ensureFile.
		file, openErr := os.OpenFile(cl.filePath, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0600)
		if openErr != nil {
			return fmt.Errorf("%w: rename: %v, reopen: %v", ErrChangeLogRenameReopen, err, openErr)
		}
		cl.file = file
		return fmt.Errorf("failed to rename file: %w", err)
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

	cl.file = file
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
// (must be called with the log locked), then opens it for appending. A crash before
// the rename leaves the original file intact, and so does an error of the rename,
// which also removes the temp file.
func (cl *JSONLChangeLog) replaceLog(tmpName string) error {
	// Atomic replace. The log file is closed first, because Windows does not
	// rename a file over an open one. On failure it stays closed and the next
	// operation opens it again via ensureFile.
	cl.closeFile()
	if err := renameLog(tmpName, cl.filePath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("failed to rename temp file: %w", err)
	}
	return cl.ensureFile()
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
