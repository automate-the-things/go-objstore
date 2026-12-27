package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// hooked is a store that calls onGet before each read.
type hooked struct {
	store.Store
	onGet func(name string)
}

func (h *hooked) Get(ctx context.Context, name string) ([]byte, error) {
	h.onGet(name)
	return h.Store.Get(ctx, name)
}

// stopped is a repository in which a run wrote its packs and its index and
// stopped before its snapshot.
type stopped struct {
	st    *store.Memory
	h     *hooked
	r     *repo.Repository
	root  string
	large []byte
	index seal.ID
	// pack is one of the packs the run left, and chunks how many it holds.
	pack   seal.ID
	chunks int
}

func stopBeforeSnapshot(t *testing.T) *stopped {
	t.Helper()
	ctx := context.Background()
	s := &stopped{st: store.NewMemory()}
	_ = newRepo(t, s.st)
	s.root, s.large, _ = tree(t)
	f := &faulty{Store: s.st, fail: failing("put", "/snapshots/")(nil)}
	s.h = &hooked{Store: f, onGet: func(string) {}}
	r, err := repo.Open(ctx, s.h, prefix, passphrase(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	s.r = r
	_, err = Run(ctx, r, s.root, at(0))
	assertBackupError(t, err, ErrRepository, errDown)
	f.fail = func(string, string) error { return nil }

	ids, err := r.ListIndexes(ctx)
	if err != nil || len(ids) != 1 {
		t.Fatalf("the stopped run left indexes %v, %v; want one", ids, err)
	}
	s.index = ids[0]
	entries, err := r.ReadIndex(ctx, s.index)
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	s.pack = entries[0].Pack
	for _, e := range entries {
		if e.Pack == s.pack {
			s.chunks++
		}
	}
	return s
}

func (s *stopped) packName() string {
	return s.r.Layout().Name(repo.KindPack, s.pack)
}

// damage changes one byte of the pack's first chunk.
func (s *stopped) damage(t *testing.T) {
	t.Helper()
	data, err := s.st.Get(context.Background(), s.packName())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	bad := bytes.Clone(data)
	bad[0] ^= 1
	s.st.Replace(s.packName(), bad)
}

// restores restores the snapshot and compares both files with the source.
func (s *stopped) restores(t *testing.T, id seal.ID) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "out")
	if _, err := restore.Restore(context.Background(), s.r, id, target, restore.Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for _, rel := range []string{smallName, filepath.Join(dirName, largeName)} {
		want, err := os.ReadFile(filepath.Join(s.root, rel))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(target, rel)); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s: %d bytes, want %d, %v", rel, len(got), len(want), err)
		}
	}
}

// TestDamagedAfterStop damages or removes a pack that a stopped run left in
// its index. The next run stores the pack's chunks again, and its snapshot and
// those of the runs after it restore. The IDs of the two indexes are random, so
// the test repeats until the index of the stopped run is the first in name
// order, where the damaged pack is found first.
func TestDamagedAfterStop(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testing.T, *stopped){
		"damaged": func(t *testing.T, s *stopped) { s.damage(t) },
		"missing": func(_ *testing.T, s *stopped) { s.st.Delete(s.packName()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 32 {
				s := stopBeforeSnapshot(t)
				change(t, s)
				res, err := Run(ctx, s.r, s.root, at(1))
				if err != nil {
					t.Fatalf("second run: %v", err)
				}
				s.restores(t, res.Snapshot)
				if res.Stats.ChunksNew != s.chunks || res.Stats.BytesNew == 0 || res.Stats.PacksWritten == 0 {
					t.Fatalf("second run %+v, want the %d chunks of the pack stored again", res.Stats, s.chunks)
				}

				// The later runs find the good copy and read no pack.
				reads := 0
				s.h.onGet = func(name string) {
					if strings.Contains(name, "/packs/") {
						reads++
					}
				}
				for i := 2; i < 4; i++ {
					reads = 0
					later, err := Run(ctx, s.r, s.root, at(i))
					if err != nil {
						t.Fatalf("run %d: %v", i+1, err)
					}
					if later.Stats.ChunksNew != 0 || reads != 0 {
						t.Fatalf("run %d stored %d chunks and read %d packs, want none", i+1, later.Stats.ChunksNew, reads)
					}
					s.restores(t, later.Snapshot)
				}
				if bytes.Compare(s.index[:], res.Index[:]) < 0 {
					return
				}
			}
			t.Fatal("the index of the stopped run was never the first")
		})
	}
}
