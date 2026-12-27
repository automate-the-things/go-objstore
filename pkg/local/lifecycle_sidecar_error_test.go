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

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// damagedSidecars are the ways a sidecar can fail to give an object's age.
var damagedSidecars = map[string]func(path string) error{
	"truncated":  func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
	"empty":      func(path string) error { return os.WriteFile(path, nil, 0o600) },
	"no fields":  func(path string) error { return os.WriteFile(path, []byte("{}"), 0o600) },
	"null":       func(path string) error { return os.WriteFile(path, []byte("null"), 0o600) },
	"wrong type": func(path string) error { return os.WriteFile(path, []byte(`{"size":"x"}`), 0o600) },
	"read error": func(path string) error {
		// Reading a directory fails for every user, also for root.
		if err := os.Remove(path); err != nil {
			return err
		}
		return os.Mkdir(path, 0o700)
	},
}

// captureWarnings sends the default slog logger to the returned buffer until
// the test ends.
func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	buf := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	return buf
}

// logged reports whether a warning with this message names key.
func logged(logs *bytes.Buffer, msg, key string) bool {
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, msg) && strings.Contains(line, "key="+key) {
			return true
		}
	}
	return false
}

// TestUnreadableSidecar_IsNotActedOn: an object whose sidecar cannot be read
// has no known age. No path deletes it, the pass logs it and goes on, and a
// listing still shows it.
func TestUnreadableSidecar_IsNotActedOn(t *testing.T) {
	ctx := context.Background()
	for name, damage := range damagedSidecars {
		t.Run(name, func(t *testing.T) {
			logs := captureWarnings(t)
			dir := t.TempDir()
			l := persistentStore(t, dir)
			putAged(t, l, dir, "logs/a", "logs/b", "logs/c")
			if err := damage(filepath.Join(dir, "logs", "b"+metadataSuffix)); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(dir, "logs", "b"))
			if err != nil {
				t.Fatal(err)
			}

			for _, seen := range []time.Time{{}, info.ModTime()} {
				if err := l.DeleteIfUnmodified(ctx, "logs/b", seen); err == nil {
					t.Errorf("DeleteIfUnmodified(%v) = nil, want an error", seen)
				}
			}
			if md, err := l.ObservedMetadata(ctx, "logs/b"); err == nil {
				t.Errorf("ObservedMetadata = %+v, want an error", md)
			}

			page, err := l.ListWithOptions(ctx, &common.ListOptions{})
			if err != nil || len(page.Objects) != 3 {
				t.Fatalf("ListWithOptions = %+v, %v, want three objects", page, err)
			}
			if !logged(logs, "list: the metadata of an object is unreadable", "logs/b") {
				t.Error("the listing did not log the object")
			}

			// What follows deletes, and so needs the lock.
			requireFileLock(t)
			if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			l.processLifecycle(t.Context())
			wantExists(t, l, map[string]bool{"logs/a": false, "logs/b": true, "logs/c": false})
			if !logged(logs, "lifecycle: object skipped, its age is unknown", "logs/b") {
				t.Error("the pass did not log the object")
			}
		})
	}
}

// TestUnreadableSidecar_DuringPass: a sidecar damaged after the object was
// judged expired keeps the object too.
func TestUnreadableSidecar_DuringPass(t *testing.T) {
	requireFileLock(t)
	for name, damage := range damagedSidecars {
		t.Run(name, func(t *testing.T) {
			logs := captureWarnings(t)
			dir := t.TempDir()
			l := persistentStore(t, dir)
			putAged(t, l, dir, "logs/a", "logs/b")
			if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			l.afterJudge = func(key string) {
				if key == "logs/a" {
					if err := damage(filepath.Join(dir, "logs", "a"+metadataSuffix)); err != nil {
						t.Error(err)
					}
				}
			}
			l.processLifecycle(t.Context())
			wantExists(t, l, map[string]bool{"logs/a": true, "logs/b": false})
			if !logged(logs, "lifecycle: object skipped, its age is unknown", "logs/a") {
				t.Error("the pass did not log the object")
			}
		})
	}
}

// TestMissingSidecar_UsesFileTime: an object written without a sidecar still
// ages by its file's modification time.
func TestMissingSidecar_UsesFileTime(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	l := persistentStore(t, dir)
	putAged(t, l, dir, "logs/a")
	if err := os.Remove(filepath.Join(dir, "logs", "a"+metadataSuffix)); err != nil {
		t.Fatal(err)
	}
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	wantExists(t, l, map[string]bool{"logs/a": false})
}
