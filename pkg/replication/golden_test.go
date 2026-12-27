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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

const (
	goldenChangeLog = "testdata/golden/changelog.jsonl"
	goldenPolicy    = "golden-policy"
	goldenMaxSize   = 1 << 20
)

// goldenEvents are the records of the golden changelog: one of each operation.
func goldenEvents() []ChangeEvent {
	when := time.Date(2026, 1, 2, 3, 4, 5, 678900000, time.UTC)
	return []ChangeEvent{
		{Key: "reports/2026.txt", Operation: "put", Timestamp: when, ETag: "1767323045-61", Size: 61, Processed: map[string]bool{goldenPolicy: true}},
		{Key: "reports/2025.txt", Operation: "delete", Timestamp: when.Add(time.Minute), Processed: map[string]bool{}},
	}
}

func openGoldenLog(t *testing.T, path string) *JSONLChangeLog {
	t.Helper()
	cl, err := NewJSONLChangeLog(path, goldenMaxSize)
	if err != nil {
		t.Fatalf("NewJSONLChangeLog: %v", err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

// writeGoldenObjects writes the golden changelog into dir.
// scripts/golden-objects.sh calls it with the code of a release.
func writeGoldenObjects(t *testing.T, dir string) {
	t.Helper()
	cl := openGoldenLog(t, filepath.Join(dir, filepath.Base(goldenChangeLog)))
	for _, e := range goldenEvents() {
		if err := cl.RecordChange(e); err != nil {
			t.Fatalf("RecordChange: %v", err)
		}
	}
}

// copyGoldenLog writes the golden changelog, changed by edit, to a new file:
// opening a changelog opens it for writing.
func copyGoldenLog(t *testing.T, edit func([]byte) []byte) string {
	t.Helper()
	data, err := os.ReadFile(goldenChangeLog)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "changelog.jsonl")
	if err := os.WriteFile(path, edit(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertUnprocessed(t *testing.T, cl *JSONLChangeLog, policy string, want []ChangeEvent) {
	t.Helper()
	got, err := cl.GetUnprocessed(policy)
	if err != nil {
		t.Fatalf("GetUnprocessed(%s): %v", policy, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("GetUnprocessed(%s) = %+v, want %+v", policy, got, want)
	}
}

// TestGoldenObjects reads a changelog that an earlier version wrote (see
// testdata/golden/README.md). When it fails, the change under test breaks the
// reading of stored changelogs: fix the change, not the file.
func TestGoldenObjects(t *testing.T) {
	written := t.TempDir()
	writeGoldenObjects(t, written)
	for name, path := range map[string]string{
		"golden":      copyGoldenLog(t, bytes.Clone),
		"written now": filepath.Join(written, filepath.Base(goldenChangeLog)),
	} {
		t.Run(name, func(t *testing.T) {
			events := goldenEvents()
			cl := openGoldenLog(t, path)
			assertUnprocessed(t, cl, "other-policy", events)
			assertUnprocessed(t, cl, goldenPolicy, events[1:])

			// The current code can also go on with the log.
			if err := cl.MarkProcessed(events[1].Key, goldenPolicy); err != nil {
				t.Fatalf("MarkProcessed: %v", err)
			}
			assertUnprocessed(t, cl, goldenPolicy, nil)
		})
	}
}

// TestGoldenObjectsDamaged damages one line of the golden changelog. The
// damaged record must never come back as a valid one. GetUnprocessed skips the
// line without an error today, so the change is lost and nobody sees it. That
// is a defect and not a contract: an error for the damaged line passes here.
func TestGoldenObjectsDamaged(t *testing.T) {
	events := goldenEvents()
	for name, tc := range map[string]struct {
		edit  func([]byte) []byte
		whole []ChangeEvent
	}{
		"first line": {func(b []byte) []byte { b[0] = '#'; return b }, events[1:]},
		"cut end":    {func(b []byte) []byte { return b[:len(b)-10] }, events[:1]},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := openGoldenLog(t, copyGoldenLog(t, tc.edit)).GetUnprocessed("other-policy")
			if err != nil {
				return // the damage is reported
			}
			for _, event := range got {
				if !slices.ContainsFunc(tc.whole, func(e ChangeEvent) bool { return reflect.DeepEqual(e, event) }) {
					t.Errorf("GetUnprocessed returned %+v from a damaged log without an error", event)
				}
			}
		})
	}
}
