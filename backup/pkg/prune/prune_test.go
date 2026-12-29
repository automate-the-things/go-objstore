package prune

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	enclave "github.com/jeremyhahn/go-enclave"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/chunker"
	"github.com/jeremyhahn/go-objstore/backup/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/restore"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

const prefix = "backups/site"

var (
	smallChunks = chunker.Params{Min: 64, Avg: 256, Max: 1024}
	errDown     = errors.New("backend down")
	// t0 is when the first test snapshot is taken; sweep is a run late
	// enough to remove what the run at mark marked.
	t0    = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	mark  = t0.Add(3 * time.Hour)
	sweep = mark.Add(DefaultGrace)
)

func passphrase(t *testing.T) keyseam.Provider {
	t.Helper()
	h, err := enclave.NewMemory([]byte("correct horse"))
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	p, err := keyseam.NewPassphraseProvider(h, 0)
	if err != nil {
		t.Fatalf("NewPassphraseProvider: %v", err)
	}
	return p
}

// pruning is the privileged store prune runs with. It fails the failAt-th
// Remove, and any call fail rejects. policies are its server's. List leaves out
// the names in hide and adds those in stale, as a listing that is behind does. Exists
// answers no for the names in deny.
type pruning struct {
	*store.Memory
	policies []*objstore.LifecyclePolicy
	removes  int
	failAt   int
	fail     func(op, name string) error
	hide     map[string]bool
	deny     map[string]bool
	stale    []string
}

func (s *pruning) check(op, name string) error {
	if s.fail != nil {
		return s.fail(op, name)
	}
	return nil
}

func (s *pruning) GetPolicies(_ context.Context, p string) ([]*objstore.LifecyclePolicy, error) {
	if err := s.check("policies", p); err != nil {
		return nil, err
	}
	return s.policies, nil
}

func (s *pruning) Get(ctx context.Context, name string) ([]byte, error) {
	if err := s.check("get", name); err != nil {
		return nil, err
	}
	return s.Memory.Get(ctx, name)
}

func (s *pruning) List(ctx context.Context, p string) ([]string, error) {
	if err := s.check("list", p); err != nil {
		return nil, err
	}
	names, err := s.Memory.List(ctx, p)
	for _, name := range s.stale {
		if strings.HasPrefix(name, p) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool { return s.hide[name] }), err
}

func (s *pruning) Exists(ctx context.Context, name string) (bool, error) {
	if err := s.check("exists", name); err != nil {
		return false, err
	}
	if s.deny[name] {
		return false, nil
	}
	return s.Memory.Exists(ctx, name)
}

func (s *pruning) Put(ctx context.Context, name string, data []byte) error {
	if err := s.check("put", name); err != nil {
		return err
	}
	return s.Memory.Put(ctx, name, data)
}

func (s *pruning) Remove(ctx context.Context, name string) error {
	s.removes++
	if s.removes == s.failAt {
		return errDown
	}
	if err := s.check("remove", name); err != nil {
		return err
	}
	return s.Memory.Remove(ctx, name)
}

// hooked is the backup's write-once store. before runs once, ahead of the
// first Put of a name containing on.
type hooked struct {
	store.Store
	on     string
	before func()
}

func (h *hooked) Put(ctx context.Context, name string, data []byte) error {
	if h.before != nil && strings.Contains(name, h.on) {
		f := h.before
		h.before = nil
		f()
	}
	return h.Store.Put(ctx, name, data)
}

type fixture struct {
	mem  *store.Memory
	st   *pruning
	hook *hooked
	// r is the repository backups write through; it cannot remove.
	r  *repo.Repository
	pr *Pruner
	// dir holds the source directories backed up.
	dir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	fx := &fixture{mem: store.NewMemory(), dir: t.TempDir()}
	fx.st = &pruning{Memory: fx.mem}
	fx.hook = &hooked{Store: fx.mem}
	var err error
	fx.r, err = repo.Init(ctx, fx.hook, prefix, passphrase(t), repo.Options{Chunker: smallChunks, PackSize: repo.MinPackSize})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = fx.r.Close() })
	fx.pr, err = Open(ctx, fx.st, prefix, passphrase(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = fx.pr.Close() })
	return fx
}

func content(seed byte, n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{seed}).Read(b)
	return b
}

// backup stores files as a snapshot taken at at.
func (fx *fixture) backup(t *testing.T, at time.Time, files map[string][]byte) seal.ID {
	t.Helper()
	return fx.backupOf(t, "h", "src", at, files)
}

// backupOf backs up files as host's source directory src at at.
func (fx *fixture) backupOf(t *testing.T, host, src string, at time.Time, files map[string][]byte) seal.ID {
	t.Helper()
	res, err := backup.Run(context.Background(), fx.r, fx.tree(t, src, files), backup.Options{Host: host, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatalf("backup.Run: %v", err)
	}
	return res.Snapshot
}

func (fx *fixture) run(t *testing.T, pol Policy, at time.Time) *Report {
	t.Helper()
	rep, err := fx.pr.Run(context.Background(), pol, Options{Now: func() time.Time { return at }})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return rep
}

var (
	fileA = content(1, 8<<10)
	fileB = content(2, 8<<10)
	fileC = content(3, 8<<10)
)

// three stores three snapshots: s1 holds a, s2 holds b, s3 holds b and c.
// Keeping the last two forgets s1, and with it every chunk of a.
func (fx *fixture) three(t *testing.T) (s1, s2, s3 seal.ID) {
	t.Helper()
	s1 = fx.backup(t, t0, map[string][]byte{"a": fileA})
	s2 = fx.backup(t, t0.Add(time.Hour), map[string][]byte{"b": fileB})
	s3 = fx.backup(t, t0.Add(2*time.Hour), map[string][]byte{"b": fileB, "c": fileC})
	return s1, s2, s3
}

// chunksOf returns the chunks of every file in snapshot id.
func (fx *fixture) chunksOf(t *testing.T, id seal.ID) map[seal.ID]bool {
	t.Helper()
	s, err := fx.r.ReadSnapshot(context.Background(), id)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	out := map[seal.ID]bool{}
	for _, n := range s.Nodes {
		for _, c := range n.Chunks {
			out[c] = true
		}
	}
	return out
}

// packsOf returns the packs the index maps chunks to.
func (fx *fixture) packsOf(t *testing.T, chunks map[seal.ID]bool) map[seal.ID]bool {
	t.Helper()
	ix, err := fx.r.LoadIndex(context.Background())
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	out := map[seal.ID]bool{}
	for c := range chunks {
		if e, ok := ix.Lookup(c); ok {
			out[e.Pack] = true
		}
	}
	return out
}

// verify checks the whole repository, or only snapshots when given, and
// fails on any problem but a pack no index names when orphans are allowed.
func (fx *fixture) verify(t *testing.T, orphans bool, snapshots ...seal.ID) {
	t.Helper()
	rep, err := restore.Verify(context.Background(), fx.r, restore.VerifyOptions{Snapshots: snapshots})
	if rep == nil {
		t.Fatalf("Verify: %v", err)
	}
	for _, p := range rep.Problems {
		if !orphans || !errors.Is(p, restore.ErrOrphan) {
			t.Fatalf("Verify: %v", p)
		}
	}
	if !orphans && err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

// restored restores snapshot id and checks it holds files.
func (fx *fixture) restored(t *testing.T, id seal.ID, files map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	if _, err := restore.Restore(context.Background(), fx.r, id, dir, restore.Options{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("restored %s: %d bytes, %v", name, len(got), err)
		}
	}
}

func contents(m *store.Memory) map[string]string {
	out := map[string]string{}
	m.Each(func(name string, data []byte) { out[name] = string(data) })
	return out
}

func sameContents(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("%d objects, %d before", len(after), len(before))
	}
	for name, data := range before {
		if after[name] != data {
			t.Fatalf("%s changed", name)
		}
	}
}

func assertPruneError(t *testing.T, err error, want ...error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not a *prune.Error", err)
	}
	for _, w := range want {
		if !errors.Is(err, w) {
			t.Fatalf("error %v does not match %v", err, w)
		}
	}
	if e.Error() == "" {
		t.Fatal("empty message")
	}
	return e
}

func TestPrune(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	s1, s2, s3 := fx.three(t)
	gone := fx.chunksOf(t, s1)
	for c := range fx.chunksOf(t, s3) {
		delete(gone, c)
	}
	goneP := fx.packsOf(t, gone)
	pol := Policy{Last: 2}

	// The first run forgets s1 and marks its packs; it removes no pack.
	rep := fx.run(t, pol, mark)
	if len(rep.Kept) != 2 || len(rep.Forgotten) != 1 || rep.Forgotten[0] != s1 ||
		len(rep.Removed) != 0 || rep.Marked != len(goneP) || len(rep.Superseded) != 3 || (rep.Index == seal.ID{}) {
		t.Fatalf("first run %+v", rep)
	}
	if ok, _ := fx.mem.Exists(ctx, fx.r.Layout().Name(repo.KindSnapshot, s1)); ok {
		t.Fatal("the forgotten snapshot is still stored")
	}
	fx.verify(t, false)

	// Within the grace period the marked packs stay.
	rep = fx.run(t, pol, sweep.Add(-time.Minute))
	if len(rep.Removed) != 0 || rep.Marked != len(goneP) {
		t.Fatalf("run within grace %+v", rep)
	}

	// After it they go, with every chunk only s1 used.
	rep = fx.run(t, pol, sweep)
	if len(rep.Removed) != len(goneP) || rep.Marked != 0 || rep.RemovedBytes < int64(len(fileA)) || len(rep.Superseded) != 1 {
		t.Fatalf("sweep %+v", rep)
	}
	for _, id := range rep.Removed {
		if !goneP[id] {
			t.Fatalf("removed pack %s held a kept chunk", id)
		}
		if ok, _ := fx.mem.Exists(ctx, fx.r.Layout().Name(repo.KindPack, id)); ok {
			t.Fatalf("removed pack %s is still stored", id)
		}
	}
	ix, err := fx.r.LoadIndex(ctx)
	if err != nil {
		t.Fatalf("LoadIndex: %v", err)
	}
	for c := range gone {
		if _, ok := ix.Lookup(c); ok {
			t.Fatalf("forgotten chunk %s is still indexed", c)
		}
	}
	if ids, _ := fx.r.ListMarks(ctx); len(ids) != 1 {
		t.Fatalf("%d marks left", len(ids))
	}
	fx.verify(t, false)
	fx.restored(t, s2, map[string][]byte{"b": fileB})
	fx.restored(t, s3, map[string][]byte{"b": fileB, "c": fileC})

	// Nothing is left to do.
	rep = fx.run(t, pol, sweep.Add(time.Hour))
	if len(rep.Forgotten) != 0 || len(rep.Removed) != 0 || len(rep.Superseded) != 0 || rep.Marked != 0 {
		t.Fatalf("idle run %+v", rep)
	}
}

func TestPartlyUsedPacks(t *testing.T) {
	fx := newFixture(t)
	// a and b share a pack; b alone is kept.
	small := content(4, 3<<10)
	fx.backup(t, t0, map[string][]byte{"a": small, "b": fileB})
	s2 := fx.backup(t, t0.Add(time.Hour), map[string][]byte{"b": fileB})
	rep := fx.run(t, Policy{Last: 1}, mark)
	if rep.Partial < 1 || rep.UnusedBytes == 0 || rep.UnusedBytes > int64(len(small))+1<<10 {
		t.Fatalf("report %+v", rep)
	}
	rep = fx.run(t, Policy{Last: 1}, sweep)
	if rep.Partial < 1 || rep.UnusedBytes == 0 {
		t.Fatalf("sweep %+v", rep)
	}
	fx.verify(t, false)
	fx.restored(t, s2, map[string][]byte{"b": fileB})
}

// TestBackupDuringPrune runs a backup that dedups against packs a prune run
// marks while the backup is under way.
func TestBackupDuringPrune(t *testing.T) {
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"a": fileA})
	fx.backup(t, t0.Add(time.Hour), map[string][]byte{"b": fileB})
	var marked *Report
	fx.hook.on = "/snapshots/"
	fx.hook.before = func() { marked = fx.run(t, Policy{Last: 1}, mark) }
	s3 := fx.backup(t, t0.Add(2*time.Hour), map[string][]byte{"a": fileA})
	if marked == nil || marked.Marked == 0 {
		t.Fatalf("mark run %+v", marked)
	}
	rep := fx.run(t, Policy{Last: 2}, sweep)
	if len(rep.Removed) != 0 {
		t.Fatalf("sweep removed %d packs the running backup used", len(rep.Removed))
	}
	fx.verify(t, false)
	fx.restored(t, s3, map[string][]byte{"a": fileA})
}

// TestBackupBetweenMarkAndSweep runs a backup of the forgotten content after
// the mark: it stores it again, under other pack names, so the sweep loses
// nothing.
func TestBackupBetweenMarkAndSweep(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	s1 := fx.backup(t, t0, map[string][]byte{"a": fileA})
	fx.backup(t, t0.Add(time.Hour), map[string][]byte{"b": fileB})
	oldP := fx.packsOf(t, fx.chunksOf(t, s1))
	fx.run(t, Policy{Last: 1}, mark)
	res, err := backup.Run(ctx, fx.r, fx.tree(t, "src", map[string][]byte{"a": fileA}),
		backup.Options{Host: "h", Now: func() time.Time { return mark.Add(time.Hour) }})
	if err != nil {
		t.Fatalf("backup.Run: %v", err)
	}
	if res.Stats.ChunksDeduped != 0 || res.Stats.PacksReused != 0 || res.Stats.PacksWritten != len(oldP) {
		t.Fatalf("backup after mark %+v", res.Stats)
	}
	// The sweep keeps the old packs, which the kept snapshot's chunks are in,
	// but indexes the new copies; later runs mark and remove the old ones.
	rep := fx.run(t, Policy{Last: 2}, sweep)
	if len(rep.Removed) != 0 || rep.Marked != 0 {
		t.Fatalf("sweep %+v", rep)
	}
	// Until then Verify reports the old packs as in no index.
	fx.verify(t, true)
	if rep = fx.run(t, Policy{Last: 2}, sweep.Add(time.Hour)); rep.Marked != len(oldP) {
		t.Fatalf("run after sweep %+v", rep)
	}
	rep = fx.run(t, Policy{Last: 2}, sweep.Add(time.Hour+DefaultGrace))
	if len(rep.Removed) != len(oldP) {
		t.Fatalf("second sweep %+v", rep)
	}
	for _, id := range rep.Removed {
		if !oldP[id] {
			t.Fatalf("sweep removed %s, not a marked pack", id)
		}
	}
	fx.verify(t, false)
	fx.restored(t, res.Snapshot, map[string][]byte{"a": fileA})
}

// stopped backs up files as a run that stopped after it wrote its index, and
// returns the index and the packs it names.
func (fx *fixture) stopped(t *testing.T, host string, files map[string][]byte) (seal.ID, []seal.ID) {
	t.Helper()
	ctx := context.Background()
	res, err := backup.Run(ctx, fx.r, fx.tree(t, host, files), backup.Options{Host: host, Now: func() time.Time { return t0 }})
	if err != nil {
		t.Fatalf("backup.Run: %v", err)
	}
	fx.mem.Delete(fx.r.Layout().Name(repo.KindSnapshot, res.Snapshot))
	entries, err := fx.r.ReadIndex(ctx, res.Index)
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	var packs []seal.ID
	for _, e := range entries {
		if !slices.Contains(packs, e.Pack) {
			packs = append(packs, e.Pack)
		}
	}
	return res.Index, packs
}

// damage changes the first chunk of each pack.
func (fx *fixture) damage(t *testing.T, packs []seal.ID) {
	t.Helper()
	for _, id := range packs {
		name := fx.r.Layout().Name(repo.KindPack, id)
		data, err := fx.mem.Get(context.Background(), name)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		bad := bytes.Clone(data)
		bad[0] ^= 1
		fx.mem.Replace(name, bad)
	}
}

// markPacks stores a mark that names packs since at.
func (fx *fixture) markPacks(t *testing.T, at time.Time, packs []seal.ID) {
	t.Helper()
	m := &repo.Mark{Time: at.UTC()}
	for _, id := range packs {
		m.Packs = append(m.Packs, repo.Marked{Pack: id, Since: at.UTC()})
	}
	if _, err := fx.r.WriteMark(context.Background(), m); err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
}

// pruneAll runs prune until it has marked and removed all it can, and calls
// check after each run.
func (fx *fixture) pruneAll(t *testing.T, check func()) {
	t.Helper()
	for i := range 4 {
		fx.run(t, Policy{Last: 1}, mark.Add(time.Duration(i)*2*DefaultGrace))
		check()
	}
}

// bothOrders repeats trial with new repositories until each of the n
// comparisons it returns was seen true and false. The IDs of marks and indexes
// differ in each repository, and their order decides which one is read first.
func bothOrders(t *testing.T, n int, trial func() []bool) {
	t.Helper()
	seen := map[int]bool{}
	for range 64 {
		for i, less := range trial() {
			if less {
				seen[2*i] = true
			} else {
				seen[2*i+1] = true
			}
		}
		if len(seen) == 2*n {
			return
		}
	}
	t.Fatalf("saw only %d of %d orders", len(seen), 2*n)
}

func less(a, b seal.ID) bool {
	return bytes.Compare(a[:], b[:]) < 0
}

// TestTwoMarksThenPrune has two marks that each name a damaged pack, neither the
// pack of the other. Two backups store the chunks again, and the merged index
// names the good copy of both.
func TestTwoMarksThenPrune(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bothOrders(t, 2, func() []bool {
		fx := newFixture(t)
		a, b := map[string][]byte{"a": fileA}, map[string][]byte{"b": fileB}
		oldA, packsA := fx.stopped(t, "h1", a)
		oldB, packsB := fx.stopped(t, "h2", b)
		for _, packs := range [][]seal.ID{packsA[:1], packsB[:1]} {
			fx.damage(t, packs)
			fx.markPacks(t, t0, packs)
		}
		repair := func(host string, files map[string][]byte) *backup.Result {
			res, err := backup.Run(ctx, fx.r, fx.tree(t, host, files),
				backup.Options{Host: host, Now: func() time.Time { return t0.Add(time.Hour) }})
			if err != nil {
				t.Fatalf("backup.Run: %v", err)
			}
			return res
		}
		resA, resB := repair("h1", a), repair("h2", b)
		fx.pruneAll(t, func() {
			fx.restored(t, resA.Snapshot, a)
			fx.restored(t, resB.Snapshot, b)
		})
		fx.verify(t, false)
		return []bool{less(oldA, resA.Index), less(oldB, resB.Index)}
	})
}

// TestBackupAfterMarksRead has a backup store the chunks of a marked, damaged
// pack again after a prune run has listed the marks and before it lists the
// indexes.
func TestBackupAfterMarksRead(t *testing.T) {
	t.Parallel()
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		a := map[string][]byte{"a": fileA}
		fx.backup(t, t0, map[string][]byte{"c": fileC})
		old, packs := fx.stopped(t, "h1", a)
		fx.damage(t, packs[:1])
		fx.markPacks(t, t0, packs[:1])
		var res *backup.Result
		fx.st.fail = func(op, name string) error {
			if res == nil && op == "list" && strings.Contains(name, "/snapshots") {
				var err error
				res, err = backup.Run(context.Background(), fx.r, fx.tree(t, "h1", a),
					backup.Options{Host: "h1", Now: func() time.Time { return t0.Add(time.Hour) }})
				if err != nil {
					t.Fatalf("backup.Run: %v", err)
				}
			}
			return nil
		}
		fx.pruneAll(t, func() { fx.restored(t, res.Snapshot, a) })
		fx.verify(t, false)
		return []bool{less(old, res.Index)}
	})
}

// twoCopies has two stopped runs store the file a, each in packs of its own.
// It returns the indexes and the packs of both.
func (fx *fixture) twoCopies(t *testing.T, a []byte) (ix1, ix2 seal.ID, packs1, packs2 []seal.ID) {
	t.Helper()
	fx.hook.on = "/packs/"
	fx.hook.before = func() {
		ix2, packs2 = fx.stopped(t, "h2", map[string][]byte{"a": a, "b": content(6, 1<<10)})
	}
	ix1, packs1 = fx.stopped(t, "h1", map[string][]byte{"a": a})
	if len(packs1) != 1 || len(packs2) != 1 || packs1[0] == packs2[0] {
		t.Fatalf("packs %v and %v, want one each", packs1, packs2)
	}
	return ix1, ix2, packs1, packs2
}

// damageLast damages the last chunk of pack id, which must not be one of chunks.
// After twoCopies the last chunk of the second pack is one of the file b.
func (fx *fixture) damageLast(t *testing.T, id seal.ID, chunks map[seal.ID]bool) {
	t.Helper()
	p, err := fx.r.LoadPack(context.Background(), id)
	if err != nil {
		t.Fatalf("LoadPack: %v", err)
	}
	last := p.Entries[len(p.Entries)-1]
	if chunks[last.Chunk] {
		t.Fatal("the last chunk of the pack is one of the file a")
	}
	name := fx.r.Layout().Name(repo.KindPack, id)
	data, err := fx.mem.Get(context.Background(), name)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	data = bytes.Clone(data)
	data[last.Offset] ^= 1
	fx.mem.Replace(name, data)
}

// TestPruneDuringReuse prunes while a backup refers to the good copy of a
// chunk, before its snapshot is stored. No snapshot refers to the good or to the
// damaged pack yet, and only the damaged one has a mark.
func TestPruneDuringReuse(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		fx.backup(t, t0, map[string][]byte{"c": fileC})
		ix1, ix2, bad, _ := fx.twoCopies(t, small)
		fx.damage(t, bad)
		fx.markPacks(t, t0, bad)
		fx.hook.on = "/snapshots/"
		fx.hook.before = func() { fx.run(t, Policy{Last: 1}, mark.Add(-time.Hour)) }
		id := fx.backupOf(t, "h1", "h1", mark.Add(-time.Hour), a)
		fx.restored(t, id, a)
		fx.pruneAll(t, func() { fx.restored(t, id, a) })
		fx.verify(t, false)
		return []bool{less(ix1, ix2)}
	})
}

// TestEveryCopyMarked has marks on both copies of a chunk that a snapshot
// needs, of which one is damaged. Prune keeps the good one, and takes its mark
// away because a snapshot uses it.
func TestEveryCopyMarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		ix1, ix2, good, bad := fx.twoCopies(t, small)
		id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
		fx.damage(t, bad)
		fx.markPacks(t, t0.Add(time.Hour), append(slices.Clone(good), bad...))
		fx.pruneAll(t, func() { fx.restored(t, id, a) })
		if got, err := fx.r.Condemned(ctx); err != nil || got[good[0]] {
			t.Fatalf("marked packs %v, %v; want the good copy without a mark", got, err)
		}
		return []bool{less(ix1, ix2)}
	})
}

// TestUnmarkedCopyDamaged prunes when two packs that no mark names hold the same
// chunk and one of them is damaged. Restore reads the other one before the
// prune, so the merged index has to name it.
func TestUnmarkedCopyDamaged(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		ix1, ix2, _, bad := fx.twoCopies(t, small)
		id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
		fx.damage(t, bad)
		fx.restored(t, id, a)
		fx.pruneAll(t, func() { fx.restored(t, id, a) })
		return []bool{less(ix1, ix2)}
	})
}

// TestNeighborDamaged prunes when two packs hold the same chunks and another
// chunk in one of them is damaged. The copies in that pack open, but a backup
// reuses only a pack that is good as a whole, so the merged index has to name the
// other pack and the next backup succeeds.
func TestNeighborDamaged(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		ix1, ix2, good, bad := fx.twoCopies(t, small)
		id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
		chunks := fx.chunksOf(t, id)
		fx.damageLast(t, bad[0], chunks)

		fx.run(t, Policy{Last: 1}, mark)
		if got := fx.packsOf(t, chunks); len(got) != 1 || !got[good[0]] {
			t.Fatalf("the index names packs %v, want only the sound one %s", got, good[0])
		}
		again := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), a)
		fx.pruneAll(t, func() { fx.restored(t, again, a) })
		fx.verify(t, false)
		return []bool{less(ix1, ix2)}
	})
}

// TestNoSoundPack prunes when each of two packs holds the same chunks and has a
// damaged one. The merged index names a copy that opens for every chunk.
func TestNoSoundPack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		ix1, ix2, first, second := fx.twoCopies(t, small)
		id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
		for i, pack := range []seal.ID{first[0], second[0]} {
			p, err := fx.r.LoadPack(ctx, pack)
			if err != nil || len(p.Entries) < 2 {
				t.Fatalf("LoadPack = %v, %v; want two chunks or more", p, err)
			}
			name := fx.r.Layout().Name(repo.KindPack, pack)
			data, err := fx.mem.Get(ctx, name)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			data = bytes.Clone(data)
			data[p.Entries[i].Offset] ^= 1
			fx.mem.Replace(name, data)
		}
		fx.pruneAll(t, func() { fx.restored(t, id, a) })
		return []bool{less(ix1, ix2)}
	})
}

// TestGoodCopyNotRead prunes when the preferred copy of a chunk is damaged and
// the store does not return the other one. The run stops and changes nothing,
// and the next one, which can read the good copy, keeps it.
func TestGoodCopyNotRead(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	for name, tc := range map[string]struct {
		answer error
		want   []error
	}{
		"read error": {errDown, []error{ErrRepository, errDown}},
		"not found":  {store.ErrNotFound, []error{ErrNoGoodCopy}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			_, _, good, bad := fx.twoCopies(t, small)
			id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
			fx.damage(t, bad)
			// Prune tries a copy that a mark names last.
			fx.markPacks(t, t0, good)
			before := contents(fx.mem)
			goodName := fx.r.Layout().Name(repo.KindPack, good[0])
			fx.st.fail = func(op, name string) error {
				if op == "get" && name == goodName {
					return tc.answer
				}
				return nil
			}
			_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			if e := assertPruneError(t, err, tc.want...); !strings.Contains(e.Object, goodName) {
				t.Fatalf("error %v does not name the pack %s", e, goodName)
			}
			sameContents(t, before, contents(fx.mem))

			fx.st.fail = nil
			fx.pruneAll(t, func() { fx.restored(t, id, a) })
			if got := fx.packsOf(t, fx.chunksOf(t, id)); len(got) != 1 || !got[good[0]] {
				t.Fatalf("the index names packs %v, want only the good one %s", got, good[0])
			}
		})
	}
}

// TestGoodCopyNotFoundDuringBackup is the same while a backup refers to the
// chunks and has not stored its snapshot, so no snapshot needs them yet. The run
// that stops marks the pack it did not find, and changes nothing else.
func TestGoodCopyNotFoundDuringBackup(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"c": fileC})
	_, _, packs1, packs2 := fx.twoCopies(t, small)
	fx.hook.on = "/snapshots/"
	fx.hook.before = func() {
		// The copy that the index prefers is damaged after the backup read it.
		p, err := fx.r.LoadPack(context.Background(), packs1[0])
		if err != nil {
			t.Fatalf("LoadPack: %v", err)
		}
		bad, good := packs1, packs2
		if !fx.packsOf(t, map[seal.ID]bool{p.Entries[0].Chunk: true})[bad[0]] {
			bad, good = good, bad
		}
		fx.damage(t, bad)
		goodName := fx.r.Layout().Name(repo.KindPack, good[0])
		fx.st.fail = func(op, name string) error {
			if op == "get" && name == goodName {
				return store.ErrNotFound
			}
			return nil
		}
		before := contents(fx.mem)
		_, err = fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
		assertPruneError(t, err, ErrNoGoodCopy)
		fx.onlyMarksAdded(t, before)
		fx.st.fail = nil
	}
	id := fx.backupOf(t, "h1", "h1", mark, a)
	fx.pruneAll(t, func() { fx.restored(t, id, a) })
}

// TestReadsOnlyDuplicates counts the packs a run reads: one for a chunk with two
// copies, and none for the chunks with one.
func TestReadsOnlyDuplicates(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	reads := 0
	fx.st.fail = func(op, name string) error {
		if op == "get" && strings.Contains(name, "/packs/") {
			reads++
		}
		return nil
	}
	fx.three(t)
	fx.run(t, Policy{Last: 3}, mark)
	if reads != 0 {
		t.Fatalf("read %d packs, want none without a second copy", reads)
	}
	small := content(5, 2<<10)
	fx.twoCopies(t, small)
	fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), map[string][]byte{"a": small})
	fx.run(t, Policy{Last: 3}, mark)
	if reads != 1 {
		t.Fatalf("read %d packs, want the one that holds the kept copies", reads)
	}
}

// TestCheckPackStops ends a run while it opens the marked copies of a chunk: by
// a store that fails and by its context. The run changes nothing.
func TestCheckPackStops(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	fx := newFixture(t)
	_, _, good, bad := fx.twoCopies(t, small)
	fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), map[string][]byte{"a": small})
	fx.markPacks(t, t0, append(slices.Clone(good), bad...))
	before := contents(fx.mem)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := Options{Now: func() time.Time { return mark }}

	fx.st.fail = failOn("get", "/packs/")
	_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
	if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "check pack" {
		t.Fatalf("op %q", e.Op)
	}
	fx.st.fail = func(op, name string) error {
		if op == "get" && strings.Contains(name, "/packs/") {
			cancel()
		}
		return nil
	}
	_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrCanceled)
	fx.st.fail = nil
	sameContents(t, before, contents(fx.mem))
}

// TestOnlyCopyDamaged prunes when the only copy of a chunk that a snapshot
// needs is marked as damaged or missing. The mark stays, so the next backup
// stores the chunk again and both snapshots restore.
// lose deletes the packs from the store and returns what they held.
func (fx *fixture) lose(t *testing.T, packs map[seal.ID]bool) map[string][]byte {
	t.Helper()
	held := map[string][]byte{}
	for id := range packs {
		name := fx.r.Layout().Name(repo.KindPack, id)
		data, err := fx.mem.Get(context.Background(), name)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		held[name] = bytes.Clone(data)
		fx.mem.Delete(name)
	}
	return held
}

// lost stores a snapshot of a and then one of b, forgets the first, and loses
// the packs of a. One index is left, which still names them. It returns the
// chunks and the packs of a and the snapshot of b.
func (fx *fixture) lost(t *testing.T) (chunks, packs map[seal.ID]bool, kept seal.ID) {
	t.Helper()
	s1 := fx.backup(t, t0, map[string][]byte{"a": fileA})
	kept = fx.backup(t, t0.Add(time.Hour), map[string][]byte{"b": fileB})
	chunks = fx.chunksOf(t, s1)
	packs = fx.packsOf(t, chunks)
	// This run only merges the indexes. Without its mark the packs are ones
	// that no run has marked yet.
	fx.run(t, Policy{Last: 1}, mark.Add(-time.Hour))
	marks, err := fx.r.ListMarks(context.Background())
	if err != nil {
		t.Fatalf("ListMarks: %v", err)
	}
	for _, id := range marks {
		fx.mem.Delete(fx.r.Layout().Name(repo.KindMark, id))
	}
	fx.lose(t, packs)
	return chunks, packs, kept
}

// TestMissingPackStoredAgain loses a pack that no kept snapshot uses. One prune
// is enough for the next backup to store its chunks again.
func TestMissingPackStoredAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := map[string][]byte{"a": fileA}
	fx := newFixture(t)
	fx.lost(t)
	if _, err := backup.Run(ctx, fx.r, fx.tree(t, "src", a), backup.Options{Host: "h"}); !errors.Is(err, repo.ErrCorrupt) {
		t.Fatalf("backup before the prune: %v, want ErrCorrupt", err)
	}
	fx.run(t, Policy{Last: 1}, mark)
	id := fx.backup(t, mark.Add(time.Hour), a)
	fx.pruneAll(t, func() { fx.restored(t, id, a) })
	fx.verify(t, false)
}

// TestMissingPackOtherLayout has a marked pack that is good as a whole and whose
// trailer does not list one chunk as the index does, as when it came back in its
// other form. No restore can read that chunk, so the run stops. The mark stays, so
// the next backup stores the chunks again.
func TestMissingPackOtherLayout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := map[string][]byte{"a": content(5, 2<<10)}
	for name, change := range map[string]func(*repo.Entry){
		"offset": func(e *repo.Entry) { e.Offset++ },
		"length": func(e *repo.Entry) { e.Length++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newFixture(t)
			index, packs := fx.stopped(t, "h1", a)
			fx.backupOf(t, "h1", "h1", t0, a)
			entries, err := fx.r.ReadIndex(ctx, index)
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			change(&entries[len(entries)-1])
			if _, err = fx.r.WriteIndex(ctx, entries); err != nil {
				t.Fatalf("WriteIndex: %v", err)
			}
			fx.mem.Delete(fx.r.Layout().Name(repo.KindIndex, index))
			fx.markPacks(t, t0, packs)

			_, err = fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			assertPruneError(t, err, ErrNoGoodCopy)
			if got, err := fx.r.Condemned(ctx); err != nil || !got[packs[0]] {
				t.Fatalf("marked packs %v, %v; want %s still marked", got, err, packs[0])
			}
			id := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), a)
			fx.pruneAll(t, func() { fx.restored(t, id, a) })
			fx.verify(t, false)
		})
	}
}

// TestMissingPackDropped loses a pack that no kept snapshot uses, with one index
// and no pack to remove. The entries stay for the grace period and then go, also
// when the run that drops them is interrupted. A dry run says so and changes
// nothing.
func TestMissingPackDropped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newFixture(t)
	chunks, packs, kept := fx.lost(t)
	for _, at := range []time.Time{mark, sweep.Add(-time.Minute)} {
		rep := fx.run(t, Policy{Last: 1}, at)
		if len(rep.Superseded) != 0 || len(rep.Removed) != 0 || len(rep.Missing) != len(packs) || rep.Dropped != 0 ||
			len(fx.packsOf(t, chunks)) != len(packs) {
			t.Fatalf("run within grace %+v", rep)
		}
	}

	before := contents(fx.mem)
	opts := Options{Now: func() time.Time { return sweep }}
	dry := opts
	dry.DryRun = true
	rep, err := fx.pr.Run(ctx, Policy{Last: 1}, dry)
	if err != nil || len(rep.Superseded) != 1 || len(rep.Missing) != len(packs) || rep.Dropped != len(chunks) {
		t.Fatalf("dry run %+v, %v", rep, err)
	}
	sameContents(t, before, contents(fx.mem))

	fx.st.failAt = fx.st.removes + 1
	_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
	if e := assertPruneError(t, err, errDown); e.Op != "remove index" {
		t.Fatalf("op %q", e.Op)
	}
	rep = fx.run(t, Policy{Last: 1}, sweep)
	if len(rep.Superseded) != 1 || rep.Index == (seal.ID{}) {
		t.Fatalf("sweep %+v", rep)
	}
	if left := fx.packsOf(t, chunks); len(left) != 0 {
		t.Fatalf("the index still names %d missing packs", len(left))
	}
	fx.verify(t, false)
	fx.restored(t, kept, map[string][]byte{"b": fileB})
	if rep = fx.run(t, Policy{Last: 1}, sweep.Add(time.Hour)); len(rep.Superseded) != 0 || len(rep.Missing) != 0 {
		t.Fatalf("idle run %+v", rep)
	}
	fx.restored(t, fx.backup(t, sweep.Add(2*time.Hour), map[string][]byte{"a": fileA}), map[string][]byte{"a": fileA})
}

// TestMissingPackPartlyUsed loses a pack of which a kept snapshot uses a part.
// No entry goes while the part has no other pack, and verify names the pack. When
// the next backup has stored the part again, the entries of the missing pack go. The
// run counts them, a dry run too, also when the listing still names the pack.
func TestMissingPackPartlyUsed(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"not listed": false, "listed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testMissingPackPartlyUsed(t, listed)
		})
	}
}

func testMissingPackPartlyUsed(t *testing.T, listed bool) {
	t.Helper()
	fx := newFixture(t)
	both := map[string][]byte{"a": content(4, 1<<10), "b": content(5, 1<<10)}
	b := map[string][]byte{"b": both["b"]}
	unused := fx.chunksOf(t, fx.backup(t, t0, both))
	kept := fx.backup(t, t0.Add(time.Hour), b)
	used := fx.chunksOf(t, kept)
	for c := range used {
		delete(unused, c)
	}
	packs := fx.packsOf(t, used)
	if len(packs) != 1 || len(unused) == 0 {
		t.Fatalf("%d packs, %d unused chunks", len(packs), len(unused))
	}
	// size is what the chunks of the pack that no kept snapshot uses take.
	var size int64
	for id := range packs {
		p, err := fx.r.LoadPack(context.Background(), id)
		if err != nil {
			t.Fatalf("LoadPack: %v", err)
		}
		for _, e := range p.Entries {
			if unused[e.Chunk] {
				size += int64(e.Length)
			}
		}
	}
	dry, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{DryRun: true, Now: func() time.Time { return mark }})
	if err != nil || size == 0 || dry.Partial != 1 || dry.UnusedBytes != size || dry.RemovedBytes != 0 {
		t.Fatalf("dry run with the pack stored %+v, %v; want %d unused bytes", dry, err, size)
	}
	if listed {
		fx.loseListed(t, packs)
	} else {
		fx.lose(t, packs)
	}
	for _, at := range []time.Time{mark, sweep} {
		_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return at }})
		assertPruneError(t, err, ErrNoGoodCopy)
		if left := fx.packsOf(t, unused); !maps.Equal(left, packs) {
			t.Fatalf("the index names %v for unused chunks after the stopped run, want %v", left, packs)
		}
	}
	_, err = restore.Verify(context.Background(), fx.r, restore.VerifyOptions{})
	for id := range packs {
		if err == nil || !strings.Contains(err.Error(), id.String()) {
			t.Fatalf("Verify: %v, want the missing pack %s", err, id)
		}
	}

	// The source still has the data, so the next backup heals the snapshot.
	again := fx.backup(t, sweep.Add(time.Hour), b)
	fx.restored(t, kept, b)
	dry, err = fx.pr.Run(context.Background(), Policy{Last: 2}, Options{DryRun: true, Now: func() time.Time { return sweep.Add(2 * time.Hour) }})
	if err != nil || len(dry.Missing) != 1 || dry.Dropped != len(unused) {
		t.Fatalf("dry run with the pack missing %+v, %v; want %d entries dropped", dry, err, len(unused))
	}
	rep := fx.run(t, Policy{Last: 2}, sweep.Add(2*time.Hour))
	if len(rep.Missing) != 1 || rep.Dropped != len(unused) || rep.Partial != 0 || rep.UnusedBytes != 0 || rep.RemovedBytes != 0 {
		t.Fatalf("run with the pack missing %+v, want %d entries dropped and no bytes counted", rep, len(unused))
	}
	if left := fx.packsOf(t, unused); len(left) != 0 {
		t.Fatalf("the index names %d missing packs for unused chunks", len(left))
	}
	fx.st.stale = nil
	fx.restored(t, kept, b)
	fx.restored(t, again, b)
	fx.verify(t, false)
}

// TestMissingPackEveryEntry drops every entry of the only index.
func TestMissingPackEveryEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := map[string][]byte{"a": fileA}
	fx := newFixture(t)
	fx.backup(t, t0, nil)
	index, ids := fx.stopped(t, "h1", a)
	packs := map[seal.ID]bool{}
	for _, id := range ids {
		packs[id] = true
	}
	fx.lose(t, packs)
	fx.run(t, Policy{Last: 1}, mark)
	rep := fx.run(t, Policy{Last: 1}, sweep)
	if !slices.Equal(rep.Superseded, []seal.ID{index}) || rep.Index != (seal.ID{}) {
		t.Fatalf("sweep %+v", rep)
	}
	if left, err := fx.r.ListIndexes(ctx); err != nil || len(left) != 0 {
		t.Fatalf("%d indexes left, %v", len(left), err)
	}
	fx.verify(t, false)
	fx.restored(t, fx.backupOf(t, "h1", "h1", sweep.Add(time.Hour), a), a)
	fx.verify(t, false)
}

// TestPackNotListedYet prunes beside a backup that has written its packs and its
// index but no snapshot, when the listing does not show the packs, and once more
// when the snapshot is there and the packs are not. The second run stops, because
// the snapshot it keeps needs them. No run drops the entries, and the pack loses
// its mark once it is listed.
func TestPackNotListedYet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := map[string][]byte{"a": fileA}
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"b": fileB})
	// hidden runs a prune that does not see the packs of a and returns its error.
	var packs map[seal.ID]bool
	hidden := func(at time.Time) error {
		held := fx.lose(t, packs)
		_, runErr := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return at }})
		for name, data := range held {
			if err := fx.mem.Put(ctx, name, data); err != nil {
				t.Fatalf("Put: %v", err)
			}
		}
		return runErr
	}
	fx.hook.on = "/snapshots/"
	fx.hook.before = func() {
		chunks := map[seal.ID]bool{}
		ids, err := fx.r.ListIndexes(ctx)
		if err != nil {
			t.Fatalf("ListIndexes: %v", err)
		}
		for _, id := range ids {
			entries, err := fx.r.ReadIndex(ctx, id)
			if err != nil {
				t.Fatalf("ReadIndex: %v", err)
			}
			for _, e := range entries {
				chunks[e.Chunk] = true
			}
		}
		old, err := fx.r.ListSnapshots(ctx)
		if err != nil || len(old) != 1 {
			t.Fatalf("%d snapshots, %v", len(old), err)
		}
		for c := range fx.chunksOf(t, old[0]) {
			delete(chunks, c)
		}
		packs = fx.packsOf(t, chunks)
		if err := hidden(mark); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	id := fx.backup(t, mark, a)
	if len(packs) == 0 {
		t.Fatal("no pack was hidden")
	}
	fx.restored(t, id, a)
	assertPruneError(t, hidden(sweep), ErrNoGoodCopy)
	fx.restored(t, id, a)
	fx.run(t, Policy{Last: 1}, sweep.Add(time.Hour))
	if got, err := fx.r.Condemned(ctx); err != nil || slices.ContainsFunc(slices.Collect(maps.Keys(packs)), func(p seal.ID) bool { return got[p] }) {
		t.Fatalf("marked packs %v, %v; want none of the backup's", got, err)
	}
	fx.pruneAll(t, func() { fx.restored(t, id, a) })
	fx.verify(t, false)
}

// TestGoodCopyNotListedDuringBackup prunes while a backup has written the good
// copy of a chunk and its index but not its snapshot, and the store neither lists
// nor returns the pack yet. The other copy is damaged. The index has to keep both
// until the pack can be read, because the snapshot stored next needs it.
func TestGoodCopyNotListedDuringBackup(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		other := fx.backup(t, t0, map[string][]byte{"c": fileC})
		old, bad := fx.stopped(t, "h1", a)
		fx.damage(t, bad)
		// The mark makes the backup store the chunks again.
		fx.markPacks(t, t0, bad)
		fx.hook.on = "/snapshots/"
		fx.hook.before = func() {
			good := map[seal.ID]bool{}
			ids, err := fx.r.ListPacks(context.Background())
			if err != nil {
				t.Fatalf("ListPacks: %v", err)
			}
			kept := fx.packsOf(t, fx.chunksOf(t, other))
			for _, id := range ids {
				if id != bad[0] && !kept[id] {
					good[id] = true
				}
			}
			if len(good) != 1 {
				t.Fatalf("%d packs written by the backup, want 1", len(good))
			}
			held := fx.lose(t, good)
			// The damaged pack is within its grace period in both runs.
			for _, at := range []time.Time{t0.Add(time.Hour), t0.Add(2 * time.Hour)} {
				fx.run(t, Policy{Last: 1}, at)
			}
			for name, data := range held {
				if err := fx.mem.Put(context.Background(), name, data); err != nil {
					t.Fatalf("Put: %v", err)
				}
			}
		}
		res, err := backup.Run(context.Background(), fx.r, fx.tree(t, "h1", a),
			backup.Options{Host: "h1", Now: func() time.Time { return t0.Add(3 * time.Hour) }})
		if err != nil {
			t.Fatalf("backup.Run: %v", err)
		}
		fx.restored(t, res.Snapshot, a)
		fx.pruneAll(t, func() { fx.restored(t, res.Snapshot, a) })
		fx.verify(t, false)
		if ids, err := fx.r.ListIndexes(context.Background()); err != nil || len(ids) != 1 {
			t.Fatalf("%d indexes left, %v; want 1", len(ids), err)
		}
		return []bool{less(old, res.Index)}
	})
}

// TestGoodCopyOfUsedChunkNotListed prunes while the store does not show the sound
// copy of a chunk that a kept snapshot uses. The copy it shows opens, but its pack
// has a damaged chunk, so the index has to name both until the sound one is back.
func TestGoodCopyOfUsedChunkNotListed(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	bothOrders(t, 1, func() []bool {
		fx := newFixture(t)
		ix1, ix2, good, bad := fx.twoCopies(t, small)
		id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
		fx.damageLast(t, bad[0], fx.chunksOf(t, id))
		held := fx.lose(t, map[seal.ID]bool{good[0]: true})
		for _, at := range []time.Time{mark, mark.Add(time.Hour)} {
			if rep := fx.run(t, Policy{Last: 1}, at); !slices.Equal(rep.Missing, good) {
				t.Fatalf("missing %v, want %v", rep.Missing, good)
			}
			fx.restored(t, id, a)
		}
		for name, data := range held {
			if err := fx.mem.Put(context.Background(), name, data); err != nil {
				t.Fatalf("Put: %v", err)
			}
		}
		fx.pruneAll(t, func() { fx.restored(t, id, a) })
		if got := fx.packsOf(t, fx.chunksOf(t, id)); len(got) != 1 || !got[good[0]] {
			t.Fatalf("the index names packs %v, want only the sound one %s", got, good[0])
		}
		again := fx.backupOf(t, "h1", "h1", mark.Add(9*DefaultGrace), a)
		fx.restored(t, again, a)
		fx.verify(t, false)
		return []bool{less(ix1, ix2)}
	})
}

// TestGoodCopyNeverListed is TestGoodCopyNotListedDuringBackup with a backup that
// never finishes and a pack that never comes. The missing copy goes when it has
// been marked for the grace period, so prune does not keep it for ever.
func TestGoodCopyNeverListed(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	fx := newFixture(t)
	fx.backup(t, t0, map[string][]byte{"c": fileC})
	_, _, bad, gone := fx.twoCopies(t, small)
	fx.damage(t, bad)
	fx.lose(t, map[seal.ID]bool{gone[0]: true})
	fx.run(t, Policy{Last: 1}, mark)
	fx.run(t, Policy{Last: 1}, mark.Add(time.Hour))
	if ids, err := fx.r.ListIndexes(context.Background()); err != nil || len(ids) != 2 {
		t.Fatalf("%d indexes within grace, %v; want one for each copy", len(ids), err)
	}
	fx.pruneAll(t, func() {})
	fx.verify(t, false)
	if ids, err := fx.r.ListIndexes(context.Background()); err != nil || len(ids) != 1 {
		t.Fatalf("%d indexes left, %v; want 1", len(ids), err)
	}
}

// TestEveryCopyMissing loses both packs of a chunk that a snapshot needs, and the
// only pack of another. Prune reports the error and changes no index, but it marks
// the missing packs, so the next backup stores the chunks again and the older
// snapshot restores.
func TestEveryCopyMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small, "d": fileA}
	fx := newFixture(t)
	ix1, ix2, packs1, packs2 := fx.twoCopies(t, small)
	id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
	missing := fx.packsOf(t, fx.chunksOf(t, id))
	missing[packs1[0]], missing[packs2[0]] = true, true
	if len(missing) < 3 {
		t.Fatalf("%d packs, want one with a single copy too", len(missing))
	}
	fx.lose(t, missing)
	before := contents(fx.mem)
	opts := Options{Now: func() time.Time { return mark }, DryRun: true}
	_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrNoGoodCopy)
	sameContents(t, before, contents(fx.mem))

	opts.DryRun = false
	fx.st.fail = failOn("put", "/marks/")
	_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrRepository, errDown)
	fx.st.fail = nil
	sameContents(t, before, contents(fx.mem))

	// The second run finds the packs marked and writes no other mark.
	for range 2 {
		_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
		assertPruneError(t, err, ErrNoGoodCopy)
		if marks, err := fx.r.ListMarks(ctx); err != nil || len(marks) != 1 {
			t.Fatalf("%d marks, %v; want 1", len(marks), err)
		}
		if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, missing) {
			t.Fatalf("marked packs %v, %v; want the missing ones %v", got, err, missing)
		}
		ids, err := fx.r.ListIndexes(ctx)
		if err != nil || !slices.Contains(ids, ix1) || !slices.Contains(ids, ix2) {
			t.Fatalf("indexes %v, %v; want %s and %s kept", ids, err, ix1, ix2)
		}
		opts.Now = func() time.Time { return mark.Add(time.Minute) }
	}

	again := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), a)
	fx.restored(t, id, a)
	for i := range 4 {
		fx.run(t, Policy{Last: 2}, sweep.Add(time.Duration(i)*2*DefaultGrace))
		fx.restored(t, id, a)
		fx.restored(t, again, a)
	}
	fx.verify(t, false)
}

// TestMarksOnlyMissing stops a run at a chunk without a good copy, while the
// listing leaves out a pack that the store still returns. That pack is not
// missing and gets no mark.
// TestOnlyPackMissing loses the only pack of a chunk that the newest snapshot
// needs. The policy keeps that snapshot alone, but the older one is the only one
// that restores, so prune stops, names the pack, marks it and removes nothing. The
// next backup stores the chunk again, and the prune after it forgets the others.
func TestOnlyPackMissing(t *testing.T) {
	t.Parallel()
	for name, indexes := range map[string]int{"one index": 1, "several indexes": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			a, b := map[string][]byte{"a": content(4, 1<<10)}, map[string][]byte{"b": content(5, 1<<10)}
			fx := newFixture(t)
			older := fx.backup(t, t0, a)
			newest := fx.backup(t, t0.Add(time.Hour), b)
			if indexes == 1 {
				fx.run(t, Policy{Last: 2}, t0.Add(2*time.Hour))
			}
			if ids, err := fx.r.ListIndexes(ctx); err != nil || len(ids) != indexes {
				t.Fatalf("%d indexes, %v; want %d", len(ids), err, indexes)
			}
			missing := fx.packsOf(t, fx.chunksOf(t, newest))
			fx.lose(t, missing)
			before := contents(fx.mem)

			opts := Options{Now: func() time.Time { return mark }, DryRun: true}
			_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
			assertPruneError(t, err, ErrNoGoodCopy)
			sameContents(t, before, contents(fx.mem))
			opts.DryRun = false
			fx.st.fail = failOn("exists", "/packs/")
			_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
			assertPruneError(t, err, ErrRepository, errDown)
			fx.st.fail = nil
			sameContents(t, before, contents(fx.mem))

			// The mark is older than the grace period in the second run.
			for _, at := range []time.Time{mark, sweep.Add(time.Hour)} {
				opts.Now = func() time.Time { return at }
				_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
				e := assertPruneError(t, err, ErrNoGoodCopy)
				for id := range missing {
					if !strings.Contains(e.Object, id.String()) {
						t.Fatalf("error %v does not name the pack %s", e, id)
					}
				}
				after := contents(fx.mem)
				for name, data := range before {
					if after[name] != data {
						t.Fatalf("the stopped run removed or changed %s", name)
					}
				}
				if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, missing) {
					t.Fatalf("marked packs %v, %v; want the missing ones %v", got, err, missing)
				}
				fx.restored(t, older, a)
			}

			again := fx.backup(t, sweep.Add(2*time.Hour), b)
			rep := fx.run(t, Policy{Last: 1}, sweep.Add(3*time.Hour))
			if len(rep.Forgotten) != 2 {
				t.Fatalf("forgotten %v, want both older snapshots", rep.Forgotten)
			}
			fx.restored(t, again, b)
			fx.pruneAll(t, func() { fx.restored(t, again, b) })
			fx.verify(t, false)
		})
	}
}

// TestPackLeftOutOfListing prunes when the listing leaves out the packs of the
// indexes and the store still holds them: the only pack of the kept snapshot, or
// one of two that hold its chunk. The run takes none of them as missing or
// marks it, and the next backup uses the stored chunks.
func TestPackLeftOutOfListing(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	b := map[string][]byte{"b": small}
	for name, duplicate := range map[string]bool{"only pack": false, "one of two packs": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fx := newFixture(t)
			old := fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"a": content(4, 1<<10)})
			var hidden []seal.ID
			if duplicate {
				_, _, _, hidden = fx.twoCopies(t, small)
			}
			newest := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), b)
			if !duplicate {
				hidden = slices.Collect(maps.Keys(fx.packsOf(t, fx.chunksOf(t, newest))))
			}
			fx.st.hide = map[string]bool{}
			for _, id := range hidden {
				fx.st.hide[fx.r.Layout().Name(repo.KindPack, id)] = true
			}
			for _, dry := range []bool{true, false} {
				rep, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{DryRun: dry, Now: func() time.Time { return mark }})
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if !slices.Equal(rep.Forgotten, []seal.ID{old}) || len(rep.Missing) != 0 {
					t.Fatalf("dry run %t: forgotten %v, missing %v; want only %s and none", dry, rep.Forgotten, rep.Missing, old)
				}
			}
			if got, err := fx.r.Condemned(ctx); err != nil || slices.ContainsFunc(hidden, func(id seal.ID) bool { return got[id] }) {
				t.Fatalf("marked packs %v, %v; want none of %v", got, err, hidden)
			}
			fx.restored(t, newest, b)
			fx.st.hide = nil
			before, err := fx.r.ListPacks(ctx)
			if err != nil {
				t.Fatalf("ListPacks: %v", err)
			}
			again := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), b)
			if after, err := fx.r.ListPacks(ctx); err != nil || len(after) != len(before) {
				t.Fatalf("%d packs after the next backup, %v; want %d", len(after), err, len(before))
			}
			fx.restored(t, again, b)
		})
	}
}

// loseListed removes packs from the store, whose listing still names them.
func (fx *fixture) loseListed(t *testing.T, packs map[seal.ID]bool) {
	t.Helper()
	for name := range fx.lose(t, packs) {
		fx.st.stale = append(fx.st.stale, name)
	}
}

// TestOnlyPackListedNotStored prunes with the only packs of the newest snapshot
// still listed and gone from the store. The run stops, a dry run too, and the
// older snapshot, its index and its packs stay. The next backup stores the chunks
// again.
func TestOnlyPackListedNotStored(t *testing.T) {
	t.Parallel()
	for name, indexes := range map[string]int{"one index": 1, "several indexes": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			a, b := map[string][]byte{"a": content(4, 1<<10)}, map[string][]byte{"b": content(5, 1<<10)}
			fx := newFixture(t)
			older := fx.backup(t, t0, a)
			newest := fx.backup(t, t0.Add(time.Hour), b)
			if indexes == 1 {
				fx.run(t, Policy{Last: 2}, t0.Add(2*time.Hour))
			}
			if ids, err := fx.r.ListIndexes(ctx); err != nil || len(ids) != indexes {
				t.Fatalf("%d indexes, %v; want %d", len(ids), err, indexes)
			}
			gone := fx.packsOf(t, fx.chunksOf(t, newest))
			fx.loseListed(t, gone)
			before := contents(fx.mem)

			opts := Options{Now: func() time.Time { return mark }, DryRun: true}
			_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
			assertPruneError(t, err, ErrNoGoodCopy)
			sameContents(t, before, contents(fx.mem))

			// The mark is older than the grace period in the second run.
			opts.DryRun = false
			for _, at := range []time.Time{mark, sweep.Add(time.Hour)} {
				opts.Now = func() time.Time { return at }
				_, err = fx.pr.Run(ctx, Policy{Last: 1}, opts)
				e := assertPruneError(t, err, ErrNoGoodCopy)
				for id := range gone {
					if !strings.Contains(e.Object, id.String()) {
						t.Fatalf("error %v does not name the pack %s", e, id)
					}
				}
				after := contents(fx.mem)
				for name, data := range before {
					if after[name] != data {
						t.Fatalf("the stopped run removed or changed %s", name)
					}
				}
				if got, err := fx.r.Condemned(ctx); err != nil || !maps.Equal(got, gone) {
					t.Fatalf("marked packs %v, %v; want %v", got, err, gone)
				}
				fx.restored(t, older, a)
			}

			again := fx.backup(t, sweep.Add(2*time.Hour), b)
			if rep := fx.run(t, Policy{Last: 1}, sweep.Add(3*time.Hour)); len(rep.Forgotten) != 2 {
				t.Fatalf("forgotten %v, want both older snapshots", rep.Forgotten)
			}
			fx.restored(t, again, b)
		})
	}
}

// TestPackGoneWhenRead has the store say that it holds a pack and not find it when
// the run reads it. The pack has the only copy of a chunk that the kept snapshot
// uses, and the run reads it for another reason: a second copy of another chunk, or
// an earlier mark. The run stops before it writes an index or removes anything, and
// the next backup stores the chunk again.
func TestPackGoneWhenRead(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	files := map[string][]byte{"a": small, "b": content(6, 1<<10)}
	older := map[string][]byte{"c": fileC}
	for name, prepare := range map[string]func(*testing.T, *fixture) seal.ID{
		"second copy": func(t *testing.T, fx *fixture) seal.ID {
			_, _, other, gone := fx.twoCopies(t, small)
			// Prune tries a copy that a mark names last.
			fx.markPacks(t, t0, other)
			fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), files)
			return gone[0]
		},
		"earlier mark": func(t *testing.T, fx *fixture) seal.ID {
			id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), files)
			fx.run(t, Policy{Last: 2}, t0.Add(2*time.Hour))
			var gone []seal.ID
			for p := range fx.packsOf(t, fx.chunksOf(t, id)) {
				gone = append(gone, p)
			}
			fx.markPacks(t, t0, gone)
			return gone[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fx := newFixture(t)
			old := fx.backupOf(t, "h1", "h1", t0, older)
			gone := prepare(t, fx)
			goneName := fx.r.Layout().Name(repo.KindPack, gone)
			before := contents(fx.mem)
			fx.st.fail = func(op, name string) error {
				if op == "get" && name == goneName {
					return store.ErrNotFound
				}
				return nil
			}
			_, err := fx.pr.Run(ctx, Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
			if e := assertPruneError(t, err, ErrNoGoodCopy); !strings.Contains(e.Object, goneName) {
				t.Fatalf("error %v does not name the pack %s", e, goneName)
			}
			fx.onlyMarksAdded(t, before)
			if got, err := fx.r.Condemned(ctx); err != nil || !got[gone] {
				t.Fatalf("marked packs %v, %v; want %s", got, err, gone)
			}
			fx.restored(t, old, older)

			fx.st.fail = nil
			fx.mem.Delete(goneName)
			again := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), files)
			fx.run(t, Policy{Last: 1}, mark.Add(2*time.Hour))
			fx.restored(t, again, files)
		})
	}
}

// TestUnneededPackGoneWhenRead is the same with no chunk of the kept snapshot in
// that pack alone. The run goes on, reports the pack as missing and marks it.
func TestUnneededPackGoneWhenRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small}
	fx := newFixture(t)
	old := fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"c": fileC})
	_, _, other, gone := fx.twoCopies(t, small)
	fx.markPacks(t, t0, other)
	id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
	goneName := fx.r.Layout().Name(repo.KindPack, gone[0])
	fx.st.fail = func(op, name string) error {
		if op == "get" && name == goneName {
			return store.ErrNotFound
		}
		return nil
	}
	rep := fx.run(t, Policy{Last: 1}, mark)
	if !slices.Equal(rep.Forgotten, []seal.ID{old}) || !slices.Equal(rep.Missing, gone) || rep.UnusedBytes != 0 {
		t.Fatalf("report %+v; want %s forgotten and %s missing", rep, old, gone[0])
	}
	if got, err := fx.r.Condemned(ctx); err != nil || !got[gone[0]] {
		t.Fatalf("marked packs %v, %v; want %s", got, err, gone[0])
	}
	fx.st.fail = nil
	fx.mem.Delete(goneName)
	fx.restored(t, id, a)
	b := map[string][]byte{"b": content(6, 1<<10)}
	fx.restored(t, fx.backupOf(t, "h2", "h2", mark.Add(time.Hour), b), b)
}

// TestPackListedNotChecked stops a run before it changes anything when the store
// cannot say whether it holds a listed pack.
func TestPackListedNotChecked(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	fx.three(t)
	before := contents(fx.mem)
	fx.st.fail = failOn("exists", "/packs/")
	for _, dry := range []bool{true, false} {
		_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{DryRun: dry, Now: func() time.Time { return mark }})
		if e := assertPruneError(t, err, ErrRepository, errDown); e.Op != "check pack" {
			t.Fatalf("op %q", e.Op)
		}
		sameContents(t, before, contents(fx.mem))
	}
}

// TestSecondCopyListedNotStored prunes with one of two copies of a chunk listed
// and gone. The other copy lets the run go on. It asks for a pack once, reports
// the missing one and marks it.
func TestSecondCopyListedNotStored(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]bool{"first copy": true, "second copy": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			small := content(5, 2<<10)
			a := map[string][]byte{"a": small}
			fx := newFixture(t)
			older := fx.backupOf(t, "h1", "h1", t0, map[string][]byte{"c": fileC})
			_, _, packs1, packs2 := fx.twoCopies(t, small)
			newest := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
			gone := packs2[0]
			if fx.packsOf(t, fx.chunksOf(t, newest))[packs1[0]] == first {
				gone = packs1[0]
			}
			fx.loseListed(t, map[seal.ID]bool{gone: true})
			asked := map[string]int{}
			fx.st.fail = func(op, name string) error {
				if op == "exists" {
					asked[name]++
				}
				return nil
			}
			opts := Options{Now: func() time.Time { return mark }, DryRun: true}
			for _, dry := range []bool{true, false} {
				clear(asked)
				opts.DryRun = dry
				rep, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
				if err != nil || !slices.Equal(rep.Forgotten, []seal.ID{older}) {
					t.Fatalf("run %+v, %v; want %s forgotten", rep, err, older)
				}
				if !slices.Equal(rep.Missing, []seal.ID{gone}) {
					t.Fatalf("missing %v, want %s", rep.Missing, gone)
				}
				for name, n := range asked {
					if n != 1 {
						t.Fatalf("asked %d times for %s", n, name)
					}
				}
			}
			if got, err := fx.r.Condemned(ctx); err != nil || !got[gone] {
				t.Fatalf("marked packs %v, %v; want %s", got, err, gone)
			}
			fx.restored(t, newest, a)
			// Only the second pack holds b. A backup stores it again when that pack
			// is gone.
			b := map[string][]byte{"b": content(6, 1<<10)}
			fx.restored(t, fx.backupOf(t, "h2", "h2", mark.Add(time.Hour), b), b)
			fx.pruneAll(t, func() { fx.restored(t, newest, a) })
		})
	}
}

// TestUnusedPackListedNotStored prunes with a pack listed and gone that no kept
// snapshot uses. The run reports it as missing, not as a pack it keeps, and a run
// after the grace period clears it away and counts its index entries, as a dry run
// does.
func TestUnusedPackListedNotStored(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	id := fx.backup(t, t0, map[string][]byte{"c": fileC})
	index, packs := fx.stopped(t, "h1", map[string][]byte{"a": content(5, 2<<10)})
	entries, err := fx.r.ReadIndex(context.Background(), index)
	if err != nil || len(entries) == 0 {
		t.Fatalf("ReadIndex: %d entries, %v", len(entries), err)
	}
	fx.loseListed(t, map[seal.ID]bool{packs[0]: true})
	rep := fx.run(t, Policy{Last: 1}, mark)
	if !slices.Equal(rep.Missing, packs) || rep.Marked != 0 || len(rep.Removed) != 0 || rep.Dropped != 0 {
		t.Fatalf("missing %v, %d marked, removed %v, %d dropped; want only %v missing", rep.Missing, rep.Marked, rep.Removed, rep.Dropped, packs)
	}
	if got, err := fx.r.Condemned(context.Background()); err != nil || !maps.Equal(got, map[seal.ID]bool{packs[0]: true}) {
		t.Fatalf("marked packs %v, %v; want %v", got, err, packs)
	}
	for _, dry := range []bool{true, false} {
		rep, err = fx.pr.Run(context.Background(), Policy{Last: 1}, Options{DryRun: dry, Now: func() time.Time { return mark.Add(2 * DefaultGrace) }})
		if err != nil {
			t.Fatalf("Run with dry run %t: %v", dry, err)
		}
		if !slices.Equal(rep.Missing, packs) || !slices.Equal(rep.Removed, packs) || rep.RemovedBytes != 0 {
			t.Fatalf("missing %v, removed %v with %d bytes; want %v with none", rep.Missing, rep.Removed, rep.RemovedBytes, packs)
		}
		if rep.Dropped != len(entries) {
			t.Fatalf("%d entries dropped with dry run %t, want %d", rep.Dropped, dry, len(entries))
		}
	}
	fx.st.stale = nil
	fx.restored(t, id, map[string][]byte{"c": fileC})
	fx.verify(t, false)
}

// TestUnusedPackDeniedButReadable prunes with an old pack that no kept snapshot uses
// and that the listing shows and a read finds, while the store answers that it does
// not hold it. The report has the pack as missing and so counts no bytes for it.
func TestUnusedPackDeniedButReadable(t *testing.T) {
	t.Parallel()
	fx := newFixture(t)
	id := fx.backup(t, t0, map[string][]byte{"c": fileC})
	index, packs := fx.stopped(t, "h1", map[string][]byte{"a": content(5, 2<<10)})
	entries, err := fx.r.ReadIndex(context.Background(), index)
	if err != nil || len(entries) == 0 {
		t.Fatalf("ReadIndex: %d entries, %v", len(entries), err)
	}
	fx.run(t, Policy{Last: 1}, mark)
	fx.st.deny = map[string]bool{fx.r.Layout().Name(repo.KindPack, packs[0]): true}
	for _, dry := range []bool{true, false} {
		rep, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{DryRun: dry, Now: func() time.Time { return sweep }})
		if err != nil {
			t.Fatalf("Run with dry run %t: %v", dry, err)
		}
		if !slices.Equal(rep.Missing, packs) || !slices.Equal(rep.Removed, packs) || rep.Dropped != len(entries) {
			t.Fatalf("dry run %t: missing %v, removed %v, %d dropped; want %v and %d", dry, rep.Missing, rep.Removed, rep.Dropped, packs, len(entries))
		}
		if rep.RemovedBytes != 0 {
			t.Fatalf("dry run %t: %d bytes removed for a missing pack, want none", dry, rep.RemovedBytes)
		}
	}
	fx.st.deny = nil
	fx.restored(t, id, map[string][]byte{"c": fileC})
	fx.verify(t, false)
}

func TestMarksOnlyMissing(t *testing.T) {
	t.Parallel()
	small := content(5, 2<<10)
	a := map[string][]byte{"a": small, "d": fileA}
	fx := newFixture(t)
	_, _, packs1, packs2 := fx.twoCopies(t, small)
	id := fx.backupOf(t, "h1", "h1", t0.Add(time.Hour), a)
	gone := map[seal.ID]bool{packs1[0]: true, packs2[0]: true}
	fx.lose(t, gone)
	fx.st.hide = map[string]bool{}
	for p := range fx.packsOf(t, fx.chunksOf(t, id)) {
		if !gone[p] {
			fx.st.hide[fx.r.Layout().Name(repo.KindPack, p)] = true
		}
	}
	if len(fx.st.hide) == 0 {
		t.Fatal("no pack was hidden")
	}
	_, err := fx.pr.Run(context.Background(), Policy{Last: 1}, Options{Now: func() time.Time { return mark }})
	assertPruneError(t, err, ErrNoGoodCopy)
	if got, err := fx.r.Condemned(context.Background()); err != nil || !maps.Equal(got, gone) {
		t.Fatalf("marked packs %v, %v; want only the missing ones %v", got, err, gone)
	}
}

func TestOnlyCopyDamaged(t *testing.T) {
	t.Parallel()
	a := map[string][]byte{"a": fileA}
	for name, change := range map[string]func(*testing.T, *fixture, []seal.ID){
		"damaged": func(t *testing.T, fx *fixture, packs []seal.ID) { fx.damage(t, packs) },
		"missing": func(_ *testing.T, fx *fixture, packs []seal.ID) {
			for _, id := range packs {
				fx.mem.Delete(fx.r.Layout().Name(repo.KindPack, id))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixture(t)
			_, packs := fx.stopped(t, "h1", a)
			first := fx.backupOf(t, "h1", "h1", t0, a)
			change(t, fx, packs[:1])
			fx.markPacks(t, t0, packs[:1])
			_, err := fx.pr.Run(context.Background(), Policy{Last: 2}, Options{Now: func() time.Time { return mark }})
			assertPruneError(t, err, ErrNoGoodCopy)
			second := fx.backupOf(t, "h1", "h1", mark.Add(time.Hour), a)
			for i := range 4 {
				fx.restored(t, first, a)
				fx.restored(t, second, a)
				fx.run(t, Policy{Last: 2}, sweep.Add(time.Duration(i)*2*DefaultGrace))
			}
			fx.verify(t, false)
		})
	}
}

// tree replaces the source directory src with one holding files and returns
// its path, which stays the same for every backup of src.
func (fx *fixture) tree(t *testing.T, src string, files map[string][]byte) string {
	t.Helper()
	root := filepath.Join(fx.dir, src)
	if err := os.RemoveAll(root); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	return root
}

// TestInterrupted fails each removal in turn, checks every kept snapshot
// still restores, and checks a rerun completes the prune.
func TestInterrupted(t *testing.T) {
	ctx := context.Background()
	pol := Policy{Last: 2}
	for n := 1; ; n++ {
		fx := newFixture(t)
		_, s2, s3 := fx.three(t)
		fx.st.failAt = n
		failed := false
		for _, at := range []time.Time{mark, sweep} {
			opts := Options{Now: func() time.Time { return at }}
			if _, err := fx.pr.Run(ctx, pol, opts); err != nil {
				failed = true
				e := assertPruneError(t, err, ErrRepository, errDown)
				if !strings.HasPrefix(e.Op, "remove ") || e.Object == "" {
					t.Fatalf("removal %d: %+v", n, e)
				}
				fx.verify(t, true, s2, s3)
				fx.restored(t, s3, map[string][]byte{"b": fileB, "c": fileC})
				if _, err := fx.pr.Run(ctx, pol, opts); err != nil {
					t.Fatalf("rerun after removal %d failed: %v", n, err)
				}
			}
		}
		fx.verify(t, false)
		fx.restored(t, s2, map[string][]byte{"b": fileB})
		if !failed {
			if n < 5 {
				t.Fatalf("only %d removals", n-1)
			}
			return
		}
	}
}

func TestDryRun(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	s1, _, _ := fx.three(t)
	pol := Policy{Last: 2}
	before := contents(fx.mem)
	rep, err := fx.pr.Run(ctx, pol, Options{DryRun: true, Now: func() time.Time { return mark }})
	if err != nil || !rep.DryRun || len(rep.Forgotten) != 1 || rep.Forgotten[0] != s1 || rep.Marked == 0 ||
		len(rep.Superseded) != 3 || !(rep.Index == seal.ID{}) {
		t.Fatalf("dry run %+v, %v", rep, err)
	}
	sameContents(t, before, contents(fx.mem))

	fx.run(t, pol, mark)
	removes := fx.st.removes
	before = contents(fx.mem)
	rep, err = fx.pr.Run(ctx, pol, Options{DryRun: true, Now: func() time.Time { return sweep }})
	if err != nil || len(rep.Removed) == 0 || rep.RemovedBytes < int64(len(fileA)) || len(rep.Superseded) != 1 {
		t.Fatalf("dry sweep %+v, %v", rep, err)
	}
	sameContents(t, before, contents(fx.mem))
	if fx.st.removes != removes {
		t.Fatalf("the dry run removed %d objects", fx.st.removes-removes)
	}
	real := fx.run(t, pol, sweep)
	if len(real.Removed) != len(rep.Removed) || real.RemovedBytes != rep.RemovedBytes {
		t.Fatalf("sweep %+v, dry run said %+v", real, rep)
	}
}

func TestKeepsNothing(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	opts := Options{Now: func() time.Time { return mark }}
	// An empty repository keeps nothing whatever the policy.
	_, err := fx.pr.Run(ctx, Policy{Last: 1}, opts)
	assertPruneError(t, err, ErrKeepsNothing)
	fx.three(t)
	before := contents(fx.mem)
	for _, pol := range []Policy{{}, {Within: time.Minute}} {
		_, err := fx.pr.Run(ctx, pol, opts)
		assertPruneError(t, err, ErrKeepsNothing)
	}
	sameContents(t, before, contents(fx.mem))
	if fx.st.removes != 0 {
		t.Fatalf("%d removals", fx.st.removes)
	}
}

// TestKeepsNothingOfAGroup refuses a policy that keeps another group's
// snapshots but none of one group's.
func TestKeepsNothingOfAGroup(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	fx.backupOf(t, "h", "old", t0, map[string][]byte{"a": fileA})
	fx.backupOf(t, "h", "new", mark.Add(-time.Second), map[string][]byte{"b": fileB})
	before := contents(fx.mem)
	_, err := fx.pr.Run(ctx, Policy{Within: time.Minute}, Options{Now: func() time.Time { return mark }})
	if e := assertPruneError(t, err, ErrKeepsNothing); e.Object != "h:"+filepath.Join(fx.dir, "old") {
		t.Fatalf("refused group %q", e.Object)
	}
	sameContents(t, before, contents(fx.mem))
	if fx.st.removes != 0 {
		t.Fatalf("%d removals", fx.st.removes)
	}
}

// TestGroups applies the shipped example configuration's policy to three
// sources backed up in the same periods: each source keeps its own newest
// snapshot, where one policy over the whole repository would keep only the
// newest of all three.
func TestGroups(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	pol := Policy{Daily: 7, Weekly: 4, Monthly: 12}
	srcs := []string{"etc", "home", "srv"}
	var want []Group
	for i, src := range srcs {
		at := t0.Add(time.Duration(i) * time.Minute)
		older := fx.backupOf(t, "h", src, at, map[string][]byte{"a": fileA})
		newest := fx.backupOf(t, "h", src, at.Add(time.Hour), map[string][]byte{"b": fileB})
		want = append(want, Group{Host: "h", Root: filepath.Join(fx.dir, src), Kept: []seal.ID{newest}, Forgotten: []seal.ID{older}})
	}
	check := func(rep *Report) {
		t.Helper()
		if len(rep.Groups) != len(want) || len(rep.Kept) != len(srcs) || len(rep.Forgotten) != len(srcs) {
			t.Fatalf("groups %+v, kept %d, forgot %d", rep.Groups, len(rep.Kept), len(rep.Forgotten))
		}
		for i, g := range rep.Groups {
			if g.Host != want[i].Host || g.Root != want[i].Root || !slices.Equal(g.Kept, want[i].Kept) ||
				!slices.Equal(g.Forgotten, want[i].Forgotten) {
				t.Fatalf("group %d = %+v, want %+v", i, g, want[i])
			}
		}
	}
	before := contents(fx.mem)
	dry, err := fx.pr.Run(ctx, pol, Options{DryRun: true, Now: func() time.Time { return mark }})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	check(dry)
	sameContents(t, before, contents(fx.mem))
	if fx.st.removes != 0 {
		t.Fatalf("the dry run removed %d objects", fx.st.removes)
	}
	check(fx.run(t, pol, mark))
	for _, g := range want {
		fx.restored(t, g.Kept[0], map[string][]byte{"b": fileB})
	}
}

// TestHostsAreGroups keeps the same directory of two hosts apart.
func TestHostsAreGroups(t *testing.T) {
	fx := newFixture(t)
	a1 := fx.backupOf(t, "a", "src", t0, map[string][]byte{"a": fileA})
	a2 := fx.backupOf(t, "a", "src", t0.Add(time.Hour), map[string][]byte{"a": fileA})
	b1 := fx.backupOf(t, "b", "src", t0.Add(2*time.Hour), map[string][]byte{"b": fileB})
	rep := fx.run(t, Policy{Last: 1}, mark)
	root := filepath.Join(fx.dir, "src")
	if len(rep.Groups) != 2 ||
		rep.Groups[0].Host != "a" || rep.Groups[0].Root != root || !slices.Equal(rep.Groups[0].Kept, []seal.ID{a2}) ||
		!slices.Equal(rep.Groups[0].Forgotten, []seal.ID{a1}) ||
		rep.Groups[1].Host != "b" || rep.Groups[1].Root != root || !slices.Equal(rep.Groups[1].Kept, []seal.ID{b1}) ||
		len(rep.Groups[1].Forgotten) != 0 {
		t.Fatalf("groups %+v", rep.Groups)
	}
}
