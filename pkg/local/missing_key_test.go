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
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// loseKey makes "new" the default key. The factory then returns neither an
// encrypter nor an error for the key "old".
func loseKey(store *Local) {
	factory := keyedFactory("new")
	factory.encrypters["old"] = nil
	store.SetAtRestEncrypterFactory(factory)
}

// An object whose key has no encrypter is not returned as it is stored.
func TestGetWithoutEncrypterForRecordedKey(t *testing.T) {
	store, _ := newKeyedStorage(t)
	t.Cleanup(store.Close)
	require.NoError(t, store.Put("a", strings.NewReader(oldContent)))
	loseKey(store)

	body, err := store.Get("a")
	require.ErrorIs(t, err, errNoKey)
	assert.Nil(t, body)

	require.NoError(t, store.Put("b", strings.NewReader(newContent)))
	requireContent(t, store, "b", newContent)
}

// An encrypter without a key ID still records its algorithm, so its objects
// are known to be encrypted.
func TestGetWithoutEncrypterForUnnamedKey(t *testing.T) {
	store, _ := newKeyedStorage(t)
	t.Cleanup(store.Close)
	factory := &mockEncrypterFactory{encrypters: map[string]common.Encrypter{"": keyedEncrypter{}}}
	store.SetAtRestEncrypterFactory(factory)
	require.NoError(t, store.Put("a", strings.NewReader(oldContent)))
	requireContent(t, store, "a", oldContent)

	factory.encrypters[""] = nil
	_, err := store.Get("a")
	require.ErrorIs(t, err, errNoKey)
}

// A completion with a part whose key has no encrypter fails. It stores nothing
// and keeps the upload, which completes when the key is back.
func TestCompleteWithoutEncrypterForPartKey(t *testing.T) {
	store, _ := newKeyedStorage(t)
	t.Cleanup(store.Close)
	id, part := startUpload(t, store, "a", oldContent)
	parts := []common.CompletedPart{part}
	loseKey(store)

	require.ErrorIs(t, store.CompleteMultipartUpload(t.Context(), "a", id, parts), errNoKey)
	_, err := store.Get("a")
	require.ErrorIs(t, err, common.ErrKeyNotFound)

	store.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), "a", id, parts))
	requireContent(t, store, "a", oldContent)
}

// passThrough returns the content as it is.
type passThrough struct{ noEncryption }

func (passThrough) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(data), nil
}

func (passThrough) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(data), nil
}

// The record of a part from an earlier version says that the part is encrypted, and
// names neither an algorithm nor a key. When the default encrypter does not encrypt,
// the completion fails, stores nothing and keeps the upload.
func TestCompleteOldPartWithoutEncryption(t *testing.T) {
	store, _ := newKeyedStorage(t)
	t.Cleanup(store.Close)
	id, part := startUpload(t, store, "a", oldContent)
	root, err := store.fsRoot()
	require.NoError(t, err)
	dir := filepath.Join(store.stagingPath(), id)
	record, ok := loadPart(root, dir, 1)
	require.True(t, ok)
	require.True(t, record.Encrypted)
	record.Algorithm, record.KeyID = "", ""
	require.NoError(t, writeJSONAtomic(root, partRecordPath(dir, 1), record))
	parts := []common.CompletedPart{part}
	factory := keyedFactory("new")
	factory.encrypters["new"] = passThrough{}
	store.SetAtRestEncrypterFactory(factory)

	require.ErrorIs(t, store.CompleteMultipartUpload(t.Context(), "a", id, parts), errNoKey)
	_, err = store.Get("a")
	require.ErrorIs(t, err, common.ErrKeyNotFound)

	store.SetAtRestEncrypterFactory(keyedFactory("old"))
	require.NoError(t, store.CompleteMultipartUpload(t.Context(), "a", id, parts))
	requireContent(t, store, "a", oldContent)
}
