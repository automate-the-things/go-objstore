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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// keyedEncrypter marks the data with its key ID and decrypts only data with
// that mark.
type keyedEncrypter struct{ mockEncrypter }

func (k *keyedEncrypter) mark() []byte { return []byte("<" + k.keyID + ">") }

func (k *keyedEncrypter) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(bytes.NewReader(k.mark()), data)), nil
}

func (k *keyedEncrypter) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	content, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	plain, ok := bytes.CutPrefix(content, k.mark())
	if !ok {
		return nil, fmt.Errorf("data is not encrypted with %s", k.keyID)
	}
	return io.NopCloser(bytes.NewReader(plain)), nil
}

// rotatedFactory knows the keys "first" and "second" and encrypts with
// defaultKeyID.
func rotatedFactory(defaultKeyID string) common.EncrypterFactory {
	encrypters := make(map[string]common.Encrypter)
	for _, id := range []string{"first", "second"} {
		encrypters[id] = &keyedEncrypter{mockEncrypter{keyID: id, algorithm: "TEST"}}
	}
	return &mockEncrypterFactory{defaultKeyID: defaultKeyID, encrypters: encrypters}
}

// metadataStore is an archiveStore that also takes and returns metadata. keep,
// when set, changes the custom entries it stores.
type metadataStore struct {
	archiveStore
	metadata map[string]*common.Metadata
	keep     func(custom map[string]string)
	getErr   error
}

func (m *metadataStore) PutWithMetadata(_ context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	if err := m.Put(key, r); err != nil {
		return err
	}
	if m.keep != nil {
		m.keep(metadata.Custom)
	}
	if m.metadata == nil {
		m.metadata = make(map[string]*common.Metadata)
	}
	m.metadata[key] = metadata
	return nil
}

func (m *metadataStore) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	return m.metadata[key], m.getErr
}

// putWithoutMetadataBack takes metadata and has no call that returns it.
type putWithoutMetadataBack struct{ archiveStore }

func (p *putWithoutMetadataBack) PutWithMetadata(_ context.Context, key string, r io.Reader, _ *common.Metadata) error {
	return p.Put(key, r)
}

// putOldWith stores key with body "old" and metadata through store, which
// writes to l, and makes it two days old.
func putOldWith(t *testing.T, store common.Storage, l *Local, key string, metadata *common.Metadata) {
	t.Helper()
	if err := store.PutWithMetadata(t.Context(), key, strings.NewReader("old"), metadata); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, l.path, key, time.Now().Add(-48*time.Hour))
}

// wantPlain checks what store returns for key.
func wantPlain(t *testing.T, store common.Storage, key, want string) {
	t.Helper()
	rc, err := store.GetWithContext(t.Context(), key)
	if err != nil {
		t.Fatalf("GetWithContext(%s): %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	if got, err := io.ReadAll(rc); err != nil || string(got) != want {
		t.Errorf("GetWithContext(%s) = %q, %v; want %q", key, got, err, want)
	}
}

// TestArchive_EncryptedObjectReadableAfterKeyChange: an object archived from an
// encrypted store is decrypted with the key it was written with, also when the
// destination is opened with another default key.
func TestArchive_EncryptedObjectReadableAfterKeyChange(t *testing.T) {
	const key = "logs/a"
	archive := map[string]func(t *testing.T, source common.Storage, l, destination *Local){
		"conditional call through the wrapper": func(t *testing.T, source common.Storage, l, destination *Local) {
			archiver, ok := source.(common.ConditionalArchiver)
			if !ok {
				t.Fatal("the encrypted local store is no ConditionalArchiver")
			}
			if err := archiver.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
				t.Fatal(err)
			}
		},
		"scheduled pass": func(t *testing.T, _ common.Storage, l, destination *Local) {
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())
		},
	}
	for name, run := range archive {
		for _, atRest := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, at rest %v", name, atRest), func(t *testing.T) {
				l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
				if atRest {
					l.SetAtRestEncrypterFactory(atRestFactory())
				}
				source := common.NewEncryptedStorage(l, rotatedFactory("first"))
				putOldWith(t, source, l, key, &common.Metadata{
					ContentType:     "text/plain",
					ContentEncoding: "identity",
					Custom:          map[string]string{"Owner": "ops"},
				})

				run(t, source, l, destination)

				requireSource(t, l, key, false)
				wantPlain(t, common.NewEncryptedStorage(destination, rotatedFactory("second")), passCopyName(t, l, key), "old")
				md, err := destination.GetMetadata(t.Context(), passCopyName(t, l, key))
				if err != nil {
					t.Fatal(err)
				}
				if md.ContentType != "text/plain" || md.ContentEncoding != "identity" {
					t.Errorf("content type %q and encoding %q, want those of the source", md.ContentType, md.ContentEncoding)
				}
				want := map[string]string{"Owner": "ops", "encryption_key_id": "first", "encryption_algorithm": "TEST"}
				if !maps.Equal(md.Custom, want) {
					t.Errorf("custom metadata %v, want %v", md.Custom, want)
				}
			})
		}
	}
}

// TestArchive_AtRestEntriesAreTheDestinations: the copy is sent decrypted, and
// the destination describes its own encryption at rest.
func TestArchive_AtRestEntriesAreTheDestinations(t *testing.T) {
	const key = "logs/a"
	for name, factory := range map[string]common.EncrypterFactory{"plain": nil, "encrypted at rest": rotatedFactory("second")} {
		t.Run(name, func(t *testing.T) {
			l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
			l.SetAtRestEncrypterFactory(rotatedFactory("first"))
			want := map[string]string{}
			if factory != nil {
				destination.SetAtRestEncrypterFactory(factory)
				want = map[string]string{"at_rest_encryption_key_id": "second", "at_rest_encryption_algorithm": "TEST"}
			}
			putOldObject(t, l, key)
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
				t.Fatal(err)
			}
			requireSource(t, l, key, false)
			wantContent(t, destination, passCopyName(t, l, key), "old")
			md, err := destination.GetMetadata(t.Context(), passCopyName(t, l, key))
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(md.Custom, want) {
				t.Errorf("custom metadata %v, want %v", md.Custom, want)
			}
		})
	}
}

// TestArchive_EntryNamedLikeAtRestOnes: a custom entry of the user whose name
// only starts like the two of the store goes with the copy, and the object
// stays when the destination does not keep it.
func TestArchive_EntryNamedLikeAtRestOnes(t *testing.T) {
	const key, entry = "logs/a", "at_rest_encryption_note"
	for name, drops := range map[string]bool{"kept": false, "dropped": true} {
		t.Run(name, func(t *testing.T) {
			l, destination := openStores(t, t.TempDir(), 1)[0], &metadataStore{}
			l.SetAtRestEncrypterFactory(atRestFactory())
			if drops {
				destination.keep = func(custom map[string]string) { delete(custom, entry) }
			}
			putOldWith(t, l, l, key, &common.Metadata{Custom: map[string]string{entry: "checked"}})
			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
			if drops != errors.Is(err, errArchiveNotVerified) || !drops && err != nil {
				t.Errorf("ArchiveIfUnmodified = %v, want errArchiveNotVerified: %v", err, drops)
			}
			requireSource(t, l, key, drops)
			want := map[string]string{entry: "checked"}
			if got := destination.metadata[passCopyName(t, l, key)]; !drops && (got == nil || !maps.Equal(got.Custom, want)) {
				t.Errorf("metadata of the copy = %+v, want the custom entries %v", got, want)
			}
		})
	}
}

// TestArchive_DestinationWithoutMetadataCalls: such a destination would lose
// the metadata of an object, the key ID of an encrypted one and the content
// headers among it, so nothing is copied to it. It still takes an object without
// any.
// noKeyFactory answers as a key store that does not have the key.
type noKeyFactory struct{ mockEncrypterFactory }

func (noKeyFactory) GetEncrypter(string) (common.Encrypter, error) {
	return nil, common.ErrKeyNotFound
}
func (noKeyFactory) DefaultKeyID() string { return "" }
func (noKeyFactory) Close() error         { return nil }

// TestArchive_AtRestKeyNotAvailable: an object another Local encrypted at rest is
// not archived by a store that cannot decrypt it, since the copy would hold the
// encrypted bytes and not the ID of their key. The source stays.
func TestArchive_AtRestKeyNotAvailable(t *testing.T) {
	const key = "logs/a"
	onlySecond := &mockEncrypterFactory{defaultKeyID: "second", encrypters: map[string]common.Encrypter{
		"second": &mockEncrypter{keyID: "second", algorithm: "TEST"},
	}}
	otherKey := &mockEncrypterFactory{defaultKeyID: "second", encrypters: map[string]common.Encrypter{
		"first": &mockEncrypter{keyID: "second", algorithm: "TEST"},
	}}
	for name, factory := range map[string]common.EncrypterFactory{
		"no factory":                       nil,
		"key store without the key":        noKeyFactory{},
		"factory without the key":          onlySecond,
		"factory answers with another key": otherKey,
	} {
		t.Run(name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			writer, l := stores[0], stores[1]
			writer.SetAtRestEncrypterFactory(rotatedFactory("first"))
			if factory != nil {
				l.SetAtRestEncrypterFactory(factory)
			}
			putOldObject(t, writer, key)
			destination := &metadataStore{}

			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errAtRestKey) || revisionGone(err) {
				t.Errorf("ArchiveIfUnmodified = %v, want errAtRestKey", err)
			}
			if err := l.Archive(key, destination); !errors.Is(err, errAtRestKey) {
				t.Errorf("Archive = %v, want errAtRestKey", err)
			}
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())

			requireSource(t, l, key, true)
			wantContent(t, writer, key, "old")
			if len(destination.puts) != 0 {
				t.Errorf("Put for %v, want no copy", destination.puts)
			}
		})
	}
}

// TestArchive_AtRestKeyOfTheObject: the object is decrypted with the key it
// was written with, also when the store now encrypts with another.
func TestArchive_AtRestKeyOfTheObject(t *testing.T) {
	const key = "logs/a"
	for name, archive := range map[string]func(l *Local, seen time.Time, destination common.Archiver) error{
		"ArchiveIfUnmodified": func(l *Local, seen time.Time, destination common.Archiver) error {
			return l.ArchiveIfUnmodified(t.Context(), key, seen, destination)
		},
		"Archive": func(l *Local, _ time.Time, destination common.Archiver) error {
			return l.Archive(key, destination)
		},
	} {
		t.Run(name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			writer, l := stores[0], stores[1]
			writer.SetAtRestEncrypterFactory(rotatedFactory("first"))
			l.SetAtRestEncrypterFactory(rotatedFactory("second"))
			putOldObject(t, writer, key)
			destination := &metadataStore{}

			if err := archive(l, ageOf(t, l, key), destination); err != nil {
				t.Fatal(err)
			}
			if len(destination.puts) != 1 || destination.bodies[destination.puts[0]] != "old" {
				t.Errorf("the destination holds %q, want the decrypted object", destination.bodies)
			}
		})
	}
}

func TestArchive_DestinationWithoutMetadataCalls(t *testing.T) {
	const encrypted, tagged, typed, encoded, plain = "logs/a", "logs/b", "logs/c", "logs/d", "logs/e"
	noCalls, noReturn := &archiveStore{}, &putWithoutMetadataBack{}
	for name, tc := range map[string]struct {
		destination common.Archiver
		stored      *archiveStore
	}{
		"only Put":               {noCalls, noCalls},
		"no metadata given back": {noReturn, &noReturn.archiveStore},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldWith(t, common.NewEncryptedStorage(l, rotatedFactory("first")), l, encrypted, nil)
			putOldWith(t, l, l, tagged, &common.Metadata{Custom: map[string]string{"owner": "ops"}})
			putOldWith(t, l, l, typed, &common.Metadata{ContentType: "text/plain"})
			putOldWith(t, l, l, encoded, &common.Metadata{ContentEncoding: "gzip"})
			putOldWith(t, l, l, plain, nil)

			for _, key := range []string{encrypted, tagged, typed, encoded} {
				err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), tc.destination)
				if !errors.Is(err, errArchiveMetadata) || errors.Is(err, errArchiveNotVerified) || errors.Is(err, common.ErrNotSupported) {
					t.Errorf("ArchiveIfUnmodified(%s) = %v, want errArchiveMetadata only", key, err)
				}
				requireSource(t, l, key, true)
			}
			if len(tc.stored.puts) != 0 {
				t.Errorf("Put for %v, want no copy", tc.stored.puts)
			}

			if err := l.ArchiveIfUnmodified(t.Context(), plain, ageOf(t, l, plain), tc.destination); err != nil {
				t.Errorf("ArchiveIfUnmodified(plain) = %v", err)
			}
			requireSource(t, l, plain, false)
			if got := tc.stored.bodies[passCopyName(t, l, plain)]; got != "old" {
				t.Errorf("archived %q, want %q", got, "old")
			}
		})
	}
}

// TestLifecycle_ArchiveKeepsSourceUnlessMetadataIsKept: a pass leaves the
// objects with custom metadata of a policy whose destination would lose it, says
// so once, and archives the policy's other object.
func TestLifecycle_ArchiveKeepsSourceUnlessMetadataIsKept(t *testing.T) {
	// The plain object comes last: the others do not end the walk.
	const tagged, encrypted, plain = "logs/a", "logs/b", "logs/c"
	l := openStores(t, t.TempDir(), 1)[0]
	recorder := newPassRecorder()
	l.SetLogger(recorder)
	putOldWith(t, l, l, tagged, &common.Metadata{Custom: map[string]string{"owner": "ops"}})
	putOldWith(t, common.NewEncryptedStorage(l, rotatedFactory("first")), l, encrypted, nil)
	putOldObject(t, l, plain)
	destination := &archiveStore{}
	mustAddPolicy(t, l, archivePolicy(destination))

	l.processLifecycle(t.Context())

	requireSource(t, l, tagged, true)
	requireSource(t, l, encrypted, true)
	requireSource(t, l, plain, false)
	copyName := passCopyName(t, l, plain)
	if len(destination.puts) != 1 || destination.puts[0] != copyName || destination.bodies[copyName] != "old" {
		t.Errorf("Put for %v with %v, want only %s with %q", destination.puts, destination.bodies, copyName, "old")
	}
	if len(recorder.errors) != 0 {
		t.Errorf("errors logged: %v, want none", recorder.errors)
	}
	if len(recorder.warnings) != 1 {
		t.Fatalf("warnings logged: %v, want one for the policy", recorder.warnings)
	}
	if got := recorder.warnings[0]; got["policy_id"] != "archive-logs" || got[fieldKey] != tagged {
		t.Errorf("warning %v, want the policy and its first object with custom metadata", got)
	}

	// The next pass says it again.
	l.processLifecycle(t.Context())
	if len(recorder.warnings) != 2 || len(destination.puts) != 1 {
		t.Errorf("after the second pass: %d warnings and Put for %v, want 2 and no new copy", len(recorder.warnings), destination.puts)
	}
}

// TestArchive_MetadataReadBack: the source goes only when the destination gives
// back every custom entry. Another case of a name is accepted, except for the
// entries the encrypted store looks up.
func TestArchive_MetadataReadBack(t *testing.T) {
	const key = "logs/a"
	rename := func(from, to string) func(map[string]string) {
		return func(custom map[string]string) {
			custom[to] = custom[from]
			delete(custom, from)
		}
	}
	tests := map[string]struct {
		destination *metadataStore
		archived    bool
	}{
		"kept":                      {&metadataStore{}, true},
		"entry added":               {&metadataStore{keep: func(c map[string]string) { c["added"] = "x" }}, true},
		"name in another case":      {&metadataStore{keep: rename("Owner", "owner")}, true},
		"all entries lost":          {&metadataStore{keep: func(c map[string]string) { clear(c) }}, false},
		"owner lost":                {&metadataStore{keep: func(c map[string]string) { delete(c, "Owner") }}, false},
		"key ID lost":               {&metadataStore{keep: func(c map[string]string) { delete(c, "encryption_key_id") }}, false},
		"key ID replaced":           {&metadataStore{keep: func(c map[string]string) { c["encryption_key_id"] = "second" }}, false},
		"key ID in another case":    {&metadataStore{keep: rename("encryption_key_id", "Encryption_key_id")}, false},
		"metadata cannot be read":   {&metadataStore{getErr: errDestination}, false},
		"metadata reported missing": {&metadataStore{getErr: common.ErrKeyNotFound}, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldWith(t, common.NewEncryptedStorage(l, rotatedFactory("first")), l, key,
				&common.Metadata{Custom: map[string]string{"Owner": "ops"}})

			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), tc.destination)
			if tc.archived && err != nil {
				t.Errorf("ArchiveIfUnmodified() = %v", err)
			}
			if !tc.archived && (!errors.Is(err, errArchiveNotVerified) || errors.Is(err, common.ErrKeyNotFound)) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified only", err)
			}
			requireSource(t, l, key, !tc.archived)
		})
	}
}

// TestArchive_MetadataNamesDifferInCase: every entry of the object needs one of
// its own at the destination, also when two names differ in case only.
func TestArchive_MetadataNamesDifferInCase(t *testing.T) {
	const key = "logs/a"
	lower := func(custom map[string]string) {
		for name, value := range maps.Clone(custom) {
			delete(custom, name)
			custom[strings.ToLower(name)] = value
		}
	}
	tests := map[string]struct {
		custom   map[string]string
		keep     func(map[string]string)
		archived bool
	}{
		"equal values, one kept":  {map[string]string{"Owner": "ops", "owner": "ops"}, lower, false},
		"equal values, none kept": {map[string]string{"Owner": "ops", "OWNER": "ops"}, lower, false},
		"equal values, both kept": {map[string]string{"Owner": "ops", "owner": "ops"}, nil, true},
		"both in another case": {map[string]string{"Owner": "ops", "OWNER": "dev"}, func(custom map[string]string) {
			clear(custom)
			custom["owner"], custom["oWNER"] = "ops", "dev"
		}, true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldWith(t, l, l, key, &common.Metadata{Custom: tc.custom})

			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), &metadataStore{keep: tc.keep})
			if tc.archived && err != nil {
				t.Errorf("ArchiveIfUnmodified() = %v", err)
			}
			if !tc.archived && !errors.Is(err, errArchiveNotVerified) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified", err)
			}
			requireSource(t, l, key, !tc.archived)
		})
	}
}

// TestArchive_NoMetadataAtDestination: an object without custom entries needs
// none from the destination, whatever its metadata call answers.
func TestArchive_NoMetadataAtDestination(t *testing.T) {
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, "logs/a")
	destination := &metadataStore{getErr: common.ErrNotSupported}
	if err := l.ArchiveIfUnmodified(t.Context(), "logs/a", ageOf(t, l, "logs/a"), destination); err != nil {
		t.Fatal(err)
	}
	requireSource(t, l, "logs/a", false)
}
