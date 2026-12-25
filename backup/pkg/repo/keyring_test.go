package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/backup/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/backup/pkg/seal"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// racyStore mimics store.SDK: Put checks Exists and then writes
// unconditionally, so a Put never refuses a name another writer took. It
// also holds the first hold key generation writes at a gate until all of
// them arrive, so their writers have all read the same generation first.
type racyStore struct {
	*store.Memory
	mu   sync.Mutex
	hold int
	gate chan struct{}
}

func newRacyStore(m *store.Memory, hold int) *racyStore {
	return &racyStore{Memory: m, hold: hold, gate: make(chan struct{})}
}

func (s *racyStore) Put(ctx context.Context, name string, data []byte) error {
	if strings.Contains(name, "/"+keyringDir) {
		s.mu.Lock()
		held := s.hold > 0
		if held {
			s.hold--
			if s.hold == 0 {
				close(s.gate)
			}
		}
		s.mu.Unlock()
		if held {
			select {
			case <-s.gate:
			case <-time.After(10 * time.Second):
				return errors.New("racy store: gate timeout")
			}
		}
	}
	ok, err := s.Exists(ctx, name)
	if err != nil {
		return err
	}
	if ok {
		s.Replace(name, data)
		return nil
	}
	return s.Memory.Put(ctx, name, data)
}

// openRacy opens n handles with pass on a racy store over m that gates the
// next n key generation writes.
func openRacy(t *testing.T, m *store.Memory, n int, pass ...string) []*Repository {
	t.Helper()
	st := newRacyStore(m, n)
	hs := make([]*Repository, n)
	for i := range hs {
		h, err := Open(context.Background(), st, testPrefix, passphrase(t, pass[i]))
		if err != nil {
			t.Fatalf("Open %d: %v", i, err)
		}
		t.Cleanup(func() { _ = h.Close() })
		hs[i] = h
	}
	return hs
}

// race runs fns concurrently and returns their errors.
func race(fns ...func() error) []error {
	errs := make([]error, len(fns))
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = fn()
		}()
	}
	wg.Wait()
	return errs
}

func mustOpen(t *testing.T, st store.Store, pass string) {
	t.Helper()
	o, err := Open(context.Background(), st, testPrefix, passphrase(t, pass))
	if err != nil {
		t.Fatalf("Open %q: %v", pass, err)
	}
	_ = o.Close()
}

func TestKeyChangeRaceKeepsRemoval(t *testing.T) {
	ctx := context.Background()
	r, st := newRepo(t)
	a, err := r.AddKey(ctx, passphrase(t, "key a"))
	if err != nil {
		t.Fatalf("AddKey a: %v", err)
	}
	hs := openRacy(t, st, 2, "correct horse", "correct horse")
	errs := race(
		func() error { return hs[0].RemoveKey(ctx, a) },
		func() error { _, err := hs[1].AddKey(ctx, passphrase(t, "key c")); return err },
	)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("change %d: %v", i, err)
		}
	}
	_, err = Open(ctx, st, testPrefix, passphrase(t, "key a"))
	assertRepoError(t, err, ErrNoKey, ErrKeyRemoved)
	mustOpen(t, st, "correct horse")
	mustOpen(t, st, "key c")
}

func TestKeyChangeRacePasswd(t *testing.T) {
	ctx := context.Background()
	_, st := newRepo(t)
	hs := openRacy(t, st, 2, "correct horse", "correct horse")
	errs := race(
		func() error { _, err := hs[0].ChangeKey(ctx, passphrase(t, "new one")); return err },
		func() error { _, err := hs[1].ChangeKey(ctx, passphrase(t, "new two")); return err },
	)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("ChangeKey %d: %v", i, err)
		}
	}
	_, err := Open(ctx, st, testPrefix, passphrase(t, "correct horse"))
	assertRepoError(t, err, ErrNoKey, ErrKeyRemoved)
	mustOpen(t, st, "new one")
	mustOpen(t, st, "new two")
}

func TestKeyChangeRaceEmptySet(t *testing.T) {
	ctx := context.Background()
	r, st := newRepo(t)
	first := r.Slot()
	second, err := r.AddKey(ctx, passphrase(t, "second key"))
	if err != nil {
		t.Fatalf("AddKey: %v", err)
	}
	hs := openRacy(t, st, 2, "correct horse", "second key")
	errs := race(
		func() error { return hs[0].RemoveKey(ctx, second) },
		func() error { return hs[1].RemoveKey(ctx, first) },
	)
	// Exactly one slot is left, and its passphrase opens the repository:
	// one of the two removals does not stand.
	opened := 0
	var left seal.ID
	for _, pass := range []string{"correct horse", "second key"} {
		o, err := Open(ctx, st, testPrefix, passphrase(t, pass))
		if err != nil {
			assertRepoError(t, err, ErrNoKey, ErrKeyRemoved)
			continue
		}
		opened++
		left = o.Slot()
		if keys, err := o.Keys(ctx); err != nil || len(keys) != 1 || keys[0] != o.Slot() {
			t.Fatalf("Keys = %v, %v; want only %s", keys, err, o.Slot())
		}
		_ = o.Close()
	}
	if opened != 1 {
		t.Fatalf("%d passphrases open the repository, want 1", opened)
	}
	// The removal reported as failed is the one that does not stand; its
	// slot is the one left. Exactly one of the two fails.
	targets := []seal.ID{second, first}
	for i, err := range errs {
		if err != nil {
			assertRepoError(t, err, ErrKeyConflict, ErrLastKey)
			if targets[i] != left {
				t.Fatalf("removal %d failed, but slot %s is left, not %s", i, left, targets[i])
			}
		}
	}
	if errs[0] != nil && errs[1] != nil {
		t.Fatalf("both removals failed: %v", errs)
	}
	if errs[0] == nil && errs[1] == nil {
		t.Fatal("both removals report success, but one slot is left")
	}
}

// tagProvider is a key provider without a key derivation, for tests that
// open many repositories: it wraps a key as its tag followed by the key.
type tagProvider string

func (p tagProvider) WrapKey(_ context.Context, k enclave.ByteAccess) ([]byte, error) {
	out := []byte(p)
	err := k.WithBytes(func(b []byte) error {
		out = append(out, b...)
		return nil
	})
	return out, err
}

func (p tagProvider) UnwrapKey(_ context.Context, wrapped []byte) (enclave.ByteAccess, error) {
	key, ok := bytes.CutPrefix(wrapped, []byte(p))
	if !ok {
		return nil, keyseam.ErrUnwrap
	}
	return enclave.NewMemory(bytes.Clone(key))
}

// hookStore records the key generations written through it. It runs before
// ahead of the first one and after behind it, once each, so another client's
// key change can land between a writer's read and its commit. It honors an
// ended context, and fails with putErr or listErr when set.
type hookStore struct {
	*store.Memory
	before, after   func()
	putErr, listErr error
	gens            []string
}

func (s *hookStore) Put(ctx context.Context, name string, data []byte) error {
	if !strings.Contains(name, "/"+keyringDir) {
		return s.Memory.Put(ctx, name, data)
	}
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
	if err := errors.Join(ctx.Err(), s.putErr); err != nil {
		return err
	}
	s.gens = append(s.gens, name)
	err := s.Memory.Put(ctx, name, data)
	if f := s.after; f != nil {
		s.after = nil
		f()
	}
	return err
}

func (s *hookStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := errors.Join(ctx.Err(), s.listErr); err != nil {
		return nil, err
	}
	return s.Memory.List(ctx, prefix)
}

// lateRemoval sets up a repository with two slots, "one" and "two", and two
// clients that each remove the other's slot: early's whole removal runs
// between late's read of the slots and its commit.
type lateRemoval struct {
	m                     *store.Memory
	early, late           *Repository
	earlyStore, lateStore *hookStore
}

func newLateRemoval(t *testing.T) *lateRemoval {
	t.Helper()
	ctx := context.Background()
	l := &lateRemoval{m: store.NewMemory()}
	l.earlyStore, l.lateStore = &hookStore{Memory: l.m}, &hookStore{Memory: l.m}
	r, err := Init(ctx, l.m, testPrefix, tagProvider("one"), Options{Chunker: smallChunks, PackSize: MinPackSize})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if _, err := r.AddKey(ctx, tagProvider("two")); err != nil {
		t.Fatalf("AddKey: %v", err)
	}
	if l.early, err = Open(ctx, l.earlyStore, testPrefix, tagProvider("one")); err != nil {
		t.Fatalf("Open one: %v", err)
	}
	t.Cleanup(func() { _ = l.early.Close() })
	if l.late, err = Open(ctx, l.lateStore, testPrefix, tagProvider("two")); err != nil {
		t.Fatalf("Open two: %v", err)
	}
	t.Cleanup(func() { _ = l.late.Close() })
	l.lateStore.before = func() {
		if err := l.early.RemoveKey(ctx, l.late.slot); err != nil {
			t.Errorf("early removal: %v", err)
		}
	}
	return l
}

// opens returns the tags that open the repository.
func (l *lateRemoval) opens(t *testing.T) []string {
	t.Helper()
	var tags []string
	for _, tag := range []string{"one", "two"} {
		r, err := Open(context.Background(), l.m, testPrefix, tagProvider(tag))
		if err != nil {
			assertRepoError(t, err, ErrNoKey, ErrKeyRemoved)
			continue
		}
		_ = r.Close()
		tags = append(tags, tag)
	}
	return tags
}

// TestReportedRemovalStands lets one client remove a slot and report success
// while another, which read the slots before, is about to commit the removal
// of the only other slot. The late commit gets a name that sorts before or
// after the first at random; in both orders the reported removal stands.
func TestReportedRemovalStands(t *testing.T) {
	orders := make(map[bool]bool)
	for range 64 {
		l := newLateRemoval(t)
		err := l.late.RemoveKey(context.Background(), l.early.slot)
		lateFirst := l.lateStore.gens[0] < l.earlyStore.gens[0]
		orders[lateFirst] = true
		if got := l.opens(t); !slices.Equal(got, []string{"one"}) {
			t.Fatalf("late commit sorts first = %v: %v open the repository, want only one; late removal: %v",
				lateFirst, got, err)
		}
		assertRepoError(t, err, ErrKeyConflict, ErrLastKey)
		if keys := l.late.Config().Keys; !slices.Equal(keys, []seal.ID{l.early.slot}) {
			t.Fatalf("late client sees slots %v after its withdrawal, want %v", keys, l.early.slot)
		}
	}
	if len(orders) != 2 {
		t.Fatalf("64 rounds gave one name order only: %v", orders)
	}
}

// TestRemovalSettlesAfterCancel ends the late client's context right after
// its commit: it still withdraws the removal.
func TestRemovalSettlesAfterCancel(t *testing.T) {
	l := newLateRemoval(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.lateStore.after = cancel
	assertRepoError(t, l.late.RemoveKey(ctx, l.early.slot), ErrKeyConflict, ErrLastKey)
	if got := l.opens(t); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("%v open the repository, want only one", got)
	}
}

// TestRemovalUnreadableAfterCommit fails the re-read after the commit: the
// client cannot tell whether its removal raced, so it withdraws it.
func TestRemovalUnreadableAfterCommit(t *testing.T) {
	l := newLateRemoval(t)
	broken := errors.New("list failed")
	l.lateStore.before = nil
	l.lateStore.after = func() { l.lateStore.listErr = broken }
	err := l.late.RemoveKey(context.Background(), l.early.slot)
	assertRepoError(t, err, broken)
	if errors.Is(err, ErrLastKey) {
		t.Fatalf("error %v reports a settled race", err)
	}
	if got := l.opens(t); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("%v open the repository, want both", got)
	}
}

// TestRemovalWithdrawalFails fails the write of the withdrawal: the error is
// the store's, and does not say that the race is settled.
func TestRemovalWithdrawalFails(t *testing.T) {
	l := newLateRemoval(t)
	broken := errors.New("put failed")
	l.lateStore.after = func() { l.lateStore.putErr = broken }
	err := l.late.RemoveKey(context.Background(), l.early.slot)
	assertRepoError(t, err, broken)
	if errors.Is(err, ErrLastKey) {
		t.Fatalf("error %v reports a settled race", err)
	}
	if got := l.opens(t); len(got) != 1 {
		t.Fatalf("%v open the repository, want one", got)
	}
}

func TestSleepUpTo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if !sleepUpTo(ctx, time.Millisecond) {
		t.Fatal("sleepUpTo with a live context returned false")
	}
	cancel()
	if sleepUpTo(ctx, time.Hour) {
		t.Fatal("sleepUpTo with an ended context returned true")
	}
}

func TestResolveVoid(t *testing.T) {
	one, two := seal.ID{1}, seal.ID{2}
	r := &Repository{
		base: Config{Version: formatVersion, Keys: []seal.ID{one, two}},
		gens: map[string]generation{
			"1-a": {Config: Config{Generation: 1}, Removed: []seal.ID{two}},
			"1-b": {Config: Config{Generation: 1}, Removed: []seal.ID{one}},
		},
	}
	check := func(state string, want []seal.ID, wantRefused ...string) {
		t.Helper()
		cfg, refused := r.resolve()
		if !slices.Equal(cfg.Keys, want) || len(refused) != len(wantRefused) {
			t.Fatalf("%s: slots %v, refused %v; want %v, %v", state, cfg.Keys, refused, want, wantRefused)
		}
		for _, name := range wantRefused {
			if !refused[name] {
				t.Fatalf("%s: refused %v, want %v", state, refused, wantRefused)
			}
		}
	}
	check("race", []seal.ID{one}, "1-b")
	r.gens["2-a"] = generation{Config: Config{Generation: 2}, Void: "1-a"}
	check("first withdrawn", []seal.ID{two})
	r.gens["2-b"] = generation{Config: Config{Generation: 2}, Void: "1-b"}
	check("both withdrawn", []seal.ID{one, two})
}

// raceOp is a key change in the model of TestRemovalInterleavings: it
// removes the base slot remove, and adds a slot of its own if add is set.
type raceOp struct {
	remove byte
	add    bool
}

// raceClient is one client of the model: the steps of writeKeys, each
// atomic, with the reads and writes of the store between them.
type raceClient struct {
	op   raceOp
	step int // 0 read, 1 commit, 2 re-read, 3 withdraw, 4 done
	num  uint64
	name string
	// refused holds the generations refused when the client read the slots.
	refused map[string]bool
	ok      bool
}

// raceModel explores every order of the clients' steps.
type raceModel struct {
	r       *Repository
	clients []raceClient
	visited map[string]bool
}

// next runs client i's next step on the store r.gens and returns the
// client after it.
func (m *raceModel) next(i int) raceClient {
	c := m.clients[i]
	target := seal.ID{c.op.remove}
	cfg, refused := m.r.resolve()
	switch c.step {
	case 0:
		if len(cfg.Keys) == 1 && !c.op.add || !slices.Contains(cfg.Keys, target) {
			c.step = 4
			return c
		}
		c.step, c.num, c.refused = 1, cfg.Generation+1, refused
	case 1:
		g := generation{Config: Config{Generation: c.num}, Removed: []seal.ID{target}}
		if c.op.add {
			g.Added = []seal.ID{{100 + byte(i)}}
		}
		c.step, c.name = 2, fmt.Sprintf("%02d-%d", c.num, i)
		m.r.gens[c.name] = g
	case 2:
		if !c.op.add && m.r.raced(c.refused) {
			c.step, c.num = 3, cfg.Generation+1
			return c
		}
		c.step, c.ok = 4, true
	case 3:
		c.step = 4
		m.r.gens[fmt.Sprintf("%02d-%d-void", c.num, i)] = generation{Config: Config{Generation: c.num}, Void: c.name}
	}
	return c
}

func (m *raceModel) explore(t *testing.T) {
	t.Helper()
	key := fmt.Sprint(m.clients, slices.Sorted(maps.Keys(m.r.gens)))
	if m.visited[key] {
		return
	}
	m.visited[key] = true
	cfg, _ := m.r.resolve()
	if len(cfg.Keys) == 0 {
		t.Fatalf("no slot left: %s", key)
	}
	running := false
	for i, before := range m.clients {
		if before.step == 4 {
			continue
		}
		running = true
		gens := m.r.gens
		m.r.gens = maps.Clone(gens)
		m.clients[i] = m.next(i)
		m.explore(t)
		m.r.gens, m.clients[i] = gens, before
	}
	if running {
		return
	}
	// Every client is done: the removals in effect are the reported ones.
	reported := make(map[seal.ID]bool)
	for _, c := range m.clients {
		if c.ok {
			reported[seal.ID{c.op.remove}] = true
		}
	}
	for _, id := range m.r.base.Keys {
		if slices.Contains(cfg.Keys, id) == reported[id] {
			t.Fatalf("slot %d: reported as removed %v, slots %v: %s", id[0], reported[id], cfg.Keys, key)
		}
	}
}

// TestRemovalInterleavings runs every combination of concurrent key changes
// through every order of their steps. Generation names sort by client, so
// the combinations cover every name order too. Slots are interchangeable, so
// it skips a combination that only swaps slots of another one.
func TestRemovalInterleavings(t *testing.T) {
	for _, tc := range []struct {
		slots, clients int
		ops            []raceOp
	}{
		{2, 3, []raceOp{{remove: 1}, {remove: 2}, {1, true}, {2, true}}},
		{3, 4, []raceOp{{remove: 1}, {remove: 2}, {remove: 3}}},
	} {
		base := Config{Version: formatVersion}
		for i := range tc.slots {
			base.Keys = append(base.Keys, seal.ID{byte(i + 1)})
		}
		combinations := 1
		for range tc.clients {
			combinations *= len(tc.ops)
		}
	combination:
		for n := range combinations {
			rest := n
			clients := make([]raceClient, tc.clients)
			next := byte(1) // the slot no client before this one removes
			for i := range clients {
				op := tc.ops[rest%len(tc.ops)]
				rest /= len(tc.ops)
				if op.remove > next {
					continue combination
				}
				if op.remove == next {
					next++
				}
				clients[i].op = op
			}
			t.Run(fmt.Sprintf("%d slots/%d", tc.slots, n), func(t *testing.T) {
				t.Parallel()
				m := &raceModel{
					r:       &Repository{base: base, gens: map[string]generation{}},
					clients: clients,
					visited: make(map[string]bool),
				}
				m.explore(t)
			})
		}
	}
}

func TestEffectiveIgnoresEmptyingRemoval(t *testing.T) {
	ctx := context.Background()
	r, _ := newRepo(t)
	first := r.Slot()
	second, err := r.AddKey(ctx, passphrase(t, "second key"))
	if err != nil {
		t.Fatalf("AddKey: %v", err)
	}
	// Two generations committed from the same view, each removing one of
	// the last two slots: whichever sorts later is ignored.
	r.gens[r.keyringName(2, "aa")] = generation{Config: Config{Generation: 2}, Removed: []seal.ID{second}}
	r.gens[r.keyringName(2, "bb")] = generation{Config: Config{Generation: 2}, Removed: []seal.ID{first}}
	cfg, err := r.effective("test")
	if err != nil {
		t.Fatalf("effective: %v", err)
	}
	if len(cfg.Keys) != 1 || cfg.Keys[0] != first || cfg.Generation != 2 {
		t.Fatalf("effective config %+v, want only %s at generation 2", cfg, first)
	}
}

func TestKeyringNames(t *testing.T) {
	ctx := context.Background()
	r, st := newRepo(t)
	if _, err := r.AddKey(ctx, passphrase(t, "second key")); err != nil {
		t.Fatalf("AddKey: %v", err)
	}
	var gen string
	var data []byte
	st.Each(func(name string, b []byte) {
		if strings.Contains(name, "/"+keyringDir) {
			gen, data = name, b
		}
	})
	if n, ok := r.parseKeyring(gen); !ok || n != 1 {
		t.Fatalf("generation name %q parses to %d, %v", gen, n, ok)
	}
	for _, bad := range []string{
		"x", testPrefix + "/keyring/0000000000000001",
		testPrefix + "/keyring/000000000000000g-" + strings.Repeat("0", 32),
		testPrefix + "/keyring/0000000000000001-" + strings.Repeat("A", 32),
		testPrefix + "/keyring/0000000000000001-" + strings.Repeat("z", 32),
	} {
		if _, ok := r.parseKeyring(bad); ok {
			t.Fatalf("parseKeyring(%q) accepted", bad)
		}
	}
	// A generation copied under another well-formed name is corrupt: the
	// sealed content binds its name.
	for _, other := range []string{
		r.keyringName(1, strings.Repeat("a", 32)),
		r.keyringName(2, strings.Repeat("a", 32)),
	} {
		st.Replace(other, data)
		_, err := Open(ctx, st, testPrefix, passphrase(t, "second key"))
		assertRepoError(t, err, ErrCorrupt)
		st.Delete(other)
	}
	// A generation without a delta is corrupt.
	g := generation{Config: r.Config()}
	g.Generation = 2
	name := r.keyringName(2, strings.Repeat("b", 32))
	plain, _ := json.Marshal(g)
	sealed, err := r.keys.Seal(seal.TypeConfig, configSealID(r.layout, name), seal.CompressionNone, plain)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	st.Replace(name, sealed)
	_, err = Open(ctx, st, testPrefix, passphrase(t, "second key"))
	assertRepoError(t, err, ErrCorrupt)
	st.Delete(name)
	mustOpen(t, st, "second key")
}
