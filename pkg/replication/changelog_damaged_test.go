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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

const (
	goodLineA = `{"key":"a.txt","operation":"put","timestamp":"2025-01-01T00:00:00Z","processed":{}}`
	goodLineB = `{"key":"b.txt","operation":"put","timestamp":"2025-01-01T00:00:00Z","processed":{}}`
)

// warnRecorder keeps the warnings it is given; the other levels are dropped.
type warnRecorder struct {
	adapters.Logger
	lines []any
	text  strings.Builder
}

func newWarnRecorder() *warnRecorder {
	return &warnRecorder{Logger: adapters.NewNoOpLogger()}
}

func (r *warnRecorder) Warn(_ context.Context, msg string, fields ...adapters.Field) {
	fmt.Fprint(&r.text, msg)
	for _, f := range fields {
		fmt.Fprintf(&r.text, " %s=%v", f.Key, f.Value)
		if f.Key == "line" {
			r.lines = append(r.lines, f.Value)
		}
	}
}

// openRawChangeLog opens a change log on a file with the given content.
func openRawChangeLog(t *testing.T, content string) (*JSONLChangeLog, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "changes.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	cl, err := NewJSONLChangeLog(path, 10*1024*1024)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cl.Close() })
	return cl, path
}

func eventKeys(events []ChangeEvent) []string {
	keys := make([]string, 0, len(events))
	for _, e := range events {
		keys = append(keys, e.Key)
	}
	return keys
}

func TestMarkProcessed_KeepsDamagedLine(t *testing.T) {
	tests := map[string]string{
		"cut off":              `{"key":"SECRET.txt","operation":"pu`,
		"wrong type":           `{"key":"SECRET.txt","operation":7}`,
		"bad timestamp":        `{"key":"SECRET.txt","timestamp":"SECRET"}`,
		"spaces and CR at end": "  SECRET \t\r",
		"not UTF-8":            "SECRET\xff\xfe\x00",
		"empty":                "",
	}
	for name, damaged := range tests {
		t.Run(name, func(t *testing.T) {
			cl, path := openRawChangeLog(t, goodLineA+"\n"+damaged+"\n"+goodLineB+"\n")
			logger := newWarnRecorder()
			cl.SetLogger(logger)

			require.NoError(t, cl.MarkProcessed("a.txt", "policy1"))
			assert.Equal(t, []any{2}, logger.lines)
			assert.NotContains(t, logger.text.String(), "SECRET")

			// A second rewrite must keep the line as well.
			require.NoError(t, cl.MarkProcessed("b.txt", "policy2"))

			data, err := os.ReadFile(path)
			require.NoError(t, err)
			lines := strings.Split(string(data), "\n")
			require.Len(t, lines, 4)
			assert.Contains(t, lines[0], `"a.txt"`)
			assert.Contains(t, lines[0], `"policy1":true`)
			assert.Equal(t, damaged, lines[1])
			assert.Contains(t, lines[2], `"b.txt"`)
			assert.Contains(t, lines[2], `"policy2":true`)
			assert.Empty(t, lines[3])
		})
	}
}

// A damaged last line without a newline must not swallow the next event.
func TestMarkProcessed_DamagedLastLineIsTerminated(t *testing.T) {
	cl, _ := openRawChangeLog(t, goodLineA+"\n"+`{"key":"cut`)

	require.NoError(t, cl.MarkProcessed("a.txt", "policy1"))
	require.NoError(t, cl.RecordChange(ChangeEvent{Key: "new.txt", Operation: operationPut}))

	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, []string{"new.txt"}, eventKeys(events))
}

func TestGetUnprocessed_ReportsDamagedLine(t *testing.T) {
	cl, _ := openRawChangeLog(t, goodLineA+"\nSECRET\n"+goodLineB+"\n")
	logger := newWarnRecorder()
	cl.SetLogger(logger)

	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "b.txt"}, eventKeys(events))
	assert.Equal(t, []any{2}, logger.lines)
	assert.NotContains(t, logger.text.String(), "SECRET")
}

func TestDamagedLine_WithoutLogger(t *testing.T) {
	cl, path := openRawChangeLog(t, "damaged\n"+goodLineA+"\n")

	events, err := cl.GetUnprocessed("policy1")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt"}, eventKeys(events))
	require.NoError(t, cl.MarkProcessed("a.txt", "policy1"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(data, []byte("damaged\n")))
}

func TestMarkProcessed_ScanErrorLeavesFileUnchanged(t *testing.T) {
	content := goodLineA + "\n" + strings.Repeat("x", maxLineSize+1) + "\n" + goodLineB + "\n"
	cl, path := openRawChangeLog(t, content)

	require.ErrorIs(t, cl.MarkProcessed("a.txt", "policy1"), bufio.ErrTooLong)
	_, err := cl.GetUnprocessed("policy1")
	require.ErrorIs(t, err, bufio.ErrTooLong)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, string(data) == content, "the change log file was changed")
}
