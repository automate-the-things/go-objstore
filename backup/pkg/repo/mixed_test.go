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
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/chunker"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// TestMixedRepository restores and verifies a repository that holds the
// uncompressed packs of an older agent and new compressed ones.
func TestMixedRepository(t *testing.T) {
	ctx := context.Background()
	r, _ := repo.NewTestRepo(t)

	text := func(kind string, i int) []byte {
		return bytes.Repeat([]byte(fmt.Sprintf("%s chunk %d. ", kind, i)), 40+7*i)
	}
	var oldData, newData [][]byte
	for i := range 4 {
		oldData = append(oldData, text("old", i))
		newData = append(newData, text("new", i))
	}
	oldIDs, err := r.WriteVersion1(ctx, oldData...)
	if err != nil {
		t.Fatalf("WriteVersion1: %v", err)
	}
	p := r.NewPacker()
	var newIDs []seal.ID
	for _, c := range newData {
		id, err := r.ChunkID(c)
		if err != nil {
			t.Fatalf("ChunkID: %v", err)
		}
		if err := p.Add(ctx, id, c); err != nil {
			t.Fatalf("Add: %v", err)
		}
		newIDs = append(newIDs, id)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if _, err := r.WriteIndex(ctx, p.Entries()); err != nil {
		t.Fatalf("WriteIndex: %v", err)
	}

	ix, err := r.LoadIndex(ctx)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	for i := range oldIDs {
		if e, ok := ix.Lookup(oldIDs[i]); !ok || int(e.Plain) != len(oldData[i]) || e.Length <= e.Plain {
			t.Fatalf("old chunk %d: entry %+v, %v", i, e, ok)
		}
		if e, ok := ix.Lookup(newIDs[i]); !ok || int(e.Plain) != len(newData[i]) || e.Length >= e.Plain {
			t.Fatalf("new chunk %d: entry %+v, %v", i, e, ok)
		}
	}

	when := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	snap := &repo.Snapshot{Time: when, Host: "h", Root: "/srv", Nodes: []repo.Node{
		{Path: ".", Type: repo.NodeDir, Mode: fs.ModeDir | 0o755, ModTime: when},
	}}
	want := map[string][]byte{}
	addFile := func(name string, ids []seal.ID, data [][]byte) {
		content := bytes.Join(data, nil)
		sum := sha256.Sum256(content)
		want[name] = content
		snap.Nodes = append(snap.Nodes, repo.Node{
			Path: name, Type: repo.NodeFile, Mode: 0o644, ModTime: when,
			Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:]), Chunks: ids,
		})
	}
	var bothIDs []seal.ID
	var bothData [][]byte
	for i := range oldIDs {
		bothIDs = append(bothIDs, oldIDs[i], newIDs[i])
		bothData = append(bothData, oldData[i], newData[i])
	}
	addFile("both", bothIDs, bothData)
	addFile("new", newIDs, newData)
	addFile("old", oldIDs, oldData)
	id, err := r.WriteSnapshot(ctx, snap)
	if err != nil {
		t.Fatalf("WriteSnapshot: %v", err)
	}

	target := filepath.Join(t.TempDir(), "out")
	if _, err := restore.Restore(ctx, r, id, target, restore.Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for name, content := range want {
		got, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || !bytes.Equal(got, content) {
			t.Fatalf("restored %s: %d bytes, want %d, %v", name, len(got), len(content), err)
		}
	}
	rep, err := restore.Verify(ctx, r, restore.VerifyOptions{})
	if err != nil || len(rep.Problems) != 0 || rep.Packs != 2 || rep.Chunks != 8 || rep.Files != 3 {
		t.Fatalf("Verify = %+v, %v", rep, err)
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
// still opens and lists the right chunks.
func TestDamagedPackIsNotReused(t *testing.T) {
	ctx := context.Background()
	for _, damaged := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("chunk %d", damaged), func(t *testing.T) {
			r, st := repo.NewTestRepo(t)
			// A file below the smallest chunk size is one chunk.
			contents := [][]byte{[]byte("first file"), []byte("second file"), []byte("third file")}
			entries, err := r.WriteVersion1Pack(ctx, contents...)
			if err != nil {
				t.Fatalf("WriteVersion1Pack: %v", err)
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
			_, err = backup.Run(ctx, r, root, backup.Options{Host: "h"})
			if !errors.Is(err, repo.ErrCorrupt) {
				t.Fatalf("Run = %v, want %v", err, repo.ErrCorrupt)
			}
			snaps, err := r.ListSnapshots(ctx)
			if err != nil || len(snaps) != 0 {
				t.Fatalf("%d snapshots, %v; want none", len(snaps), err)
			}

			// With the pack intact the same backup takes it over.
			st.Replace(name, pack)
			res, err := backup.Run(ctx, r, root, backup.Options{Host: "h"})
			if err != nil || res.Stats.PacksReused != 1 || res.Stats.PacksWritten != 0 {
				t.Fatalf("Run on the intact pack = %+v, %v", res, err)
			}
		})
	}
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

// TestReusableAfterStop stops a run after its index and before its snapshot, and
// asks whether the next run can use the pack again. A damaged or missing one is
// refused and its chunks go to a new pack; one that a snapshot refers to is not
// read.
func TestReusableAfterStop(t *testing.T) {
	ctx := context.Background()
	contents := [][]byte{[]byte("first file"), []byte("second file"), []byte("third file")}
	damage := func(st *store.Memory, name string, pack []byte) {
		bad := bytes.Clone(pack)
		bad[0] ^= 1
		st.Replace(name, bad)
	}
	for name, tc := range map[string]struct {
		finished bool
		change   func(st *store.Memory, name string, pack []byte)
		want     bool
	}{
		"intact":              {false, func(*store.Memory, string, []byte) {}, true},
		"damaged":             {false, damage, false},
		"missing":             {false, func(st *store.Memory, name string, _ []byte) { st.Delete(name) }, false},
		"damaged, but in use": {true, damage, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, st := repo.NewTestRepo(t)
			res, err := backup.Run(ctx, r, writeTree(t, contents), backup.Options{Host: "h"})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if !tc.finished {
				st.Delete(r.Layout().Name(repo.KindSnapshot, res.Snapshot))
			}
			ix, err := r.LoadIndex(ctx)
			if err != nil {
				t.Fatalf("LoadIndex: %v", err)
			}
			entries, err := r.ReadIndex(ctx, res.Index)
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			old := entries[0].Pack
			packName := r.Layout().Name(repo.KindPack, old)
			pack, err := st.Get(ctx, packName)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			tc.change(st, packName, pack)

			p := r.NewPacker()
			avoid := map[seal.ID]bool{}
			p.Avoid(avoid)
			for _, c := range contents {
				id, err := r.ChunkID(c)
				if err != nil {
					t.Fatalf("ChunkID: %v", err)
				}
				e, ok := ix.Lookup(id)
				if !ok {
					t.Fatalf("chunk %s is not in the index", id)
				}
				got, err := p.Reusable(ctx, ix, e)
				if err != nil || got != tc.want {
					t.Fatalf("Reusable = %v, %v; want %v", got, err, tc.want)
				}
				if got {
					continue
				}
				if err := p.Add(ctx, id, c); err != nil {
					t.Fatalf("Add: %v", err)
				}
			}
			if err := p.Flush(ctx); err != nil {
				t.Fatalf("Flush: %v", err)
			}
			if len(avoid) != 0 {
				t.Fatalf("the caller's map has %d packs, want none", len(avoid))
			}
			if tc.want {
				if len(p.Entries()) != 0 {
					t.Fatalf("%d chunks stored again, want none", len(p.Entries()))
				}
				return
			}
			if len(p.Entries()) != len(contents) {
				t.Fatalf("%d chunks stored again, want %d", len(p.Entries()), len(contents))
			}
			for i, e := range p.Entries() {
				got, err := r.ReadChunk(ctx, e)
				if err != nil || e.Pack == old || !bytes.Equal(got, contents[i]) {
					t.Fatalf("chunk %d from pack %s: %q, %v", i, e.Pack, got, err)
				}
			}
		})
	}
}

// TestReusableErrors checks that a canceled run learns nothing about a pack.
func TestReusableErrors(t *testing.T) {
	r, st := repo.NewTestRepo(t)
	res, err := backup.Run(context.Background(), r, writeTree(t, [][]byte{[]byte("a file")}), backup.Options{Host: "h"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	st.Delete(r.Layout().Name(repo.KindSnapshot, res.Snapshot))
	ix, err := r.LoadIndex(context.Background())
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	entries, err := r.ReadIndex(context.Background(), res.Index)
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	p := r.NewPacker()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ok, err := p.Reusable(ctx, ix, entries[0]); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("Reusable = %v, %v; want %v", ok, err, context.Canceled)
	}
	if ok, err := p.Reusable(context.Background(), ix, entries[0]); !ok || err != nil {
		t.Fatalf("Reusable after the cancellation = %v, %v; want true", ok, err)
	}
}
