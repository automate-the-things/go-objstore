package repo_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/chunker"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// TestMixedRepository restores and verifies a repository that an agent without
// compression wrote, before and after a backup adds a compressed pack to it.
func TestMixedRepository(t *testing.T) {
	ctx := context.Background()
	st, before := loadFixture(t, "testdata/main-b92b917f")
	r, err := repo.Open(ctx, st, "", repo.Passphrase(t, "correct horse"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	// testdata/README.md has the program that wrote these files.
	var oldText, newText []byte
	for i := range 40 {
		oldText = fmt.Appendf(oldText, "line %d of the old text. ", i)
		newText = fmt.Appendf(newText, "line %d of the new text. ", i)
	}
	files := map[string][]byte{"empty": nil, "repeated": bytes.Repeat([]byte("old. "), 100), "text": oldText}
	snaps, err := r.ListSnapshots(ctx)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ListSnapshots = %v, %v; want one", snaps, err)
	}
	oldIndex, err := r.LoadIndex(ctx)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	const oldChunks = 6
	assertRestores(t, r, snaps[0], files)
	rep, err := restore.Verify(ctx, r, restore.VerifyOptions{})
	if err != nil || len(rep.Problems) != 0 || rep.Snapshots != 1 || rep.Packs != 1 || rep.Chunks != oldChunks || rep.Files != 3 {
		t.Fatalf("Verify of the fixture = %+v, %v", rep, err)
	}

	// A compressed backup of the same files and two more. One of these begins
	// with old chunks and ends with new ones.
	both := map[string][]byte{"both": slices.Concat(oldText, newText), "new": newText}
	maps.Copy(both, files)
	root := t.TempDir()
	for name, content := range both {
		if err := os.WriteFile(filepath.Join(root, name), content, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	res, err := backup.Run(ctx, r, root, backup.Options{Host: "h"})
	if err != nil || res.Stats.PacksWritten != 1 || res.Stats.ChunksNew == 0 || res.Stats.ChunksDeduped <= oldChunks {
		t.Fatalf("Run = %+v, %v; want one new pack and every old chunk used again", res, err)
	}
	ix, err := r.LoadIndex(ctx)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	snap, err := r.ReadSnapshot(ctx, res.Snapshot)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	for _, n := range snap.Nodes {
		var plain, compressed int
		for _, id := range n.Chunks {
			e, ok := ix.Lookup(id)
			if !ok {
				t.Fatalf("%s: chunk %s is not in the index", n.Path, id)
			}
			if old, ok := oldIndex.Lookup(id); ok {
				if e != old || e.Length <= e.Plain {
					t.Fatalf("%s: old chunk has entry %+v, want the uncompressed %+v", n.Path, e, old)
				}
				plain++
			} else if e.Length < e.Plain {
				compressed++
			}
		}
		if _, isOld := files[n.Path]; isOld && plain != len(n.Chunks) {
			t.Fatalf("%s: %d of %d chunks are old, want all", n.Path, plain, len(n.Chunks))
		}
		if n.Path == "both" && (plain == 0 || compressed == 0) {
			t.Fatalf("both has %d old and %d compressed chunks, want some of each", plain, compressed)
		}
	}
	assertRestores(t, r, snaps[0], files)
	assertRestores(t, r, res.Snapshot, both)
	rep, err = restore.Verify(ctx, r, restore.VerifyOptions{})
	if err != nil || len(rep.Problems) != 0 || rep.Snapshots != 2 || rep.Packs != 2 ||
		rep.Chunks != oldChunks+res.Stats.ChunksNew || rep.Files != len(files)+len(both) {
		t.Fatalf("Verify of both generations = %+v, %v", rep, err)
	}
	for name, want := range before {
		if got, err := st.Get(ctx, name); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("the backup changed %s, %v", name, err)
		}
	}
}

// loadFixture copies the repository in dir to a memory store, so a test cannot
// write to the fixture. It returns the store and the objects by name.
func loadFixture(t *testing.T, dir string) (*store.Memory, map[string][]byte) {
	t.Helper()
	st, objects := store.NewMemory(), map[string][]byte{}
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		objects[name] = data
		return st.Put(context.Background(), name, data)
	})
	if err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	return st, objects
}

// assertRestores restores the snapshot, which has to hold exactly files.
func assertRestores(t *testing.T, r *repo.Repository, id seal.ID, files map[string][]byte) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "out")
	if _, err := restore.Restore(context.Background(), r, id, target, restore.Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != len(files) {
		t.Fatalf("%d files restored, %v; want %d", len(entries), err, len(files))
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s: %d bytes, want %d, %v", name, len(got), len(want), err)
		}
	}
}

// TestVerifyWrongTrailer verifies a pack whose trailer has the wrong plain size
// for a chunk, while its index has the right one. Restore reads the chunk with
// the index entry, so Verify has to check the file with it too, and find a wrong
// digest.
func TestVerifyWrongTrailer(t *testing.T) {
	ctx := context.Background()
	r, st := repo.NewTestRepo(t)
	data := bytes.Repeat([]byte("a chunk. "), 40)
	chunk, err := r.ChunkID(data)
	if err != nil {
		t.Fatalf("ChunkID: %v", err)
	}
	p := r.NewPacker()
	if err := p.Add(ctx, chunk, data); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	index, err := r.WriteIndex(ctx, p.Entries())
	if err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	pack, wrong, err := r.WrongTrailer(ctx, p.Entries())
	if err != nil {
		t.Fatalf("WrongTrailer: %v", err)
	}
	st.Replace(pack, wrong)

	when := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sum := sha256.Sum256(data)
	for _, tc := range []struct {
		name, digest string
		problems     int
	}{
		// The pack and its index are reported in both cases.
		{"right digest", hex.EncodeToString(sum[:]), 2},
		{"wrong digest", strings.Repeat("0", 64), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := r.WriteSnapshot(ctx, &repo.Snapshot{Time: when, Host: "h", Root: "/srv", Nodes: []repo.Node{
				{Path: ".", Type: repo.NodeDir, Mode: fs.ModeDir | 0o755, ModTime: when},
				{
					Path: "a", Type: repo.NodeFile, Mode: 0o644, ModTime: when,
					Size: int64(len(data)), SHA256: tc.digest, Chunks: []seal.ID{chunk},
				},
			}})
			if err != nil {
				t.Fatalf("WriteSnapshot: %v", err)
			}
			rep, err := restore.Verify(ctx, r, restore.VerifyOptions{Snapshots: []seal.ID{snap}})
			if !errors.Is(err, restore.ErrCorrupt) || len(rep.Problems) != tc.problems || rep.Bytes != int64(len(data)) {
				t.Fatalf("Verify = %+v, %v; want %d problems and the file read", rep, err, tc.problems)
			}
			for i, want := range []string{r.Layout().Name(repo.KindIndex, index), pack, r.Layout().Name(repo.KindSnapshot, snap)}[:tc.problems] {
				if rep.Problems[i].Object != want {
					t.Fatalf("problem %d is %v, want one of %s", i, rep.Problems[i], want)
				}
			}
		})
	}
}

// writeTree writes one file per content, named so that a backup reads them in
// order, and returns the directory.

func writeTree(t *testing.T, contents [][]byte) string {
	t.Helper()
	root := t.TempDir()
	for i, c := range contents {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("file-%02d", i)), c, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	return root
}

// TestDamagedPackIsNotReused repeats a backup that an older agent did not
// finish, after a chunk in the pack it left was damaged. The pack's trailer
// still opens and lists the right chunks. The backup fails in the same way when
// the older agent stopped before it wrote its index and when it stopped after.
func TestDamagedPackIsNotReused(t *testing.T) {
	ctx := context.Background()
	for _, indexed := range []bool{false, true} {
		for _, damaged := range []int{0, 1, 2} {
			t.Run(fmt.Sprintf("indexed %v, chunk %d", indexed, damaged), func(t *testing.T) {
				t.Parallel()
				r, st := repo.NewTestRepo(t)
				// A file below the smallest chunk size is one chunk.
				contents := [][]byte{[]byte("first file"), []byte("second file"), []byte("third file")}
				entries, err := r.WriteVersion1Pack(ctx, contents...)
				if err != nil {
					t.Fatalf("WriteVersion1Pack: %v", err)
				}
				if indexed {
					if _, err := r.WriteIndex(ctx, entries); err != nil {
						t.Fatalf("WriteIndex: %v", err)
					}
				}
				name := r.Layout().Name(repo.KindPack, entries[0].Pack)
				pack, err := st.Get(ctx, name)
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				e := entries[damaged]
				bad := bytes.Clone(pack)
				bad[e.Offset+uint64(e.Length)-1] ^= 1
				st.Replace(name, bad)
				if _, err := r.LoadPack(ctx, e.Pack); err != nil {
					t.Fatalf("LoadPack: %v; want an intact trailer", err)
				}

				root := writeTree(t, contents)
				assertRefused(t, r, root)

				// With the pack intact the same backup takes it over.
				st.Replace(name, pack)
				res, err := backup.Run(ctx, r, root, backup.Options{Host: "h"})
				if err != nil || res.Stats.PacksWritten != 0 || (res.Stats.PacksReused == 1) == indexed ||
					(res.Stats.ChunksDeduped == len(contents)) != indexed {
					t.Fatalf("Run on the intact pack = %+v, %v", res, err)
				}
			})
		}
	}
}

// assertRefused backs up root, which has to fail because of a damaged pack,
// without a snapshot and without a mark.
func assertRefused(t *testing.T, r *repo.Repository, root string) {
	t.Helper()
	ctx := context.Background()
	if _, err := backup.Run(ctx, r, root, backup.Options{Host: "h"}); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("Run = %v, want %v", err, repo.ErrCorrupt)
	}
	if snaps, err := r.ListSnapshots(ctx); err != nil || len(snaps) != 0 {
		t.Fatalf("%d snapshots, %v; want none", len(snaps), err)
	}
	if marks, err := r.ListMarks(ctx); err != nil || len(marks) != 0 {
		t.Fatalf("%d marks, %v; want none", len(marks), err)
	}
}

// TestIndexOfOtherPack has an index that describes the uncompressed form of a
// pack, while the store holds the compressed form. Both have the same ID and
// open, but the entries of the index do not locate the chunks.
func TestIndexOfOtherPack(t *testing.T) {
	ctx := context.Background()
	r, st := repo.NewTestRepo(t)
	var contents [][]byte
	for i := range 3 {
		contents = append(contents, bytes.Repeat(fmt.Appendf(nil, "file %d. ", i), 50))
	}
	old, err := r.WriteVersion1Pack(ctx, contents...)
	if err != nil {
		t.Fatalf("WriteVersion1Pack: %v", err)
	}
	if _, err := r.WriteIndex(ctx, old); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}
	st.Delete(r.Layout().Name(repo.KindPack, old[0].Pack))
	p := r.NewPacker()
	for i, c := range contents {
		if err := p.Add(ctx, old[i].Chunk, c); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	for i, e := range p.Entries() {
		if e.Pack != old[i].Pack || e == old[i] {
			t.Fatalf("entry %d is %+v, want the pack of %+v and another place", i, e, old[i])
		}
	}
	assertRefused(t, r, writeTree(t, contents))
}

// writeStoppedRun stores what a backup of contents by an agent without
// compression leaves when it stops before its last pack: every full pack, no
// index and no snapshot. It returns the packs' IDs.
func writeStoppedRun(t *testing.T, r *repo.Repository, contents [][]byte) map[seal.ID]bool {
	t.Helper()
	packs := map[seal.ID]bool{}
	var pending [][]byte
	size := 0
	for _, content := range contents {
		c, err := chunker.New(bytes.NewReader(content), r.Config().Chunker)
		if err != nil {
			t.Fatalf("chunker.New: %v", err)
		}
		for {
			ch, err := c.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("Next: %v", err)
			}
			blob := len(ch.Data) + seal.Overhead
			if len(pending) > 0 && size+blob > r.Config().PackSize {
				entries, err := r.WriteVersion1Pack(context.Background(), pending...)
				if err != nil {
					t.Fatalf("WriteVersion1Pack: %v", err)
				}
				packs[entries[0].Pack] = true
				pending, size = nil, 0
			}
			pending = append(pending, bytes.Clone(ch.Data))
			size += blob
		}
	}
	return packs
}

// TestStoppedOldRun backs up a tree after an agent without compression stopped
// part way through the same tree. Compressed chunks fill a pack later, so the
// new packs hold other chunks than the old ones and get other IDs.
func TestStoppedOldRun(t *testing.T) {
	ctx := context.Background()
	r, _ := repo.NewTestRepo(t)
	contents := make([][]byte, 3)
	for i := range contents {
		for n := 0; len(contents[i]) < 3*repo.MinPackSize; n++ {
			contents[i] = fmt.Appendf(contents[i], "file %d has line %d of its text. ", i, n)
		}
	}
	old := writeStoppedRun(t, r, contents)
	if len(old) < 2 {
		t.Fatalf("%d old packs, want more than one", len(old))
	}

	root := writeTree(t, contents)
	res, err := backup.Run(ctx, r, root, backup.Options{Host: "h"})
	if err != nil || res.Stats.PacksWritten == 0 || res.Stats.PacksReused != 0 {
		t.Fatalf("Run = %+v, %v; want new packs only", res, err)
	}

	// The new snapshot uses no old pack and restores in full.
	ix, err := r.LoadIndex(ctx)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	snap, err := r.ReadSnapshot(ctx, res.Snapshot)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	for i := range snap.Nodes {
		n := &snap.Nodes[i]
		for _, id := range n.Chunks {
			if e, ok := ix.Lookup(id); !ok || old[e.Pack] {
				t.Fatalf("%s: chunk %s has entry %+v, %v; want one in a new pack", n.Path, id, e, ok)
			}
		}
	}
	target := filepath.Join(t.TempDir(), "out")
	if _, err := restore.Restore(ctx, r, res.Snapshot, target, restore.Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for i, want := range contents {
		got, err := os.ReadFile(filepath.Join(target, fmt.Sprintf("file-%02d", i)))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored file %d: %d bytes, want %d, %v", i, len(got), len(want), err)
		}
	}

	// Verify reports each old pack as an orphan, and nothing else.
	rep, err := restore.Verify(ctx, r, restore.VerifyOptions{})
	if !errors.Is(err, restore.ErrOrphan) || len(rep.Problems) != len(old) || rep.Packs != res.Stats.PacksWritten {
		t.Fatalf("Verify = %+v, %v; want %d orphans", rep, err, len(old))
	}
	reported := map[string]bool{}
	for _, p := range rep.Problems {
		if !errors.Is(p, restore.ErrOrphan) {
			t.Fatalf("Verify reports %v", p)
		}
		reported[p.Object] = true
	}
	for id := range old {
		if !reported[r.Layout().Name(repo.KindPack, id)] {
			t.Fatalf("Verify does not report the old pack %s", id)
		}
	}
}

// TestReusable asks whether a run can use a stored pack again, before and after a
// snapshot refers to it. A damaged or missing pack is an error, also when a
// snapshot refers to it, and so is an entry that is not the one of the pack's
// trailer.
func TestReusable(t *testing.T) {
	ctx := context.Background()
	contents := [][]byte{[]byte("first file"), []byte("second file"), []byte("third file")}
	keep := func(*store.Memory, string, []byte) {}
	for name, tc := range map[string]struct {
		change func(st *store.Memory, name string, pack []byte)
		entry  func(e *repo.Entry)
		want   bool
	}{
		"intact": {change: keep, want: true},
		"damaged": {change: func(st *store.Memory, name string, pack []byte) {
			bad := bytes.Clone(pack)
			bad[0] ^= 1
			st.Replace(name, bad)
		}},
		"missing":      {change: func(st *store.Memory, name string, _ []byte) { st.Delete(name) }},
		"other offset": {change: keep, entry: func(e *repo.Entry) { e.Offset++ }},
		"other length": {change: keep, entry: func(e *repo.Entry) { e.Length++ }},
		"other size":   {change: keep, entry: func(e *repo.Entry) { e.Plain++ }},
		"other chunk":  {change: keep, entry: func(e *repo.Entry) { e.Chunk[0] ^= 1 }},
	} {
		for _, finished := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, finished %v", name, finished), func(t *testing.T) {
				t.Parallel()
				r, st := repo.NewTestRepo(t)
				res, err := backup.Run(ctx, r, writeTree(t, contents), backup.Options{Host: "h"})
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if !finished {
					st.Delete(r.Layout().Name(repo.KindSnapshot, res.Snapshot))
				}
				entries, err := r.ReadIndex(ctx, res.Index)
				if err != nil {
					t.Fatalf("ReadIndex: %v", err)
				}
				name := r.Layout().Name(repo.KindPack, entries[0].Pack)
				pack, err := st.Get(ctx, name)
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				tc.change(st, name, pack)

				p := r.NewPacker()
				for _, e := range entries {
					if tc.entry != nil {
						tc.entry(&e)
					}
					got, err := p.Reusable(ctx, e)
					if got != tc.want || errors.Is(err, repo.ErrCorrupt) == tc.want || (err == nil) != tc.want {
						t.Fatalf("Reusable(%+v) = %v, %v; want %v", e, got, err, tc.want)
					}
				}
				// An avoided pack is not read, and its chunks are stored again.
				p.Avoid(map[seal.ID]bool{entries[0].Pack: true})
				if got, err := p.Reusable(ctx, entries[0]); got || err != nil {
					t.Fatalf("Reusable in an avoided pack = %v, %v; want false", got, err)
				}
			})
		}
	}
}

// TestReusableErrors checks that a canceled run learns nothing about a pack.
func TestReusableErrors(t *testing.T) {
	r, _ := repo.NewTestRepo(t)
	res, err := backup.Run(context.Background(), r, writeTree(t, [][]byte{[]byte("a file")}), backup.Options{Host: "h"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	entries, err := r.ReadIndex(context.Background(), res.Index)
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	p := r.NewPacker()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ok, err := p.Reusable(ctx, entries[0]); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("Reusable = %v, %v; want %v", ok, err, context.Canceled)
	}
	if ok, err := p.Reusable(context.Background(), entries[0]); !ok || err != nil {
		t.Fatalf("Reusable after the cancellation = %v, %v; want true", ok, err)
	}
}
