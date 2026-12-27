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

// TestArchive_LongKeyCannotBeKept: an object with a long key stays when its
// copy could not tell the key.
func TestArchive_LongKeyCannotBeKept(t *testing.T) {
	key := longKey(common.MaxKeyLength)
	t.Run("destination without metadata", func(t *testing.T) {
		l, destination := openStores(t, t.TempDir(), 1)[0], &archiveStore{}
		putOldObject(t, l, key)
		if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errArchiveMetadata) {
			t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveMetadata", err)
		}
		requireSource(t, l, key, true)
		if len(destination.puts) != 0 {
			t.Errorf("Put for %v, want none", destination.puts)
		}
	})
	t.Run("object with the entry", func(t *testing.T) {
		l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
		put := func(value string) error {
			if err := l.PutWithMetadata(t.Context(), key, strings.NewReader(oldBody),
				&common.Metadata{Custom: map[string]string{"Archived_Key_Base64": value}}); err != nil {
				t.Fatal(err)
			}
			return l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
		}
		if err := put("of the user"); !errors.Is(err, errArchiveMetadata) {
			t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveMetadata", err)
		}
		requireSource(t, l, key, true)
		// The entry of a copy that was put back under its key has the same value.
		if err := put(base64.StdEncoding.EncodeToString([]byte(key))); err != nil {
			t.Errorf("ArchiveIfUnmodified() of a restored object = %v", err)
		}
		requireSource(t, l, key, false)
	})
}
