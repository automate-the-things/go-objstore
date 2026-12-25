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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// newUnpublishableLocal returns a store in which the data of "obj" cannot be
// published: a directory stands where the data file goes, so the rename over
// it fails after the sidecar was published. It also returns the sidecar path.
func newUnpublishableLocal(t *testing.T) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	l := New().(*Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "obj"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	return l, filepath.Join(dir, "obj"+metadataSuffix)
}

// putUnpublishable puts "obj" and checks that the publish error comes back.
func putUnpublishable(t *testing.T, l *Local) error {
	t.Helper()
	md := &common.Metadata{ContentType: "text/new"}
	err := l.PutWithMetadata(context.Background(), "obj", bytes.NewReader([]byte("new")), md)
	var linkErr *os.LinkError
	if !errors.As(err, &linkErr) {
		t.Fatalf("put = %v, want the rename error of the data", err)
	}
	return err
}

// A put whose data cannot be published puts the old metadata back (#243).
func TestPutPublishFailureRestoresMetadata(t *testing.T) {
	l, sidecar := newUnpublishableLocal(t)
	old := []byte(`{"content_type":"text/old"}`)
	if err := os.WriteFile(sidecar, old, 0o600); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	err := putUnpublishable(t, l)
	if strings.Contains(err.Error(), "restore metadata") {
		t.Fatalf("put = %v, want no rollback error", err)
	}
	got, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	if !bytes.Equal(got, old) {
		t.Fatalf("sidecar = %s, want the old one %s", got, old)
	}
}

// Without old metadata the rollback removes the new sidecar (#243).
func TestPutPublishFailureRemovesNewMetadata(t *testing.T) {
	l, sidecar := newUnpublishableLocal(t)

	err := putUnpublishable(t, l)
	if strings.Contains(err.Error(), "restore metadata") {
		t.Fatalf("put = %v, want no rollback error", err)
	}
	if _, err := os.Lstat(sidecar); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("sidecar stat = %v, want not exist", err)
	}
}

// When the old metadata cannot be put back either, the caller gets both
// errors (#243). The old sidecar is a link to a directory: it can be replaced
// but not read, so there is nothing to restore it from.
func TestPutPublishAndRollbackFailureReturnsBoth(t *testing.T) {
	l, sidecar := newUnpublishableLocal(t)
	if err := os.Symlink("obj", sidecar); err != nil {
		t.Skipf("symlink: %v", err)
	}

	err := putUnpublishable(t, l)
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "restore metadata") {
		t.Fatalf("put = %v, want the rollback error joined", err)
	}
}
