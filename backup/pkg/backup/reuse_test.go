package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/backup/pkg/prune"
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
	st   *store.Memory
	h    *hooked
	r    *repo.Repository
	root string
	// pack is one of the packs the run left, and chunks how many it holds.
	pack   seal.ID
	chunks int
}

func stopBeforeSnapshot(t *testing.T) *stopped {
	t.Helper()
	ctx := context.Background()
	s := &stopped{st: store.NewMemory()}
	_ = newRepo(t, s.st)
	s.root, _, _ = tree(t)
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
	entries, err := r.ReadIndex(ctx, ids[0])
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

// finish stores a snapshot that refers to the packs of the stopped run.
func (s *stopped) finish(t *testing.T) {
	t.Helper()
	if _, err := Run(context.Background(), s.r, s.root, at(1)); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// refused runs a backup that has to fail because a stored pack is missing or
// damaged. The run adds no snapshot and writes nothing under marks/.
func (s *stopped) refused(t *testing.T, opts Options) {
	t.Helper()
	ctx := context.Background()
	before, err := s.r.ListSnapshots(ctx)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	f := s.h.Store.(*faulty)
	f.fail = failing("put", "/marks/")(nil)
	_, err = Run(ctx, s.r, s.root, opts)
	f.fail = func(string, string) error { return nil }
	assertBackupError(t, err, ErrRepository, repo.ErrCorrupt)
	if !strings.Contains(err.Error(), s.packName()) {
		t.Fatalf("error %v does not name the pack %s", err, s.packName())
	}
	after, err := s.r.ListSnapshots(ctx)
	if err != nil || !slices.Equal(after, before) {
		t.Fatalf("snapshots %v, %v; want %v", after, err, before)
	}
	if ids, err := s.r.ListMarks(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("marks %v, %v; want none", ids, err)
	}
}

// TestDamagedIndexedPack damages or removes a pack that an index names. The next
// run that needs a chunk in it fails, whether or not a snapshot refers to it.
func TestDamagedIndexedPack(t *testing.T) {
	for _, state := range []struct {
		name  string
		reach func(*stopped, *testing.T)
	}{
		{"no snapshot", func(*stopped, *testing.T) {}},
		{"in a snapshot", (*stopped).finish},
	} {
		for _, change := range []struct {
			name string
			do   func(*stopped, *testing.T)
		}{
			{"damaged", (*stopped).damage},
			{"missing", func(s *stopped, _ *testing.T) { s.st.Delete(s.packName()) }},
		} {
			t.Run(state.name+", "+change.name, func(t *testing.T) {
				t.Parallel()
				s := stopBeforeSnapshot(t)
				state.reach(s, t)
				change.do(s, t)
				for i := 2; i < 4; i++ {
					s.refused(t, at(i))
				}
			})
		}
	}
}

// TestDamagedThenPruned leaves the state in which each backup fails because of a
// damaged pack that no snapshot uses. Verify names the pack. Prune marks it, for
// which the repository needs a snapshot to keep: here one of another directory.
// The next backup then stores the chunks again, and its snapshot restores before
// and after later prune runs removed the pack.
func TestDamagedThenPruned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := stopBeforeSnapshot(t)
	s.damage(t)
	s.refused(t, at(1))
	rep, err := restore.Verify(ctx, s.r, restore.VerifyOptions{})
	if err == nil || rep == nil || !slices.ContainsFunc(rep.Problems, func(p *restore.Error) bool { return p.Object == s.packName() }) {
		t.Fatalf("Verify = %+v, %v; want a problem with %s", rep, err, s.packName())
	}

	p, err := prune.Open(ctx, s.st, prefix, passphrase(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	pruned := func(after time.Duration) error {
		now := at(3).Now().Add(after)
		_, err := p.Run(ctx, prune.Policy{Last: 1}, prune.Options{Now: func() time.Time { return now }})
		return err
	}
	if err := pruned(0); !errors.Is(err, prune.ErrKeepsNothing) {
		t.Fatalf("prune without a snapshot: %v, want %v", err, prune.ErrKeepsNothing)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "note"), []byte("another directory"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Run(ctx, s.r, other, at(2)); err != nil {
		t.Fatalf("Run on another directory: %v", err)
	}
	if err := pruned(0); err != nil {
		t.Fatalf("prune: %v", err)
	}

	res, err := Run(ctx, s.r, s.root, at(4))
	if err != nil {
		t.Fatalf("Run after prune: %v", err)
	}
	if res.Stats.ChunksNew < s.chunks || res.Stats.PacksReused != 0 {
		t.Fatalf("run after prune %+v, want the %d chunks of the pack stored again", res.Stats, s.chunks)
	}
	s.restores(t, res.Snapshot)
	for i := 1; i < 4; i++ {
		if err := pruned(time.Duration(i) * 48 * time.Hour); err != nil {
			t.Fatalf("prune %d: %v", i+1, err)
		}
		s.restores(t, res.Snapshot)
	}
	if ok, err := s.st.Exists(ctx, s.packName()); err != nil || ok {
		t.Fatalf("the damaged pack is still stored: %v, %v", ok, err)
	}
	if rep, err := restore.Verify(ctx, s.r, restore.VerifyOptions{}); err != nil {
		t.Fatalf("Verify = %+v, %v; want no problem", rep, err)
	}
}

// TestReadsEachPackOnce checks that every run opens each stored pack it refers
// to, and reads it once, also when a snapshot refers to it already.
func TestReadsEachPackOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := stopBeforeSnapshot(t)
	packs := countPacks(t, s.st)
	reads := map[string]int{}
	s.h.onGet = func(name string) {
		if strings.Contains(name, "/packs/") {
			reads[name]++
		}
	}
	for i := 1; i < 4; i++ {
		clear(reads)
		res, err := Run(ctx, s.r, s.root, at(i))
		if err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		if res.Stats.ChunksNew != 0 || len(reads) != packs {
			t.Fatalf("run %d stored %d chunks and read %d packs, want 0 and %d", i+1, res.Stats.ChunksNew, len(reads), packs)
		}
		for name, n := range reads {
			if n != 1 {
				t.Fatalf("run %d read %s %d times", i+1, name, n)
			}
		}
	}
}

// TestCheckStops ends a run during the check of a stored pack: by its context
// and by a store that fails. No snapshot is published, and the error does not say
// that the pack is damaged.
func TestCheckStops(t *testing.T) {
	t.Parallel()
	s := stopBeforeSnapshot(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.h.onGet = func(name string) {
		if strings.Contains(name, "/packs/") {
			cancel()
		}
	}
	_, err := Run(ctx, s.r, s.root, at(1))
	assertBackupError(t, err, ErrCanceled, context.Canceled)
	s.h.onGet = func(string) {}

	ctx = context.Background()
	s.h.Store.(*faulty).fail = failing("get", "/packs/")(nil)
	_, err = Run(ctx, s.r, s.root, at(1))
	assertBackupError(t, err, ErrRepository, errDown)
	if errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("error %v says that the pack is damaged", err)
	}
	if ids, err := s.r.ListSnapshots(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("snapshots %v, %v; want none", ids, err)
	}
}
