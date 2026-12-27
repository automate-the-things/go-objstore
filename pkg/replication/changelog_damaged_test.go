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
	"log/slog"
	"os"
	"path/filepath"
	"testing"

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
		"wrong type":               `{"key":"secret-key","size":"secret-key"}`,
		"bad time":                 `{"key":"b","timestamp":"secret-key"}`,
		"damaged byte in the key":  "{\"key\":\"secret-key\xff\",\"operation\":\"put\"}",
		"empty":                    "",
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

// A new change is still stored in a damaged log that is due for rotation, and
// the damage stays where the reader reports it.
func TestRecordChangeDamagedLogNotRotated(t *testing.T) {
	logged := captureLog(t)
	cl, path := openLogWith(t, "damaged\n", 1)

	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new", Operation: "put"}))
	assert.Contains(t, logged.String(), "not rotated")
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
	backups, err := filepath.Glob(path + ".*")
	require.NoError(t, err)
	require.Len(t, backups, 1)
	assertContent(t, backups[0], lineA+"\n"+cutLine)
	assert.Contains(t, logged.String(), backups[0])
}
