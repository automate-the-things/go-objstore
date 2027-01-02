package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

const (
	goldenDir    = "testdata/golden/store"
	goldenPrefix = "repo"

	// goldenPassphrase opens the golden repository. It is public test data
	// and protects nothing.
	goldenPassphrase = "golden test data, not a secret"
)

// goldenChunks are the chunks of the one file in the golden snapshot.
func goldenChunks() [][]byte {
	return [][]byte{
		[]byte(strings.Repeat("golden chunk one\n", 10)),
		[]byte(strings.Repeat("golden chunk two\n", 8)),
	}
}

// goldenSnapshot is the golden manifest for a file with the given chunk IDs.
func goldenSnapshot(ids []seal.ID) *Snapshot {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	content := bytes.Join(goldenChunks(), nil)
	sum := sha256.Sum256(content)
	return &Snapshot{
		Version: 1, Time: when, Host: "golden-host", Root: "/srv/golden",
		Nodes: []Node{
			{Path: ".", Type: NodeDir, Mode: fs.ModeDir | 0o755, ModTime: when},
			{Path: "file.txt", Type: NodeFile, Mode: 0o644, Size: int64(len(content)), ModTime: when,
				SHA256: hex.EncodeToString(sum[:]), Chunks: ids},
			{Path: "link", Type: NodeSymlink, Mode: fs.ModeSymlink | 0o777, ModTime: when, Target: "file.txt"},
		},
		Skipped: 1,
	}
}

// goldenMark is the golden prune mark, which names the given pack.
func goldenMark(pack seal.ID) *Mark {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &Mark{Version: 1, Time: when.Add(time.Hour), Packs: []Marked{{Pack: pack, Since: when}}}
}

// writeGoldenObjects writes the golden repository into dir, one file for each
// stored object. scripts/golden-objects.sh calls it with the code of a release.
func writeGoldenObjects(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	r, err := Init(ctx, st, goldenPrefix, passphrase(t, goldenPassphrase), Options{Chunker: smallChunks, PackSize: MinPackSize})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = r.Close() }()

	p := r.NewPacker()
	var ids []seal.ID
	for _, c := range goldenChunks() {
		id, err := r.ChunkID(c)
		if err != nil {
			t.Fatalf("ChunkID: %v", err)
		}
		if err := p.Add(ctx, id, c); err != nil {
			t.Fatalf("Add: %v", err)
		}
		ids = append(ids, id)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if _, err := r.WriteIndex(ctx, p.Entries()); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	if _, err := r.WriteSnapshot(ctx, goldenSnapshot(ids)); err != nil {
		t.Fatalf("WriteSnapshot: %v", err)
	}
	if _, err := r.WriteMark(ctx, goldenMark(p.Entries()[0].Pack)); err != nil {
		t.Fatalf("WriteMark: %v", err)
	}

	st.Each(func(name string, data []byte) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

// loadGolden returns a store with every file below dir as an object.
func loadGolden(t *testing.T, dir string) *store.Memory {
	t.Helper()
	st := store.NewMemory()
	root := os.DirFS(dir)
	err := fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		return st.Put(context.Background(), name, data)
	})
	if err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	return st
}

func openGolden(t *testing.T, st store.Store) *Repository {
	t.Helper()
	r, err := Open(context.Background(), st, goldenPrefix, passphrase(t, goldenPassphrase))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// goldenEntries returns the index entries of the golden chunks, in order.
func goldenEntries(t *testing.T, r *Repository) []Entry {
	t.Helper()
	ix, err := r.LoadIndex(context.Background())
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	var entries []Entry
	for i, c := range goldenChunks() {
		id, err := r.ChunkID(c)
		if err != nil {
			t.Fatalf("ChunkID: %v", err)
		}
		e, ok := ix.Lookup(id)
		if !ok {
			t.Fatalf("chunk %d is not in the index", i)
		}
		entries = append(entries, e)
	}
	return entries
}

// TestGoldenObjects reads a repository that an earlier version wrote (see
// testdata/golden/README.md). When it fails, the change under test breaks the
// reading of existing backups: fix the change, not the files.
func TestGoldenObjects(t *testing.T) {
	ctx := context.Background()
	written := t.TempDir()
	writeGoldenObjects(t, written)
	for name, dir := range map[string]string{"golden": goldenDir, "written now": written} {
		t.Run(name, func(t *testing.T) {
			r := openGolden(t, loadGolden(t, dir))
			if cfg := r.Config(); cfg.Version != 1 || cfg.Chunker != smallChunks || cfg.PackSize != MinPackSize {
				t.Errorf("config = %+v", cfg)
			}

			var ids []seal.ID
			for i, e := range goldenEntries(t, r) {
				got, err := r.ReadChunk(ctx, e)
				if err != nil || !bytes.Equal(got, goldenChunks()[i]) {
					t.Fatalf("ReadChunk(%d) = %q, %v", i, got, err)
				}
				ids = append(ids, e.Chunk)
			}

			list, err := r.ListSnapshots(ctx)
			if err != nil || len(list) != 1 {
				t.Fatalf("ListSnapshots = %v, %v; want one", list, err)
			}
			got, err := r.ReadSnapshot(ctx, list[0])
			if err != nil {
				t.Fatalf("ReadSnapshot: %v", err)
			}
			if want := goldenSnapshot(ids); !reflect.DeepEqual(got, want) {
				t.Fatalf("snapshot = %+v, want %+v", got, want)
			}

			marks, err := r.ListMarks(ctx)
			if err != nil || len(marks) != 1 {
				t.Fatalf("ListMarks = %v, %v; want one", marks, err)
			}
			mark, err := r.ReadMark(ctx, marks[0])
			if err != nil {
				t.Fatalf("ReadMark: %v", err)
			}
			if want := goldenMark(goldenEntries(t, r)[0].Pack); !reflect.DeepEqual(mark, want) {
				t.Fatalf("mark = %+v, want %+v", mark, want)
			}
		})
	}
}

// TestGoldenObjectsDamaged checks that a damaged pack is refused, wherever the
// damage is.
func TestGoldenObjectsDamaged(t *testing.T) {
	ctx := context.Background()
	st := loadGolden(t, goldenDir)
	r := openGolden(t, st)
	e := goldenEntries(t, r)[0]
	name := r.Layout().Name(KindPack, e.Pack)
	orig, err := st.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	flip := func(i int) []byte {
		b := bytes.Clone(orig)
		b[i] ^= 1
		return b
	}
	for name2, data := range map[string][]byte{
		"chunk":   flip(int(e.Offset) + int(e.Length)/2),
		"trailer": flip(len(orig) - 10),
		"cut":     orig[:len(orig)-1],
	} {
		t.Run(name2, func(t *testing.T) {
			st.Replace(name, data)
			_, err := r.ReadChunk(ctx, e)
			assertRepoError(t, err, ErrCorrupt)
		})
	}
}
