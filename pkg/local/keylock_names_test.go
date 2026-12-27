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
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	composedKey   = "logs/caf\u00e9"  // e with acute accent as one character
	decomposedKey = "logs/cafe\u0301" // e and a combining acute accent
)

// TestLockName_EqualNamesShareALock: spellings that a file system may take for
// one name have one key lock and one publication lock file.
func TestLockName_EqualNamesShareALock(t *testing.T) {
	for name, keys := range map[string][2]string{
		"composed and decomposed":             {composedKey, decomposedKey},
		"in a directory":                      {"caf\u00e9/a", "cafe\u0301/a"},
		"with another case":                   {"CAF\u00c9", "cafe\u0301"},
		"capital I with a dot":                {"\u0130", "I\u0307"},
		"order of the marks":                  {"a\u0323\u0302", "a\u0302\u0323"},
		"one character for another":           {"\u2126", "\u03a9"},
		"Kelvin sign":                         {"\u212a", "k"},
		"long s":                              {"\u017f", "S"},
		"ASCII with another case (no change)": {"Logs/A", "logs/a"},
	} {
		t.Run(name, func(t *testing.T) {
			if one, two := lockName(keys[0]), lockName(keys[1]); one != two {
				t.Errorf("lock names of %+q and %+q = %q and %q, want equal", keys[0], keys[1], one, two)
			}
			if one, two := publishLockOf(keys[0]), publishLockOf(keys[1]); one != two {
				t.Errorf("publication locks of %+q and %+q = %s and %s, want one", keys[0], keys[1], one, two)
			}
		})
	}
}

// TestLockName_OtherASCIIKeysKeepTheirOwnLock: only keys that may be one name
// share a lock.
func TestLockName_OtherASCIIKeysKeepTheirOwnLock(t *testing.T) {
	names := map[string]string{}
	for _, key := range []string{"logs/a", "logs/b", "logs", "a", composedKey} {
		name := lockName(key)
		if other, taken := names[name]; taken {
			t.Errorf("%+q and %+q share the lock name %q", key, other, name)
		}
		names[name] = key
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
