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

package storagefs_test

import (
	"slices"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

// readNames returns the sorted names in the directory name.
func readNames(t *testing.T, sfs *storagefs.StorageFS, name string) []string {
	t.Helper()
	d, err := sfs.Open(name)
	if err != nil {
		t.Fatalf("Open(%q): %v", name, err)
	}
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(-1)
	if err != nil {
		t.Fatalf("Readdirnames(%q): %v", name, err)
	}
	slices.Sort(names)
	return names
}

func TestNestedLocal_DirectoryLifecycle(t *testing.T) {
	store := newRenameStore(t)
	sfs := storagefs.New(store)

	if err := sfs.MkdirAll("docs/examples", 0750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFiles(t, store, "docs/a.txt", "docs/examples/b.txt")

	for _, dir := range []string{"docs", "docs/examples"} {
		info, err := sfs.Stat(dir)
		if err != nil {
			t.Fatalf("Stat(%q): %v", dir, err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0750 {
			t.Errorf("Stat(%q) mode = %v, want a directory with 0750", dir, info.Mode())
		}
	}
	if info, err := sfs.Stat("docs/examples/b.txt"); err != nil || info.IsDir() || info.Size() != int64(len("docs/examples/b.txt")) {
		t.Errorf("Stat(docs/examples/b.txt) = %v, %v, want a file with its size", info, err)
	}
	if got, want := readNames(t, sfs, "docs"), []string{"a.txt", "examples"}; !slices.Equal(got, want) {
		t.Errorf("names in docs = %q, want %q", got, want)
	}
	if got, want := readNames(t, sfs, "docs/examples"), []string{"b.txt"}; !slices.Equal(got, want) {
		t.Errorf("names in docs/examples = %q, want %q", got, want)
	}

	if err := sfs.Rename("docs", "manual"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	assertContent(t, store, "manual/examples/b.txt", "docs/examples/b.txt")
	assertKeys(t, store,
		"manual/.dir", "manual/a.txt", "manual/examples/.dir", "manual/examples/b.txt",
		".meta/manual/.dir", ".meta/manual/a.txt", ".meta/manual/examples/.dir", ".meta/manual/examples/b.txt")
	if info, err := sfs.Stat("manual/examples"); err != nil || info.Mode().Perm() != 0750 {
		t.Errorf("Stat(manual/examples) = %v, %v, want mode 0750", info, err)
	}

	if err := sfs.RemoveAll("manual"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	assertKeys(t, store)
}
