package repo_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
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
