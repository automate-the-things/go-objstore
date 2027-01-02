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
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestArchive_WithoutStoreLockCopiesOneWrite: where the platform has no lock
// between processes, a Put through the same store still waits until a direct
// archive has read both files of the object, so the copy never has the data of
// one write and the metadata of another.
func TestArchive_WithoutStoreLockCopiesOneWrite(t *testing.T) {
	withoutFileLock(t)
	const key = "logs/a"
	open := func() *Local {
		l := New().(*Local)
		if err := l.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	put := func(l *Local, revision string) error {
		return l.PutWithMetadata(t.Context(), key, strings.NewReader(revision),
			&common.Metadata{Custom: map[string]string{"revision": revision}})
	}
	revisionOf := func(l *Local) (body, revision string) {
		t.Helper()
		r, err := l.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := l.GetMetadata(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), metadata.Custom["revision"]
	}

	source, destination := open(), open()
	if err := put(source, "first"); err != nil {
		t.Fatal(err)
	}
	staged, written := make(chan struct{}), make(chan error, 1)
	source.afterStage = func(string) { close(staged) }
	ran := false
	source.betweenArchiveReads = func(string) {
		ran = true
		go func() { written <- put(source, "second") }()
		<-staged
		// The Put has only its two renames left. Give it the time to do them.
		select {
		case err := <-written:
			t.Error("a Put ended between the two reads of the archive")
			written <- err
		case <-time.After(100 * time.Millisecond):
		}
	}

	if err := source.Archive(key, destination); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the archive did not run the hook between its reads")
	}
	if err := <-written; err != nil {
		t.Fatalf("the Put that waited for the archive: %v", err)
	}
	if body, revision := revisionOf(destination); body != "first" || revision != "first" {
		t.Errorf("archived data %q with the metadata of %q, want both of the first write", body, revision)
	}
	if body, revision := revisionOf(source); body != "second" || revision != "second" {
		t.Errorf("source has data %q with the metadata of %q, want both of the second write", body, revision)
	}
}
