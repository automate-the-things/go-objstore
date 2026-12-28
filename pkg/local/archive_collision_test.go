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
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// remoteFiles is a service that keeps its objects in files: its errors have a
// text only. It counts the copies it stored.
type remoteFiles struct {
	common.Storage
	stored int
}

func (r *remoteFiles) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := r.Storage.PutWithMetadata(ctx, key, data, metadata); err != nil {
		return errors.New(err.Error())
	}
	r.stored++
	return nil
}

// collidingDestinations are destinations on the local store that cannot have a
// file and a directory of one name.
var collidingDestinations = map[string]func(files *Local) common.Storage{
	"local":           func(files *Local) common.Storage { return files },
	"local encrypted": func(files *Local) common.Storage { return common.NewEncryptedStorage(files, rotatedFactory("first")) },
	"service":         func(files *Local) common.Storage { return &remoteFiles{Storage: files} },
}

// collidingKeys are two keys, in the order of their archives, of which one is a
// file where the other needs a directory.
var collidingKeys = map[string][2]string{
	"file first":               {"logs/reports", "logs/reports/january"},
	"directory first":          {"logs/reports/january", "logs/reports"},
	"file first, further up":   {"logs", "logs/reports/2026/january"},
	"directory, further below": {"logs/reports/2026/january", "logs"},
	"file first, long key":     {"logs/" + strings.Repeat("x", 195), longKey(950)},
}

// restore returns the body of each object store lists, by the key that the name
// of the copy or its metadata tell.
func restore(t *testing.T, store common.Storage) map[string]string {
	t.Helper()
	names, err := store.List("")
	if err != nil {
		t.Fatal(err)
	}
	restored := make(map[string]string)
	for _, name := range names {
		_, key, _ := strings.Cut(name, "/")
		if dir, rest, ok := strings.Cut(key, "/"); ok && dir == fmt.Sprintf("key-sha256-%x", sha256.Sum256([]byte(rest))) {
			key = rest
		}
		if strings.HasPrefix(key, "long-key-sha256-") {
			metadata, err := store.GetMetadata(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := base64.StdEncoding.DecodeString(metadata.Custom["archived_key_base64"])
			if err != nil {
				t.Fatal(err)
			}
			key = string(decoded)
		}
		if _, twice := restored[key]; twice {
			t.Errorf("the destination has two copies of %q", key)
		}
		body, err := store.GetWithContext(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(body)
		if err := errors.Join(err, body.Close()); err != nil {
			t.Fatal(err)
		}
		restored[key] = string(data)
	}
	return restored
}

// TestArchive_FileAgainstDirectory: a key whose copy cannot have its usual name,
// since the copy of another key is in the way, is archived all the same. The
// first copy stays, and a listing of the destination finds both.
func TestArchive_FileAgainstDirectory(t *testing.T) {
	for destinationName, open := range collidingDestinations {
		for name, keys := range collidingKeys {
			t.Run(destinationName+", "+name, func(t *testing.T) {
				l, files := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
				destination := open(files)
				policy := archivePolicy(destination)
				policy.Prefix = ""
				mustAddPolicy(t, l, policy)

				want := make(map[string]string)
				for _, key := range keys {
					want[key] = "body of " + key
					putOldBody(t, l, key, want[key])
					l.processLifecycle(t.Context())
					requireSource(t, l, key, false)
					if got := restore(t, destination); !maps.Equal(got, want) {
						t.Fatalf("after the archive of %q the destination has %q, want %q", key, got, want)
					}
				}
				wantPlain(t, destination, passCopyName(t, l, keys[0]), want[keys[0]])

				// A later revision replaces the copy of its own key only.
				want[keys[1]] = "later body"
				putOldBody(t, l, keys[1], want[keys[1]])
				l.processLifecycle(t.Context())
				requireSource(t, l, keys[1], false)
				if got := restore(t, destination); !maps.Equal(got, want) {
					t.Errorf("after the later revision the destination has %q, want %q", got, want)
				}
			})
		}
	}
}

// TestArchive_SecondNameFoundAgain: when a pass ended before it removed the
// source, the next one replaces the copy under the second name. The destination
// is of a type this module does not know, so a copy that is there does not show
// where it is, also when it has the same content and metadata.
func TestArchive_SecondNameFoundAgain(t *testing.T) {
	const first = "logs/reports"
	for name, tc := range map[string]struct {
		body     string
		metadata common.Metadata
		copies   int
	}{
		"same":             {"old", common.Metadata{Custom: map[string]string{"owner": "a"}}, 1},
		"other content":    {"new", common.Metadata{Custom: map[string]string{"owner": "a"}}, 1},
		"other entry":      {"old", common.Metadata{Custom: map[string]string{"owner": "b"}}, 1},
		"entry removed":    {"old", common.Metadata{}, 1},
		"new content type": {"old", common.Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "a"}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			for order, keys := range map[string][2]string{
				"file first":      {first, first + "/january"},
				"directory first": {first + "/january", first},
			} {
				l, files := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
				destination := &remoteFiles{Storage: files}
				archive := func(key, body string, metadata common.Metadata) {
					t.Helper()
					if err := l.PutWithMetadata(t.Context(), key, strings.NewReader(body), &metadata); err != nil {
						t.Fatal(err)
					}
					if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
						t.Fatal(err)
					}
					requireSource(t, l, key, false)
				}
				archive(keys[0], "first", common.Metadata{})
				archive(keys[1], "old", common.Metadata{Custom: map[string]string{"owner": "a"}})
				destination.stored = 0
				tc.metadata.Custom = maps.Clone(tc.metadata.Custom)
				archive(keys[1], tc.body, tc.metadata)
				if destination.stored != tc.copies {
					t.Errorf("%s: %d copies stored, want %d", order, destination.stored, tc.copies)
				}
				if got, want := restore(t, destination), map[string]string{keys[0]: "first", keys[1]: tc.body}; !maps.Equal(got, want) {
					t.Errorf("%s: the destination has %q, want %q", order, got, want)
				}
			}
		})
	}
}

// TestArchive_LocalCopyFoundAgain: the same for a local destination, where the
// usual name is not tried again.
func TestArchive_LocalCopyFoundAgain(t *testing.T) {
	const key = "logs/reports"
	l, files := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	archive := func(key string) {
		t.Helper()
		putOldObject(t, l, key)
		if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), files); err != nil {
			t.Fatal(err)
		}
		requireSource(t, l, key, false)
	}
	archive(key + "/january")
	archive(key)
	second := fmt.Sprintf("%s/key-sha256-%x/%s", passCopyName(t, l, "")[:archiveIDLength], sha256.Sum256([]byte(key)), key)
	copied := ageOf(t, files, second)
	archive(key)
	if again := ageOf(t, files, second); !again.Equal(copied) {
		t.Errorf("the copy was written again at %v, first at %v", again, copied)
	}
}

// TestArchive_RefusedForAnotherReason: a destination that refuses a copy for no
// name gets none under another name either, and the source stays.
func TestArchive_RefusedForAnotherReason(t *testing.T) {
	const key = "logs/a"
	l := openStores(t, t.TempDir(), 1)[0]
	destination := &archiveStore{onPut: func(string, io.Reader) (string, error) { return "", errDestination }}
	putOldObject(t, l, key)
	if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errDestination) {
		t.Errorf("ArchiveIfUnmodified() = %v, want errDestination", err)
	}
	requireSource(t, l, key, true)
	if len(destination.puts) != 1 {
		t.Errorf("copies sent to %q, want one", destination.puts)
	}
}
