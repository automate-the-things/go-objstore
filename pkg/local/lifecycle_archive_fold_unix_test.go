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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// foldName returns the name under which a file system that folds names finds
// name: the case of letters, the composed and the decomposed form of a
// character, and the dots and spaces at the end of a component make no
// difference, and a backslash separates components.
func foldName(name string) string {
	name = strings.ToLower(strings.ToUpper(strings.ReplaceAll(name, `\`, "/")))
	name = strings.NewReplacer("e\u0301", "\u00e9", "\u00df", "ss").Replace(name)
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = strings.TrimRight(part, ". ")
	}
	return strings.Join(parts, "/")
}

// foldingStore is a destination without metadata that folds names. Like a file
// system it keeps the name a file was made with when the file is replaced.
type foldingStore struct {
	archiveStore
	names map[string]string // folded name to the name the file was made with
}

func (f *foldingStore) Put(name string, r io.Reader) error {
	folded := foldName(name)
	if _, ok := f.names[folded]; !ok {
		if f.names == nil {
			f.names = make(map[string]string)
		}
		f.names[folded] = name
	}
	return f.archiveStore.Put(folded, r)
}

func (f *foldingStore) GetWithContext(ctx context.Context, name string) (io.ReadCloser, error) {
	return f.archiveStore.GetWithContext(ctx, foldName(name))
}

// keysAndBodies returns what the destination has, with the key each copy tells
// when the destination lists its name as spelled by spell.
func (f *foldingStore) keysAndBodies(t *testing.T, spell func(string) string) map[string]string {
	t.Helper()
	found := make(map[string]string)
	for folded, name := range f.names {
		read := func(name string) string { return f.bodies[foldName(name)] }
		if key, isCopy := keyOfCopy(t, spell(name), nil, read); isCopy {
			found[key] = f.bodies[folded]
		}
	}
	return found
}

// TestArchive_DestinationFoldsNames: keys that a destination takes for one name
// have a file each there, and both the content and the key can be read from it
// before a source is removed.
func TestArchive_DestinationFoldsNames(t *testing.T) {
	const capital = "logs/A"
	for name, keys := range map[string][]string{
		"case":                       {capital, "logs/a"},
		"case, small letter first":   {"logs/a", capital},
		"case of a directory":        {"logs/Dir/a", "logs/dir/a"},
		"letters not in ASCII":       {"logs/\u00c9", "logs/\u00e9"},
		"composed and decomposed":    {"logs/\u00e9", "logs/e\u0301"},
		"one letter for two":         {"logs/\u00df", "logs/ss", "logs/SS"},
		"letter that folds to ASCII": {"logs/\u212a", "logs/k"},
		"dot at the end":             {"logs/a.", "logs/a"},
		"space at the end":           {"logs/a ", "logs/a"},
		"dot at the end of a part":   {"logs/d./a", "logs/d/a"},
		"backslash":                  {`logs/d\a`, "logs/d/a"},
		"key like the name of a copy": {
			capital, "logs/a",
			fmt.Sprintf("key-sha256-%x/logs/a", sha256.Sum256([]byte(capital))),
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			bodies := make(map[string]string)
			for _, key := range keys {
				bodies[key] = "body of " + key
				putOldBody(t, l, key, bodies[key])
			}
			if stored, err := l.List(""); err != nil || len(stored) != len(keys) {
				t.Skipf("the source folds names itself: it has %q, %v", stored, err)
			}

			destination := &foldingStore{}
			archived := make(map[string]string)
			for _, key := range keys {
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Fatal(err)
				}
				requireSource(t, l, key, false)
				archived[key] = bodies[key]
				for spelling, spell := range map[string]func(string) string{
					"as given": func(name string) string { return name },
					"folded":   foldName,
				} {
					if got := destination.keysAndBodies(t, spell); !maps.Equal(got, archived) {
						t.Fatalf("after the archive of %q the destination, with names %s, has %q, want %q", key, spelling, got, archived)
					}
				}
			}
		})
	}
}

// TestArchive_NameTellsWhichKeysFold: a key that stays itself in every file
// system is the rest of the name, every other key follows its digest.
// foldedListing is a destination with metadata that finds an object under every
// spelling of its name and lists the folded one.
type foldedListing struct{ common.Storage }

func (f *foldedListing) List(prefix string) ([]string, error) {
	names, err := f.Storage.List(prefix)
	for i, name := range names {
		id, rest, _ := strings.Cut(name, "/")
		names[i] = id + "/" + foldName(rest)
	}
	return names, err
}

func (f *foldedListing) stored(name string) string {
	names, err := f.Storage.List("")
	if err != nil {
		return name
	}
	for _, stored := range names {
		if foldName(stored) == foldName(name) {
			return stored
		}
	}
	return name
}

func (f *foldedListing) GetWithContext(ctx context.Context, name string) (io.ReadCloser, error) {
	return f.Storage.GetWithContext(ctx, f.stored(name))
}

func (f *foldedListing) GetMetadata(ctx context.Context, name string) (*common.Metadata, error) {
	return f.Storage.GetMetadata(ctx, f.stored(name))
}

// TestArchive_KeyOfAFoldedName: the key of a copy that the destination lists in
// another spelling comes back byte for byte, with all the metadata of the
// object.
func TestArchive_KeyOfAFoldedName(t *testing.T) {
	for name, custom := range map[string]map[string]string{
		"no entries":        nil,
		"some entries":      {"owner": "a"},
		"all entries":       fullMetadata(),
		"entry of the user": {"archived_key_base64": "bG9ncy9h"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{"logs/A", "logs/e\u0301", "logs/\u00c9", "logs/a. ", "logs/plain"} {
				l, files := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
				destination := &foldedListing{Storage: files}
				if err := l.PutWithMetadata(t.Context(), key, strings.NewReader(oldBody), &common.Metadata{Custom: maps.Clone(custom)}); err != nil {
					t.Fatal(err)
				}
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Fatal(err)
				}
				requireSource(t, l, key, false)
				wantRestorable(t, destination, map[string]string{key: oldBody}, custom)
			}
		})
	}
}

func TestArchive_NameTellsWhichKeysFold(t *testing.T) {
	l := openStores(t, t.TempDir(), 1)[0]
	id, err := l.archiveID()
	if err != nil {
		t.Fatal(err)
	}
	// The digest takes this much of the length of a name.
	longest := common.MaxKeyLength - archiveIDLength - 1
	longestFolded := longest - len("key-sha256-") - 2*sha256.Size - 1
	folded := func(n int) string { return "L" + longKey(n)[1:] }

	names := make(map[string]string)
	for key, want := range map[string]string{
		"logs/2026-12-27/app_1.log.gz": "plain",
		"logs/.hidden/a..b":            "plain",
		"logs/key-sha256-1":            "plain",
		longKey(longest):               "plain",
		"logs/App.log":                 "folded",
		"logs/\u65e5\u8a8c":            "folded",
		"logs/a:b":                     "plain",
		"logs/a:":                      "folded",
		"logs/a::$data":                "folded",
		"logs/progra~1":                "folded",
		"logs/a.":                      "folded",
		"logs /a":                      "folded",
		"key-sha256-1":                 "folded",
		folded(longestFolded):          "folded",
		folded(longestFolded + 1):      "digest",
		folded(longest):                "digest",
	} {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
		form := map[string]string{
			"plain":  id + "/" + key,
			"folded": id + "/key-sha256-" + digest + "/" + key,
			"digest": id + "/long-key-sha256-" + digest,
		}
		got := passCopyName(t, l, key)
		if got != form[want] {
			t.Errorf("name of the copy of %q = %q, want %q", key, got, form[want])
		}
		if err := common.ValidateKey(got); err != nil {
			t.Errorf("name of the copy of %q: %v", key, err)
		}
		names[foldName(got)] = key
	}
	if len(names) != 16 {
		t.Errorf("16 keys have %d names after folding: %q", len(names), slices.Collect(maps.Values(names)))
	}
}
