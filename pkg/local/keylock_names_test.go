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
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	composedKey   = "logs/caf\u00e9"   // e with acute accent as one character
	decomposedKey = "logs/cafe\u0301"  // e and a combining acute accent
	sharpKey      = "logs/stra\u00dfe" // sharp s, which some file systems take for ss
	plainKey      = "logs/strasse"
)

// wantWait fails the test unless the writer of key waits while that of held
// writes.
func wantWait(t *testing.T, held, key string) {
	t.Helper()
	var k keyLocks
	defer k.lock(held)()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := k.lockCtx(ctx, key); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("lockCtx(%+q) while %+q is locked = %v, want DeadlineExceeded", key, held, err)
	}
}

// TestLocks_EqualNamesExcludeEachOther: the writers of two spellings that a file
// system may take for one name wait for each other, in one Local and by the
// publication lock files.
func TestLocks_EqualNamesExcludeEachOther(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for name, keys := range map[string][2]string{
		"composed and decomposed":             {composedKey, decomposedKey},
		"in a directory":                      {"caf\u00e9/a", "cafe\u0301/a"},
		"with another case":                   {"CAF\u00c9", "cafe\u0301"},
		"capital I with a dot":                {"\u0130", "I\u0307"},
		"order of the marks":                  {"a\u0323\u0302", "a\u0302\u0323"},
		"one character for another":           {"\u2126", "\u03a9"},
		"Kelvin sign":                         {"\u212a", "k"},
		"long s":                              {"\u017f", "S"},
		"sharp s and ASCII":                   {sharpKey, plainKey},
		"ligature and ASCII":                  {"logs/\ufb01le", "logs/file"},
		"full width and ASCII":                {"\uff41", "a"},
		"ignored character and ASCII":         {"lo\u200dgs", "logs"},
		"not UTF-8 and ASCII":                 {"logs/a\xff", "logs/a"},
		"ASCII with another case (no change)": {"Logs/A", "logs/a"},
	} {
		t.Run(name, func(t *testing.T) {
			wantWait(t, keys[0], keys[1])
			wantWait(t, keys[1], keys[0])
			two := publishLocksFor(root, keys[1])
			if !slices.ContainsFunc(publishLocksFor(root, keys[0]), func(lock string) bool { return slices.Contains(two, lock) }) {
				t.Errorf("%+q and %+q have no publication lock in common", keys[0], keys[1])
			}
		})
	}
}

// TestPublishLocksFor_Order: a key with a byte outside ASCII takes every
// publication lock in ascending order, whatever the key is, and an ASCII key its
// own one.
func TestPublishLocksFor_Order(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var all []string
	for n := range uint32(publishLocks) {
		all = append(all, publishLockName(n))
	}
	if !slices.IsSorted(all) {
		t.Fatalf("the lock names %v are not in ascending order", all)
	}
	for _, key := range []string{composedKey, decomposedKey, sharpKey, "\u212a", "\xff", "caf\u00e9/a"} {
		if got := publishLocksFor(root, key); !slices.Equal(got, all) {
			t.Errorf("publication locks of %+q = %v, want all in ascending order", key, got)
		}
	}
	for _, key := range []string{plainKey, "logs/a"} {
		if got := publishLocksFor(root, key); !slices.Equal(got, []string{publishLockOf(key)}) {
			t.Errorf("publication locks of %q = %v, want only its own", key, got)
		}
	}
}

// TestKeyLocks_OtherASCIIKeysGoOn: the writers of two ASCII keys that are not one
// name do not wait for each other.
func TestKeyLocks_OtherASCIIKeysGoOn(t *testing.T) {
	var k keyLocks
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for _, key := range []string{"logs/a", "logs/b", "logs", "a", plainKey} {
		unlock, err := k.lockCtx(ctx, key)
		if err != nil {
			t.Fatalf("lockCtx(%q) while only other keys are locked: %v", key, err)
		}
		defer unlock()
	}
}

// TestPut_WritersOfAllSpellingsFinish: writers of keys that take every
// publication lock and of keys that take one, in two stores on one directory, do
// not block one another, and none fails.
func TestPut_WritersOfAllSpellingsFinish(t *testing.T) {
	// A slow machine must not end a wait that would have had its turn.
	old := storeLockWait
	storeLockWait = time.Minute
	defer func() { storeLockWait = old }()
	dir := t.TempDir()
	var writers sync.WaitGroup
	for range 2 {
		l := new(Local)
		if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		for _, key := range []string{sharpKey, plainKey, composedKey, decomposedKey} {
			writers.Go(func() {
				for range 25 {
					if err := l.PutWithMetadata(t.Context(), key, strings.NewReader("x"), nil); err != nil {
						t.Errorf("Put of %+q: %v", key, err)
						return
					}
				}
			})
		}
	}
	done := make(chan struct{})
	go func() { writers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Minute):
		t.Fatal("the writers block one another")
	}
}

// TestPut_WaitsForWriterOfTheOtherSpelling: a put under one spelling waits
// while a writer of the other one is between its two renames.
func TestPut_WaitsForWriterOfTheOtherSpelling(t *testing.T) {
	l := new(Local)
	if err := l.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	unlock := l.keyMu.lock(composedKey)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := l.PutWithMetadata(ctx, decomposedKey, strings.NewReader("x"), nil)
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Put while the other spelling is written = %v, want DeadlineExceeded", err)
	}
	if err := l.PutWithMetadata(t.Context(), decomposedKey, strings.NewReader("x"), nil); err != nil {
		t.Fatalf("Put after the unlock: %v", err)
	}
}

// TestPut_BothSpellingsKeepDataAndMetadataTogether: on a file system that takes
// both spellings for one name, two stores that write one each never leave the
// data of one beside the metadata of the other.
func TestPut_BothSpellingsKeepDataAndMetadataTogether(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "caf\u00e9"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cafe\u0301")); errors.Is(err, os.ErrNotExist) {
		t.Skip("the file system keeps the two spellings apart")
	} else if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "caf\u00e9")); err != nil {
		t.Fatal(err)
	}
	var stores [2]*Local
	for i := range stores {
		stores[i] = new(Local)
		if err := stores[i].Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		defer stores[i].Close()
	}
	for round := range 200 {
		done := make(chan error, len(stores))
		for i, key := range []string{composedKey, decomposedKey} {
			body := strings.Repeat("x", i+1)
			go func() {
				done <- stores[i].PutWithMetadata(t.Context(), key, strings.NewReader(body), &common.Metadata{ContentType: body})
			}()
		}
		for range stores {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(composedKey)))
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := stores[0].GetMetadata(t.Context(), composedKey)
		if err != nil {
			t.Fatal(err)
		}
		if metadata.ContentType != string(data) {
			t.Fatalf("round %d: data %q beside the metadata of %q", round, data, metadata.ContentType)
		}
	}
}
