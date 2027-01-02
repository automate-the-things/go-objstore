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
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestArchive_EqualTimesOfAnotherStore: a store known to keep its objects
// elsewhere gets the copy, also when it has the key with the same time of
// change. A wrapper that does not tell its store is refused.
func TestArchive_EqualTimesOfAnotherStore(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		wrap func(common.Storage) common.Storage
		want error
	}{
		"store":          {wrap: func(s common.Storage) common.Storage { return s }},
		"encrypted":      {wrap: func(s common.Storage) common.Storage { return common.NewEncryptedStorage(s, rotatedFactory("first")) }},
		"opaque wrapper": {wrap: func(s common.Storage) common.Storage { return silentStore{s} }, want: errArchiveToSelf},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l := openStores(t, dir, 1)[0]
			if err := l.Put(key, strings.NewReader("new")); err != nil {
				t.Fatal(err)
			}
			destination := tc.wrap(memory.New())
			if err := destination.Put(key, strings.NewReader("earlier")); err != nil {
				t.Fatal(err)
			}
			theirs, err := destination.GetMetadata(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			own, err := l.GetMetadata(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			own.LastModified = theirs.LastModified
			sidecar, err := json.Marshal(own)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, key)+metadataSuffix, sidecar, 0600); err != nil {
				t.Fatal(err)
			}
			if own, err = l.GetMetadata(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			if !own.LastModified.Equal(theirs.LastModified) {
				t.Fatalf("times of change %v and %v, want equal ones", own.LastModified, theirs.LastModified)
			}

			if err := l.Archive(key, destination); !errors.Is(err, tc.want) {
				t.Fatalf("Archive() = %v, want %v", err, tc.want)
			}
			want := "new"
			if tc.want != nil {
				want = "earlier"
			}
			reader, err := destination.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()
			if got, err := io.ReadAll(reader); err != nil || string(got) != want {
				t.Errorf("the destination has %q, %v, want %q", got, err, want)
			}
		})
	}
}
