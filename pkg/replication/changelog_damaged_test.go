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
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	lineA = `{"key":"a","operation":"put","timestamp":"2026-01-02T03:04:05Z","processed":{}}`
	lineB = `{"key":"b","operation":"put","timestamp":"2026-01-02T03:04:05Z","processed":{}}`
	// cutLine is what a crash in the middle of RecordChange leaves.
	cutLine = `{"key":"secret-key","opera`
)

// openLogWith returns a change log whose file has the given content.
func openLogWith(t *testing.T, content string, maxSize int64) (cl *JSONLChangeLog, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "changes.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	cl, err := NewJSONLChangeLog(path, maxSize)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cl.Close() })
	return cl, path
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(got))
}

// readLog returns all events of the log and its cut-off last line.
func (cl *JSONLChangeLog) readLog() (events []loggedEvent, fragment []byte, err error) {
	fragment, err = cl.scanLog(func(event loggedEvent) {
		event.line = bytes.Clone(event.line)
		events = append(events, event)
	})
	return events, fragment, err
}

// replaceFile gives the log new content, in the way that marking an event does.
func (cl *JSONLChangeLog) replaceFile(content []byte) error {
	tmpName, err := cl.writeTemp(content)
	if err != nil {
		return err
	}
	return cl.replaceLog(tmpName)
}

// allocatedBy returns the number of bytes that call allocates in total, no
// matter when the garbage collector runs.
func allocatedBy(call func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	call()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// The check before a rotation reads one line at a time, so its memory depends
// on the longest line and not on the size of the log. The lines are long because
// of a field that this version does not know and so does not decode.
func TestRotateMemory(t *testing.T) {
	const lineSize, lines = 256 << 10, 64
	line := strings.TrimSuffix(lineA, "}") + `,"later":"` + strings.Repeat("x", lineSize) + `"}` + "\n"
	for name, end := range map[string]string{"whole": "", "cut off": cutLine} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			cl, path := openLogWith(t, strings.Repeat(line, lines)+end, 1<<30)
			allocated := allocatedBy(func() { require.NoError(t, cl.Rotate()) })
			assert.Less(t, allocated, uint64(lines*lineSize/4))

			backups, err := filepath.Glob(path + ".[0-9]*")
			require.NoError(t, err)
			require.Len(t, backups, 1)
			info, err := os.Stat(backups[0])
			require.NoError(t, err)
			assert.Equal(t, int64(lines*len(line)+len(end)), info.Size())
		})
	}
}

// objectCounter counts the live objects of the process when a record is logged.
type objectCounter struct {
	slog.Handler
	objects uint64
}

func (c *objectCounter) Handle(context.Context, slog.Record) error {
	var stats runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&stats)
	c.objects = stats.HeapObjects
	return nil
}

// A poll of a log in which every event is processed keeps no event. The warning
// about the cut-off last line comes when the whole log is read, so the objects
// that are alive then are what the poll keeps.
func TestGetUnprocessedKeepsNoProcessedEvent(t *testing.T) {
	const events = 20000
	processed := strings.Replace(lineA, "{}", `{"p":true}`, 1) + "\n"
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	counter := &objectCounter{Handler: slog.NewTextHandler(&bytes.Buffer{}, nil)}
	slog.SetDefault(slog.New(counter))

	kept := func(lines int) uint64 {
		cl, _ := openLogWith(t, strings.Repeat(processed, lines)+cutLine, 1<<30)
		counter.objects = 0
		assert.Empty(t, unprocessedKeys(t, cl))
		require.NotZero(t, counter.objects)
		return counter.objects
	}
	assert.Less(t, kept(events), kept(1)+events/2)
}

// captureLog collects what the default logger writes during the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	var buf bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	return &buf
}

func unprocessedKeys(t *testing.T, cl *JSONLChangeLog) []string {
	t.Helper()
	events, err := cl.GetUnprocessed("p")
	require.NoError(t, err)
	var keys []string
	for _, event := range events {
		keys = append(keys, event.Key)
	}
	return keys
}

// Every operation that reads or rewrites the log reports a damaged complete
// line and leaves the file alone.
func TestChangeLogDamagedLine(t *testing.T) {
	for name, damaged := range map[string]string{
		"cut off, then written on": cutLine + lineB,
		"wrong type":               `{"key":"secret-key","operation":"put","timestamp":"2026-01-02T03:04:05Z","size":"secret-key","processed":{}}`,
		"bad time":                 `{"key":"b","operation":"put","timestamp":"secret-key","processed":{}}`,
		"damaged byte in the key":  "{\"key\":\"secret-key\xff\",\"operation\":\"put\",\"timestamp\":\"2026-01-02T03:04:05Z\",\"processed\":{}}",
		"empty":                    "",
		"null":                     "null",
		"no fields":                "{}",
		"no key":                   `{"operation":"put","timestamp":"2026-01-02T03:04:05Z","processed":{}}`,
		"empty key":                `{"key":"","operation":"put","timestamp":"2026-01-02T03:04:05Z","processed":{}}`,
		"no operation":             `{"key":"secret-key","timestamp":"2026-01-02T03:04:05Z","processed":{}}`,
		"unsupported operation":    `{"key":"secret-key","operation":"rename","timestamp":"2026-01-02T03:04:05Z","processed":{}}`,
		"operation in upper case":  `{"key":"secret-key","operation":"PUT","timestamp":"2026-01-02T03:04:05Z","processed":{}}`,
		"no time":                  `{"key":"secret-key","operation":"put","processed":{}}`,
		"null as time":             `{"key":"secret-key","operation":"put","timestamp":null,"processed":{}}`,
		"no processed":             `{"key":"secret-key","operation":"put","timestamp":"2026-01-02T03:04:05Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			content := lineA + "\n" + damaged + "\n" + lineB + "\n"
			cl, path := openLogWith(t, content, 1<<20)
			for operation, call := range map[string]func() error{
				"GetUnprocessed": func() error { _, err := cl.GetUnprocessed("p"); return err },
				"MarkProcessed":  func() error { return cl.MarkProcessed("a", "p") },
				"Rotate":         cl.Rotate,
			} {
				err := call()
				require.ErrorContains(t, err, path+": line 2 ", operation)
				assert.NotContains(t, err.Error(), "secret-key", operation)
				assertContent(t, path, content)
			}
		})
	}
}

// An operation that no sync can apply is refused when it is recorded. One that is in the
// log already ends the sync with the file and the line, also in a last line without a
// newline: that line is whole, so it does not count as cut off and stays in the log.
func TestChangeLogUnsupportedOperation(t *testing.T) {
	rename := strings.Replace(lineA, `"put"`, `"rename"`, 1)
	cl, path := openLogWith(t, rename, 1<<20)
	require.ErrorIs(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "rename"}), errOperationUnsupported)
	assertContent(t, path, rename)

	sync := newChangeLogSync()
	for range 2 {
		_, err := sync.SyncIncremental(t.Context(), cl)
		require.ErrorIs(t, err, errChangeLogDamaged)
		require.ErrorContains(t, err, path+": line 1 has an operation other than put and delete")
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: "b", Operation: "put"}))
	}
	assert.NoFileExists(t, path+".partial")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(content), rename+"\n"))
}

// A field that this version does not know does not make a line damaged.
func TestChangeLogUnknownField(t *testing.T) {
	cl, _ := openLogWith(t, strings.Replace(lineA, "{", `{"later":{"x":1},`, 1)+"\n", 1<<20)
	assert.Equal(t, []string{"a"}, unprocessedKeys(t, cl))
}

// MarkProcessed keeps what a later version has written: it changes the
// processed field of the event and no other byte.
func TestMarkProcessedKeepsUnknownFields(t *testing.T) {
	const (
		before = `{"later": {"x": 1.50, "y": "<&>"}, "key":"a","operation":"put","timestamp":"2026-01-02T03:04:05Z","processed" : `
		after  = ` ,"last":[null, true]}`
	)
	other := strings.Replace(lineB, "{", `{"later":"b",`, 1)

	for old, want := range map[string]string{
		`{}`:            `{"p":true}`,
		`null`:          `{"p":true}`,
		`{"o": true}`:   `{"o":true,"p":true}`,
		`{"p": false }`: `{"p":true}`,
	} {
		t.Run(old, func(t *testing.T) {
			cl, path := openLogWith(t, before+old+after+"\n"+other, 1<<20)
			require.NoError(t, cl.MarkProcessed("a", "p"))
			assertContent(t, path, before+want+after+"\n"+other+"\n")
			assert.Equal(t, []string{"b"}, unprocessedKeys(t, cl))
		})
	}
}

// The log refuses an event that it would report as damaged afterwards.
func TestRecordChangeIncompleteEvent(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	require.Error(t, cl.RecordChange(ChangeEvent{Operation: "put"}))
	require.Error(t, cl.RecordChange(ChangeEvent{Key: "b"}))
	assertContent(t, path, lineA+"\n")
}

// A key that JSON cannot hold is refused, and the log stays as it is. The replacement
// character is a character like any other.
func TestRecordChangeKeyNotUTF8(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	for _, key := range []string{"reports/\xff", "\xed\xa0\x80", "a\xc3"} {
		err := cl.RecordChange(ChangeEvent{Key: key, Operation: "delete"})
		require.ErrorIs(t, err, errChangeKeyInvalid, "%q", key)
	}
	assertContent(t, path, lineA+"\n")

	for _, key := range []string{"reports/\ufffd", "\U0001F600", `a\ud800`, "<\u2028>"} {
		require.NoError(t, cl.RecordChange(ChangeEvent{Key: key, Operation: "delete"}))
	}
	require.Equal(t, []string{"a", "reports/\ufffd", "\U0001F600", `a\ud800`, "<\u2028>"}, unprocessedKeys(t, cl))
}

// A key with one half of a surrogate pair is damaged. It does not stand for the key that
// has the replacement character in that place.
func TestSyncIncrementalKeyWithHalfPair(t *testing.T) {
	const replacement = "reports/\ufffd"
	for name, test := range map[string]struct {
		key     string // as it is written in the log
		damaged bool
	}{
		"first half at the end":   {key: `reports/\ud83d`, damaged: true},
		"first half before text":  {key: `reports/\uD83Dxxxxxx`, damaged: true},
		"second half":             {key: `reports/\ude00`, damaged: true},
		"two first halves":        {key: `reports/\ud83d\ud83d`, damaged: true},
		"half after a pair":       {key: `reports/\ud83d\ude00\ude00`, damaged: true},
		"half after a backslash":  {key: `reports/\\\ud83d`, damaged: true},
		"replacement character":   {key: replacement},
		"escaped replacement":     {key: `reports/\ufffd`},
		"pair":                    {key: `reports/\ud83d\ude00`},
		"backslash before the u":  {key: `reports/\\ud83d`},
		"escaped other character": {key: `reports/\u0061\n`},
	} {
		t.Run(name, func(t *testing.T) {
			line := strings.Replace(lineA, `"a","operation":"put"`, `"`+test.key+`","operation":"delete"`, 1) + "\n"
			cl, path := openLogWith(t, line, 1<<20)
			dest := newExtendedMockStorage()
			dest.data[replacement] = []byte("content")
			dest.objects[replacement] = &common.Metadata{Size: 7}
			syncer := &Syncer{
				policy:   common.ReplicationPolicy{ID: "p", SourceBackend: "mock", DestinationBackend: "mock"},
				source:   newExtendedMockStorage(),
				dest:     dest,
				logger:   &mockLogger{},
				auditLog: &mockAuditLogger{},
				metrics:  NewReplicationMetrics(),
			}
			result, err := syncer.SyncIncremental(context.Background(), cl)
			if !test.damaged {
				require.NoError(t, err)
				require.Zero(t, result.Failed)
				require.Empty(t, unprocessedKeys(t, cl))
				return
			}
			require.ErrorIs(t, err, errChangeLogDamaged)
			require.Contains(t, dest.data, replacement)
			assertContent(t, path, line)
		})
	}
}

// An acknowledgement whose policy id has half a surrogate pair names no policy:
// encoding/json reads the half as U+FFFD, which another policy can have as its
// id. The line is damaged, so that policy does not lose the delete.
func TestSyncIncrementalPolicyWithHalfPair(t *testing.T) {
	const policyID = "p\ufffd"
	for name, test := range map[string]struct {
		processed string // the field as it is written in the log
		damaged   bool
	}{
		"first half":                  {processed: `"processed":{"p\ud83d":true}`, damaged: true},
		"second half":                 {processed: `"processed":{"p\ude00":true}`, damaged: true},
		"after another policy":        {processed: `"processed":{"q":true,"p\uD83D":true}`, damaged: true},
		"in the first of two fields":  {processed: `"processed":{"p\ud83d":true},"processed":{}`, damaged: true},
		"in a field with a capital P": {processed: `"Processed":{"p\ud83d":true},"processed":{}`, damaged: true},
		"replacement character":       {processed: `"processed":{"p\ufffd":true}`},
		"pair":                        {processed: `"processed":{"` + policyID + `":true,"p\ud83d\ude00":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			line := strings.NewReplacer(`"put"`, `"delete"`, `"processed":{}`, test.processed).Replace(lineA) + "\n"
			cl, path := openLogWith(t, line, 1<<20)
			dest := newExtendedMockStorage()
			dest.data["a"] = []byte("content")
			dest.objects["a"] = &common.Metadata{Size: 7}
			syncer := &Syncer{
				policy:   common.ReplicationPolicy{ID: policyID, SourceBackend: "mock", DestinationBackend: "mock"},
				source:   newExtendedMockStorage(),
				dest:     dest,
				logger:   &mockLogger{},
				auditLog: &mockAuditLogger{},
				metrics:  NewReplicationMetrics(),
			}
			_, err := syncer.SyncIncremental(t.Context(), cl)
			if test.damaged {
				require.ErrorIs(t, err, errChangeLogDamaged)
			} else {
				require.NoError(t, err)
			}
			require.Contains(t, dest.data, "a")
			assertContent(t, path, line)
		})
	}
}

// JSON would store U+FFFD for a damaged byte in a policy id, so the event would
// be acknowledged for another policy.
func TestRecordChangePolicyNotUTF8(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n", 1<<20)
	for _, policyID := range []string{"\xff", "p\xed\xa0\x80", "p\xc3"} {
		err := cl.RecordChange(ChangeEvent{
			Key: "b", Operation: "delete", Processed: map[string]bool{"q": true, policyID: true},
		})
		require.ErrorIs(t, err, errPolicyIDInvalid, "%q", policyID)
	}
	assertContent(t, path, lineA+"\n")

	require.NoError(t, cl.RecordChange(ChangeEvent{
		Key: "b", Operation: "delete", Processed: map[string]bool{"p": true, "\ufffd": true},
	}))
	require.Equal(t, []string{"a"}, unprocessedKeys(t, cl))
}

// A last line without a newline that is whole and holds no event is damage, as
// it is in any other place: no crash leaves it. The reader names the file and the
// line, and the next change does not move the line out of the log.
func TestChangeLogInvalidLastLine(t *testing.T) {
	for name, last := range map[string]string{
		"no fields":         `{}`,
		"null":              `null`,
		"no key":            strings.Replace(lineB, `"key":"b",`, "", 1),
		"invalid time":      strings.Replace(lineB, "2026-", "secret-", 1),
		"key is a number":   strings.Replace(lineB, `"b"`, "1", 1),
		"not UTF-8":         strings.Replace(lineB, `"b"`, "\"\xff\"", 1),
		"more than a value": lineB + "}",
		"not JSON":          strings.Replace(lineB, ":", ";", 1),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, lineB, last)
			cl, path := openLogWith(t, lineA+"\n"+last, 1<<20)
			requireDamaged := func() {
				t.Helper()
				events, err := cl.GetUnprocessed("p")
				require.ErrorIs(t, err, errChangeLogDamaged)
				require.ErrorContains(t, err, path+": line 2 ")
				assert.NotContains(t, err.Error(), "secret")
				assert.Empty(t, events)
			}
			requireDamaged()

			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
			requireDamaged()
			assert.NoFileExists(t, path+".partial")
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(data), lineA+"\n"+last+"\n{\"key\":\"new\"")
		})
	}
}

// Each start of an event, up to its last byte, is what a crash can leave of it. A
// file system can also have made the file longer without the bytes, which then
// read as zeros.
func TestChangeLogEveryCutOfLastLine(t *testing.T) {
	captureLog(t)
	whole := strings.Replace(lineB, `"b"`, `"b\u00e9é"`, 1)
	for length := range len(whole) {
		for _, tail := range []string{"", "\x00\x00"} {
			cut := whole[:length] + tail
			_, err := parseLine([]byte(cut))
			require.ErrorIs(t, err, errLineCutOff, "%q", cut)
		}
	}
	_, err := parseLine([]byte(whole))
	require.NoError(t, err)

	cl, path := openLogWith(t, lineA+"\n"+cutLine+"\x00", 1<<20)
	assert.Equal(t, []string{"a"}, unprocessedKeys(t, cl))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Equal(t, []string{"a", "new"}, unprocessedKeys(t, cl))
	assertContent(t, path+".partial", cutLine+"\x00\n")
}

// A new change is still stored in a damaged log that is due for rotation, and
// the damage stays where the reader reports it.
func TestRecordChangeDamagedLogNotRotated(t *testing.T) {
	cl, path := openLogWith(t, "damaged\n", 1)

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	require.ErrorIs(t, cl.MarkProcessed("new", "p"), errChangeLogDamaged)
	assert.Empty(t, backupsOf(t, path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "damaged\n{\"key\":\"new\"")
}

// A cut-off last line does not stop the reader, and marking another change
// keeps it in the file.
func TestChangeLogCutLastLine(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n"+lineB+"\n"+cutLine, 1<<20)

	assert.Equal(t, []string{"a", "b"}, unprocessedKeys(t, cl))
	assert.Contains(t, logged.String(), path)
	assert.NotContains(t, logged.String(), "secret-key")

	require.NoError(t, cl.MarkProcessed("a", "p"))
	assert.Equal(t, []string{"b"}, unprocessedKeys(t, cl))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, bytes.HasSuffix(data, []byte("}\n"+cutLine)), "the cut-off line is gone: %s", data)
}

// Rotation moves a cut-off last line to the backup with the rest of the file.
func TestRotateCutLastLine(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n"+cutLine, 1<<20)

	require.NoError(t, cl.Rotate())
	backups, err := filepath.Glob(path + ".[0-9]*")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	assertContent(t, backups[0], lineA+"\n"+cutLine)
	assert.Contains(t, logged.String(), backups[0])
}

// The next change must not be written onto a cut-off last line. The fragment
// moves to another file, and each later one is added there.
func TestRecordChangeAfterCutLastLine(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, lineA+"\n"+cutLine, 1<<20)

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Equal(t, []string{"a", "new"}, unprocessedKeys(t, cl))
	assertContent(t, path+".partial", cutLine+"\n")
	assert.Contains(t, logged.String(), path+".partial")
	assert.NotContains(t, logged.String(), "secret-key")

	// A write that fails in a running process leaves the same.
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.WriteString("{")
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "newer", Operation: "put"}))
	assert.Equal(t, []string{"a", "new", "newer"}, unprocessedKeys(t, cl))
	assertContent(t, path+".partial", cutLine+"\n{\n")
}

// A log that holds nothing but a fragment goes on as an empty one.
func TestRecordChangeOnlyCutLine(t *testing.T) {
	cl, _ := openLogWith(t, cutLine, 1<<20)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Equal(t, []string{"new"}, unprocessedKeys(t, cl))
}

// A last line that lacks only its newline is a whole change and is kept.
func TestRecordChangeAfterMissingNewline(t *testing.T) {
	cl, path := openLogWith(t, lineA+"\n"+lineB, 1<<20)

	assert.Equal(t, []string{"a", "b"}, unprocessedKeys(t, cl))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Equal(t, []string{"a", "b", "new"}, unprocessedKeys(t, cl))
	assert.NoFileExists(t, path+".partial")
}

// The repair of the last line is on disk before the log becomes a segment, which
// nothing syncs again.
func TestRotationSyncsRepairedLastLine(t *testing.T) {
	for name, content := range map[string]string{
		"cut-off line":    lineA + "\n" + cutLine,
		"missing newline": lineA,
	} {
		t.Run(name, func(t *testing.T) {
			previousSync, previousRename := syncLog, renameLog
			t.Cleanup(func() { syncLog, renameLog = previousSync, previousRename })
			durable := content
			syncLog = func(file *os.File) error {
				data, err := os.ReadFile(file.Name())
				if err != nil {
					return err
				}
				durable = string(data)
				return file.Sync()
			}
			moved := ""
			renameLog = func(from, to string) error {
				moved = durable
				return os.Rename(from, to)
			}

			cl, _ := openLogWith(t, content, 1)
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
			assert.Equal(t, lineA+"\n", moved)
			assert.Equal(t, []string{"a", "new"}, unprocessedKeys(t, cl))
		})
	}
}

// A full log that cannot be synced stays the active one and takes the event.
func TestRotationWithoutSyncKeepsLog(t *testing.T) {
	previous := syncLog
	t.Cleanup(func() { syncLog = previous })
	calls := 0
	syncLog = func(file *os.File) error {
		if calls++; calls == 1 {
			return errors.New("input/output error")
		}
		return file.Sync()
	}

	cl, path := openLogWith(t, lineA+"\n"+cutLine, 1)
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	segments, err := cl.segments()
	require.NoError(t, err)
	assert.Empty(t, segments)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"new"`)
}

// Only the last line is read when its newline is missing, however large the log
// is and wherever the line starts.
func TestRecordChangeMissingNewlineMemory(t *testing.T) {
	log := strings.Repeat(lineA+"\n", (2<<20)/len(lineA))
	for name, last := range map[string]string{"whole": lineB, "cut": cutLine} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)
			cl, path := openLogWith(t, log+last, 1<<30)

			var err error
			allocated := allocatedBy(func() { err = cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}) })
			require.NoError(t, err)
			assert.Less(t, allocated, uint64(1<<19))

			keys := unprocessedKeys(t, cl)
			assert.Equal(t, "new", keys[len(keys)-1])
			if name == "cut" {
				assert.Equal(t, "a", keys[len(keys)-2])
				assertContent(t, path+".partial", cutLine+"\n")
				return
			}
			assert.Equal(t, "b", keys[len(keys)-2])
			assert.NoFileExists(t, path+".partial")
		})
	}
}

// The last line is found whole when it is longer than one read from the end of
// the file, and when it starts exactly where such a read does.
func TestRecordChangeLongLastLine(t *testing.T) {
	for _, size := range []int{lastLineRead - 1, lastLineRead, lastLineRead + 1, 2 * lastLineRead, 3*lastLineRead + 7} {
		for _, before := range []string{"", lineA + "\n"} {
			captureLog(t)
			cut := `{"key":"` + strings.Repeat("k", size-len(`{"key":"`))
			cl, path := openLogWith(t, before+cut, 1<<30)
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
			assertContent(t, path+".partial", cut+"\n")

			key := strings.Repeat("k", size-len(lineB)+1)
			whole := strings.Replace(lineB, `"b"`, `"`+key+`"`, 1)
			require.Len(t, whole, size)
			cl, path = openLogWith(t, before+whole, 1<<30)
			require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
			keys := unprocessedKeys(t, cl)
			assert.Equal(t, []string{key, "new"}, keys[len(keys)-2:])
			assert.NoFileExists(t, path+".partial")
		}
	}
}

// When the fragment cannot be saved, nothing is written and nothing is lost.
func TestRecordChangeFragmentNotSaved(t *testing.T) {
	content := lineA + "\n" + cutLine
	cl, path := openLogWith(t, content, 1<<20)
	require.NoError(t, os.Mkdir(path+".partial", 0o700))

	require.Error(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assertContent(t, path, content)
}

// setSyncDir replaces the sync of a directory during the test.
func setSyncDir(t *testing.T, replacement func(path string) error) {
	t.Helper()
	previous := syncDir
	t.Cleanup(func() { syncDir = previous })
	syncDir = replacement
}

// The cut-off line leaves the log only after the name of the file that it moves
// to is durable. Until then a power loss could take that file away. When the
// directory cannot be synced, the log keeps the line, and the next change tries
// again.
func TestRecordChangePartialNameDurable(t *testing.T) {
	captureLog(t)
	content := lineA + "\n" + cutLine
	cl, path := openLogWith(t, content, 1<<20)
	assert.Equal(t, []string{"a"}, unprocessedKeys(t, cl)) // writes the list of the policies
	failed := errors.New("sync failed")
	var result error
	synced := 0
	setSyncDir(t, func(dir string) error {
		synced++
		assert.Equal(t, filepath.Dir(cl.filePath), dir)
		if synced == 3 { // the line has moved, and this sync is for the log itself
			return nil
		}
		assertContent(t, path, content)
		assertContent(t, path+".partial", cutLine+"\n")
		return result
	})

	result = failed
	require.ErrorIs(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}), failed)
	assert.Equal(t, 1, synced)
	assertContent(t, path, content)
	assertContent(t, path+".partial", "")

	result = nil
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Equal(t, 3, synced)
	assertContent(t, path+".partial", cutLine+"\n")
	assert.Equal(t, []string{"a", "new"}, unprocessedKeys(t, cl))
}

// A line that cannot be copied to its end leaves the file as it was.
func TestAppendLineFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial")
	require.NoError(t, appendLine(path, strings.NewReader("first")))
	failed := errors.New("read failed")
	require.ErrorIs(t, appendLine(path, io.MultiReader(strings.NewReader("second"), iotest.ErrReader(failed))), failed)
	assertContent(t, path, "first\n")
}

// A log that has lost its newlines is reported, and the last line moved out of
// the way, without reading the line into memory.
func TestLostNewlinesMemory(t *testing.T) {
	const size = 64 << 20
	long := strings.Repeat(lineA, size/len(lineA)+1)
	for name, use := range map[string]func(*JSONLChangeLog) error{
		"read":   func(cl *JSONLChangeLog) error { _, err := cl.GetUnprocessed("p"); return err },
		"mark":   func(cl *JSONLChangeLog) error { return cl.MarkProcessed("a", "p") },
		"rotate": (*JSONLChangeLog).Rotate,
	} {
		for end, newline := range map[string]string{"without newline": "", "with newline": "\n"} {
			t.Run(name+" "+end, func(t *testing.T) {
				cl, path := openLogWith(t, lineA+"\n"+long+newline, 1<<30)
				var err error
				allocated := allocatedBy(func() { err = use(cl) })
				require.ErrorIs(t, err, errChangeLogDamaged)
				assert.ErrorContains(t, err, path+": line 2 ")
				assert.Less(t, allocated, uint64(size)) // the line as a whole takes more
			})
		}
	}

	t.Run("record", func(t *testing.T) {
		captureLog(t)
		cl, path := openLogWith(t, lineA+"\n"+long, 1<<30)
		var err error
		allocated := allocatedBy(func() { err = cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}) })
		require.NoError(t, err)
		assert.Less(t, allocated, uint64(1<<20))
		assert.Equal(t, []string{"a", "new"}, unprocessedKeys(t, cl))
		moved, err := os.ReadFile(path + ".partial")
		require.NoError(t, err)
		assert.True(t, string(moved) == long+"\n", "the whole line is in the other file")
	})
}

// The log takes no event that it could not read back. The longest event that it
// takes can still be acknowledged, and it leaves the policies as much room as
// any other. No event is marked so that it could not be read back.
func TestLongestEvent(t *testing.T) {
	cl, path := openLogWith(t, "", 1<<30)
	event := ChangeEvent{Key: "k", Operation: "put", Timestamp: time.Now().UTC()}
	require.NoError(t, cl.RecordChange(event))
	short, err := os.Stat(path)
	require.NoError(t, err)

	event.Key = strings.Repeat("k", maxEventSize-int(short.Size())+2) // the size counts the newline
	require.NoError(t, cl.RecordChange(event))
	full, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, int64(maxEventSize+1), full.Size()-short.Size())

	tooLong := event
	tooLong.Key += "k"
	require.ErrorIs(t, cl.RecordChange(tooLong), errChangeEventTooLong)
	assert.Len(t, unprocessedKeys(t, cl), 2)

	many := strings.Repeat("q", maxAckSize-100) // stands for the policies that fill the room
	for _, policy := range []string{"p", many} {
		require.NoError(t, cl.MarkProcessed(event.Key, policy))
		events, err := cl.GetUnprocessed(policy)
		require.NoError(t, err)
		require.Len(t, events, 1)
		assert.Equal(t, "k", events[0].Key)
	}

	marked, err := os.Stat(path)
	require.NoError(t, err)
	require.ErrorIs(t, cl.MarkProcessed(event.Key, strings.Repeat("r", 100)), errChangeEventTooLong)
	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, marked.Size(), after.Size())
}

// A sync that meets a damaged line reports it. It copies nothing and marks
// nothing as processed.
func TestSyncIncrementalDamagedLog(t *testing.T) {
	content := lineA + "\ndamaged\n" + lineB + "\n"
	cl, path := openLogWith(t, content, 1<<20)
	source, dest := newExtendedMockStorage(), newExtendedMockStorage()
	for _, key := range []string{"a", "b"} {
		source.data[key] = []byte("data")
		source.objects[key] = &common.Metadata{Size: 4, ETag: "etag"}
	}
	syncer := &Syncer{
		policy:   common.ReplicationPolicy{ID: "p"},
		source:   source,
		dest:     dest,
		logger:   &mockLogger{},
		auditLog: &mockAuditLogger{},
		metrics:  NewReplicationMetrics(),
	}

	result, err := syncer.SyncIncremental(context.Background(), cl)
	require.ErrorContains(t, err, path+": line 2 ")
	assert.Nil(t, result)
	assert.Empty(t, dest.data)
	assertContent(t, path, content)
}
