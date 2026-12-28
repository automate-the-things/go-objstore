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

// longKey returns a key of n bytes below logs/, in path components a file
// system can store.
func longKey(n int) string {
	key := strings.Repeat("logs/"+strings.Repeat("x", 195)+"/", 1+n/201)[:n]
	return key[:n-1] + "z"
}

// digestName returns the name the copy of key has at a destination when it is
// named by its digest.
func digestName(t *testing.T, l *Local, key string) string {
	t.Helper()
	id, err := l.archiveID()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s/long-key-sha256-%x", id, sha256.Sum256([]byte(key)))
}

// TestArchive_LongKeys: every key a store takes can be archived to a local
// destination, and the key can be read from the copy.
func TestArchive_LongKeys(t *testing.T) {
	longest := common.MaxKeyLength - archiveIDLength - 1
	for name, tc := range map[string]struct {
		key    string
		digest bool
	}{
		"longest that fits":          {longKey(longest), false},
		"one byte more":              {longKey(longest + 1), true},
		"longest key":                {longKey(common.MaxKeyLength), true},
		"starts like a digest name":  {"long-key-sha256-abc", true},
		"in another case":            {"Long-Key-SHA256-abc/def", true},
		"has the marker further on":  {"logs/long-key-sha256-abc", false},
		"not all in ASCII, and long": {strings.Repeat("caf\u00e9/", 170), true},
	} {
		t.Run(name, func(t *testing.T) {
			key := strings.TrimSuffix(tc.key, "/")
			l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			policy := archivePolicy(destination)
			policy.Prefix = ""
			mustAddPolicy(t, l, policy)
			l.processLifecycle(t.Context())

			requireSource(t, l, key, false)
			name := passCopyName(t, l, key)
			if got := name == digestName(t, l, key); got != tc.digest {
				t.Fatalf("name of the copy = %s, by digest: %t, want %t", name, got, tc.digest)
			}
			if err := common.ValidateKey(name); err != nil {
				t.Fatal(err)
			}
			wantContent(t, destination, name, oldBody)
			metadata, err := destination.GetMetadata(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			entry, named := metadata.Custom["archived_key_base64"]
			if named != tc.digest {
				t.Fatalf("the copy names its key: %t, want %t", named, tc.digest)
			}
			if original, err := base64.StdEncoding.DecodeString(entry); named && (err != nil || string(original) != key) {
				t.Errorf("key in the metadata = %q, %v; want %q", original, err, key)
			}
			if err := common.ValidateMetadata(metadata.Custom); err != nil {
				t.Error(err)
			}
		})
	}
}

// keyOfCopy returns the key of the copy a destination lists as name, as the
// guide tells to find it: the form of the name says where to look, and a key is
// used only when its SHA-256 is the digest in the name. read returns the content
// of an object, and custom is the custom metadata of the copy. For the record of
// a key it reports false.
func keyOfCopy(t *testing.T, name string, custom map[string]string, read func(name string) string) (string, bool) {
	t.Helper()
	id, rest, _ := strings.Cut(name, "/")
	digest, long := strings.CutPrefix(rest, "long-key-sha256-")
	var inName string
	if !long {
		var folded bool
		if digest, folded = strings.CutPrefix(rest, "key-sha256-"); !folded {
			return rest, true
		}
		if strings.HasSuffix(digest, ".key") && !strings.Contains(digest, "/") {
			return "", false
		}
		digest, inName, _ = strings.Cut(digest, "/")
	}
	entry, err := base64.StdEncoding.DecodeString(custom["archived_key_base64"])
	if err != nil {
		entry = nil
	}
	for _, key := range []string{inName, string(entry), read(id + "/key-sha256-" + digest + ".key")} {
		if fmt.Sprintf("%x", sha256.Sum256([]byte(key))) == digest {
			return key, true
		}
	}
	t.Errorf("nothing at the destination tells the key of the copy %s", name)
	return "", false
}

// wantRestorable checks that the copies store lists are those of the objects in
// want, by key, with their body, and that each has the metadata of custom.
func wantRestorable(t *testing.T, store common.Storage, want, custom map[string]string) {
	t.Helper()
	read := func(name string) string {
		body, err := store.GetWithContext(t.Context(), name)
		if err != nil {
			return ""
		}
		data, err := io.ReadAll(body)
		if err := errors.Join(err, body.Close()); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	names, err := store.List("")
	if err != nil {
		t.Fatal(err)
	}
	restored := make(map[string]string)
	for _, name := range names {
		metadata, err := store.GetMetadata(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		key, isCopy := keyOfCopy(t, name, metadata.Custom, read)
		if !isCopy {
			continue
		}
		restored[key] = read(name)
		for entry, value := range custom {
			if got, ok := metadata.Custom[entry]; !ok || got != value {
				t.Errorf("entry %q of the copy = %q, want %q", entry, got, value)
			}
		}
	}
	if !maps.Equal(restored, want) {
		t.Errorf("the destination has %q, want %q", restored, want)
	}
}

// fullMetadata returns as many custom entries as an object may have.
func fullMetadata() map[string]string {
	custom := make(map[string]string, common.MaxMetadataEntries)
	for i := range common.MaxMetadataEntries {
		custom[fmt.Sprintf("entry_%d", i)] = "v"
	}
	return custom
}

// TestArchive_LongKeyBesideFullMetadata: an object with a long key is archived
// with all its metadata, whatever that is, and its key can be found.
func TestArchive_LongKeyBesideFullMetadata(t *testing.T) {
	key := longKey(common.MaxKeyLength)
	encoded := base64.StdEncoding.EncodeToString([]byte(key))
	for name, tc := range map[string]struct {
		custom map[string]string
		record bool
	}{
		"no entries":                 {nil, false},
		"all entries":                {fullMetadata(), true},
		"much metadata":              {map[string]string{"note": strings.Repeat("n", 700)}, true},
		"entry of the user":          {map[string]string{"archived_key_base64": "of the user"}, true},
		"entry in another case":      {map[string]string{"Archived_Key_Base64": "of the user"}, true},
		"entry with another key":     {map[string]string{"archived_key_base64": "bG9ncy9h"}, true},
		"entry of a restored object": {map[string]string{"archived_key_base64": encoded}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			for range 2 { // the second archive finds what the first one left
				if err := l.PutWithMetadata(t.Context(), key, strings.NewReader(oldBody), &common.Metadata{Custom: maps.Clone(tc.custom)}); err != nil {
					t.Fatal(err)
				}
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Fatal(err)
				}
				requireSource(t, l, key, false)
				wantRestorable(t, destination, map[string]string{key: oldBody}, tc.custom)
			}
			names, err := destination.List("")
			if want := map[bool]int{false: 1, true: 2}[tc.record]; err != nil || len(names) != want {
				t.Errorf("the destination has %q (%v), want %d objects", names, err, want)
			}
		})
	}
}

// TestArchive_KeyRecordNotKept: a source stays when the destination does not
// keep the record of its key.
func TestArchive_KeyRecordNotKept(t *testing.T) {
	key := longKey(common.MaxKeyLength)
	isRecord := func(name string) bool { return strings.HasSuffix(name, ".key") }
	for name, tc := range map[string]struct {
		destination *archiveStore
		want        error
	}{
		"kept": {&archiveStore{}, nil},
		"refused": {&archiveStore{onPut: func(name string, r io.Reader) (string, error) {
			if isRecord(name) {
				return "", errDestination
			}
			data, err := io.ReadAll(r)
			return string(data), err
		}}, errDestination},
		"changed": {&archiveStore{onPut: func(name string, r io.Reader) (string, error) {
			data, err := io.ReadAll(r)
			if isRecord(name) {
				return strings.ToUpper(string(data)), err
			}
			return string(data), err
		}}, errArchiveNotVerified},
		"not read back": {&archiveStore{onGet: func(name, stored string) (io.Reader, error) {
			if isRecord(name) {
				return nil, common.ErrKeyNotFound
			}
			return strings.NewReader(stored), nil
		}}, errArchiveNotVerified},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), tc.destination)
			if !errors.Is(err, tc.want) {
				t.Errorf("ArchiveIfUnmodified() = %v, want %v", err, tc.want)
			}
			requireSource(t, l, key, tc.want != nil)
		})
	}
}
