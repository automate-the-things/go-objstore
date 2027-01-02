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
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// mockEncrypter implements common.Encrypter for testing
type mockEncrypter struct {
	keyID     string
	algorithm string
}

func (m *mockEncrypter) Encrypt(ctx context.Context, data io.Reader) (io.ReadCloser, error) {
	// Simple encryption: just add a prefix
	content, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	encrypted := append([]byte("ENCRYPTED:"), content...)
	return io.NopCloser(bytes.NewReader(encrypted)), nil
}

func (m *mockEncrypter) Decrypt(ctx context.Context, data io.Reader) (io.ReadCloser, error) {
	// Simple decryption: remove the prefix
	content, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	prefix := []byte("ENCRYPTED:")
	if !bytes.HasPrefix(content, prefix) {
		return nil, errors.New("invalid encrypted data")
	}
	decrypted := bytes.TrimPrefix(content, prefix)
	return io.NopCloser(bytes.NewReader(decrypted)), nil
}

func (m *mockEncrypter) Algorithm() string {
	return m.algorithm
}

func (m *mockEncrypter) KeyID() string {
	return m.keyID
}

// mockEncrypterFactory implements common.EncrypterFactory for testing
type mockEncrypterFactory struct {
	defaultKeyID string
	encrypters   map[string]common.Encrypter
}

func (m *mockEncrypterFactory) DefaultKeyID() string {
	return m.defaultKeyID
}

func (m *mockEncrypterFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = m.defaultKeyID
	}
	if enc, ok := m.encrypters[keyID]; ok {
		return enc, nil
	}
	return nil, errors.New("encrypter not found")
}

func (m *mockEncrypterFactory) Close() error {
	return nil
}

// TestLocalAtRestEncryption tests that data is encrypted at rest and decrypted on read
func TestLocalAtRestEncryption(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()
	testData := []byte("sensitive data")
	key := "test/encrypted-file.txt"

	// Put data (should be encrypted on disk)
	err = storage.Put(key, bytes.NewReader(testData))
	if err != nil {
		t.Fatalf("failed to put data: %v", err)
	}

	// Verify data is encrypted on disk
	diskPath := tmpDir + "/" + key
	diskData, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("failed to read file from disk: %v", err)
	}
	if !bytes.HasPrefix(diskData, []byte("ENCRYPTED:")) {
		t.Error("data on disk should be encrypted")
	}
	if bytes.Equal(diskData, testData) {
		t.Error("plaintext data should not be stored on disk")
	}

	// Get data (should be decrypted)
	reader, err := storage.GetWithContext(ctx, key)
	if err != nil {
		t.Fatalf("failed to get data: %v", err)
	}
	defer reader.Close()

	retrievedData, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("failed to read decrypted data: %v", err)
	}

	if !bytes.Equal(retrievedData, testData) {
		t.Errorf("decrypted data = %s, want %s", string(retrievedData), string(testData))
	}

	// Verify encryption metadata was stored
	metadata, err := storage.GetMetadata(ctx, key)
	if err != nil {
		t.Fatalf("failed to get metadata: %v", err)
	}

	if metadata.Custom["at_rest_encryption_algorithm"] != "AES256-TEST" {
		t.Errorf("at_rest_encryption_algorithm = %s, want AES256-TEST",
			metadata.Custom["at_rest_encryption_algorithm"])
	}
	if metadata.Custom["at_rest_encryption_key_id"] != "key1" {
		t.Errorf("at_rest_encryption_key_id = %s, want key1",
			metadata.Custom["at_rest_encryption_key_id"])
	}
}

// TestLocalWithoutEncryption tests that without encryption factory, data is stored in plaintext
func TestLocalWithoutEncryption(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// No encryption factory set (noop behavior)

	ctx := context.Background()
	testData := []byte("plaintext data")
	key := "test/plaintext-file.txt"

	// Put data
	err = storage.Put(key, bytes.NewReader(testData))
	if err != nil {
		t.Fatalf("failed to put data: %v", err)
	}

	// Verify data is NOT encrypted on disk
	diskPath := tmpDir + "/" + key
	diskData, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("failed to read file from disk: %v", err)
	}
	if !bytes.Equal(diskData, testData) {
		t.Error("data on disk should be plaintext when no encryption is set")
	}

	// Get data
	reader, err := storage.GetWithContext(ctx, key)
	if err != nil {
		t.Fatalf("failed to get data: %v", err)
	}
	defer reader.Close()

	retrievedData, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("failed to read data: %v", err)
	}

	if !bytes.Equal(retrievedData, testData) {
		t.Errorf("retrieved data = %s, want %s", string(retrievedData), string(testData))
	}

	// Verify no encryption metadata
	metadata, err := storage.GetMetadata(ctx, key)
	if err != nil {
		t.Fatalf("failed to get metadata: %v", err)
	}

	if _, exists := metadata.Custom["at_rest_encryption_algorithm"]; exists {
		t.Error("at_rest_encryption_algorithm should not be present without encryption")
	}
	if _, exists := metadata.Custom["at_rest_encryption_key_id"]; exists {
		t.Error("at_rest_encryption_key_id should not be present without encryption")
	}
}

// TestLocalEncryptionRoundtrip tests multiple put/get cycles with encryption
func TestLocalEncryptionRoundtrip(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()

	testCases := []struct {
		key  string
		data string
	}{
		{"test/file1.txt", "first file content"},
		{"test/file2.txt", "second file content"},
		{"test/nested/file3.txt", "nested file content"},
		{"test/special-chars-@#$.txt", "special characters in filename"},
	}

	// Put all files
	for _, tc := range testCases {
		err := storage.Put(tc.key, strings.NewReader(tc.data))
		if err != nil {
			t.Errorf("failed to put %s: %v", tc.key, err)
		}
	}

	// Get and verify all files
	for _, tc := range testCases {
		reader, err := storage.GetWithContext(ctx, tc.key)
		if err != nil {
			t.Errorf("failed to get %s: %v", tc.key, err)
			continue
		}

		retrievedData, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Errorf("failed to read %s: %v", tc.key, err)
			continue
		}

		if string(retrievedData) != tc.data {
			t.Errorf("data mismatch for %s: got %s, want %s",
				tc.key, string(retrievedData), tc.data)
		}
	}
}

// TestSetAtRestEncrypterFactory tests the SetAtRestEncrypterFactory method
func TestSetAtRestEncrypterFactory(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Initially no factory
	if storage.atRestEncrypterFactory != nil {
		t.Error("atRestEncrypterFactory should initially be nil")
	}

	// Set factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	// Verify factory is set
	if storage.atRestEncrypterFactory == nil {
		t.Error("atRestEncrypterFactory should be set")
	}

	// Verify encryption works after setting factory
	testData := []byte("test data")
	key := "test/file.txt"

	err = storage.Put(key, bytes.NewReader(testData))
	if err != nil {
		t.Fatalf("failed to put data: %v", err)
	}

	// Verify data is encrypted on disk
	diskPath := tmpDir + "/" + key
	diskData, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("failed to read file from disk: %v", err)
	}
	if !bytes.HasPrefix(diskData, []byte("ENCRYPTED:")) {
		t.Error("data should be encrypted after setting factory")
	}
}

// TestLocalEncryptionWithMetadata tests encryption with custom metadata
func TestLocalEncryptionWithMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()
	testData := []byte("data with metadata")
	key := "test/metadata-file.txt"

	// Custom metadata
	customMetadata := &common.Metadata{
		ContentType:     "text/plain",
		ContentEncoding: "utf-8",
		Custom: map[string]string{
			"author":  "test-user",
			"version": "1.0",
		},
	}

	// Put with metadata
	err = storage.PutWithMetadata(ctx, key, bytes.NewReader(testData), customMetadata)
	if err != nil {
		t.Fatalf("failed to put with metadata: %v", err)
	}

	// Get metadata
	metadata, err := storage.GetMetadata(ctx, key)
	if err != nil {
		t.Fatalf("failed to get metadata: %v", err)
	}

	// Verify custom metadata preserved
	if metadata.ContentType != "text/plain" {
		t.Errorf("ContentType = %s, want text/plain", metadata.ContentType)
	}
	if metadata.Custom["author"] != "test-user" {
		t.Errorf("author = %s, want test-user", metadata.Custom["author"])
	}
	if metadata.Custom["version"] != "1.0" {
		t.Errorf("version = %s, want 1.0", metadata.Custom["version"])
	}

	// Verify encryption metadata added
	if metadata.Custom["at_rest_encryption_algorithm"] != "AES256-TEST" {
		t.Errorf("at_rest_encryption_algorithm = %s, want AES256-TEST",
			metadata.Custom["at_rest_encryption_algorithm"])
	}
	if metadata.Custom["at_rest_encryption_key_id"] != "key1" {
		t.Errorf("at_rest_encryption_key_id = %s, want key1",
			metadata.Custom["at_rest_encryption_key_id"])
	}

	// Verify data can be decrypted
	reader, err := storage.GetWithContext(ctx, key)
	if err != nil {
		t.Fatalf("failed to get data: %v", err)
	}
	defer reader.Close()

	retrievedData, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("failed to read data: %v", err)
	}

	if !bytes.Equal(retrievedData, testData) {
		t.Errorf("retrieved data = %s, want %s", string(retrievedData), string(testData))
	}
}

// TestLocalEncryptionErrors tests error handling in encryption scenarios
func TestLocalEncryptionErrors(t *testing.T) {
	t.Run("encrypter factory returns error", func(t *testing.T) {
		tmpDir := t.TempDir()
		storage := New().(*Local)
		err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
		if err != nil {
			t.Fatalf("failed to configure storage: %v", err)
		}

		// Factory that returns error
		factory := &mockEncrypterFactory{
			defaultKeyID: "missing-key",
			encrypters:   map[string]common.Encrypter{}, // No encrypters available
		}
		storage.SetAtRestEncrypterFactory(factory)

		ctx := context.Background()
		testData := []byte("test data")
		key := "test/file.txt"

		// Put should fail
		err = storage.PutWithContext(ctx, key, bytes.NewReader(testData))
		if err == nil {
			t.Error("expected error when encrypter factory returns error")
		}
		if !strings.Contains(err.Error(), "failed to get encrypter") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("decryption fails for corrupted data", func(t *testing.T) {
		tmpDir := t.TempDir()
		storage := New().(*Local)
		err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
		if err != nil {
			t.Fatalf("failed to configure storage: %v", err)
		}

		factory := &mockEncrypterFactory{
			defaultKeyID: "key1",
			encrypters: map[string]common.Encrypter{
				"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
			},
		}
		storage.SetAtRestEncrypterFactory(factory)

		// Put valid encrypted data first
		key := "test/file.txt"
		testData := []byte("test data")
		err = storage.Put(key, bytes.NewReader(testData))
		if err != nil {
			t.Fatalf("failed to put data: %v", err)
		}

		// Corrupt the data on disk (remove encryption prefix)
		diskPath := tmpDir + "/" + key
		corruptedData := []byte("CORRUPTED DATA")
		err = os.WriteFile(diskPath, corruptedData, 0600)
		if err != nil {
			t.Fatalf("failed to corrupt data: %v", err)
		}

		// Get should fail during decryption
		ctx := context.Background()
		_, err = storage.GetWithContext(ctx, key)
		if err == nil {
			t.Error("expected error when decrypting corrupted data")
		}
		if !strings.Contains(err.Error(), "decryption failed") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

// TestLocalEncryptionWithDelete tests that encrypted files can be deleted
func TestLocalEncryptionWithDelete(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()
	testData := []byte("data to delete")
	key := "test/delete-file.txt"

	// Put encrypted data
	err = storage.Put(key, bytes.NewReader(testData))
	if err != nil {
		t.Fatalf("failed to put data: %v", err)
	}

	// Verify file exists
	exists, err := storage.Exists(ctx, key)
	if err != nil {
		t.Fatalf("failed to check existence: %v", err)
	}
	if !exists {
		t.Error("file should exist after put")
	}

	// Delete
	err = storage.DeleteWithContext(ctx, key)
	if err != nil {
		t.Fatalf("failed to delete: %v", err)
	}

	// Verify file no longer exists
	exists, err = storage.Exists(ctx, key)
	if err != nil {
		t.Fatalf("failed to check existence: %v", err)
	}
	if exists {
		t.Error("file should not exist after delete")
	}

	// Verify encrypted data file is gone
	diskPath := tmpDir + "/" + key
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Error("encrypted data file should be deleted")
	}

	// Verify metadata file is gone
	metadataPath := diskPath + metadataSuffix
	if _, err := os.Stat(metadataPath); !os.IsNotExist(err) {
		t.Error("metadata file should be deleted")
	}
}

// TestLocalEncryptionWithList tests that encrypted files are listed correctly
func TestLocalEncryptionWithList(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()

	// Put multiple encrypted files
	files := []string{
		"test/file1.txt",
		"test/file2.txt",
		"test/nested/file3.txt",
	}

	for _, key := range files {
		err := storage.Put(key, strings.NewReader("data for "+key))
		if err != nil {
			t.Fatalf("failed to put %s: %v", key, err)
		}
	}

	// List with prefix
	keys, err := storage.ListWithContext(ctx, "test/")
	if err != nil {
		t.Fatalf("failed to list: %v", err)
	}

	if len(keys) != 3 {
		t.Errorf("expected 3 keys, got %d", len(keys))
	}

	// Verify all files are in the list
	keyMap := make(map[string]bool)
	for _, key := range keys {
		keyMap[key] = true
	}

	for _, expectedKey := range files {
		if !keyMap[expectedKey] {
			t.Errorf("expected key %s not found in list", expectedKey)
		}
	}
}

// TestLocalEncryptionWithListOptions tests ListWithOptions with encrypted files
func TestLocalEncryptionWithListOptions(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()

	// Put multiple encrypted files
	files := []string{
		"test/file1.txt",
		"test/file2.txt",
		"test/file3.txt",
	}

	for _, key := range files {
		err := storage.Put(key, strings.NewReader("encrypted data for "+key))
		if err != nil {
			t.Fatalf("failed to put %s: %v", key, err)
		}
	}

	// List with options
	result, err := storage.ListWithOptions(ctx, &common.ListOptions{
		Prefix:     "test/",
		MaxResults: 10,
	})
	if err != nil {
		t.Fatalf("failed to list with options: %v", err)
	}

	if len(result.Objects) != 3 {
		t.Errorf("expected 3 objects, got %d", len(result.Objects))
	}

	// Verify metadata includes encryption info
	for _, obj := range result.Objects {
		if obj.Metadata == nil {
			t.Errorf("metadata should not be nil for %s", obj.Key)
			continue
		}

		if obj.Metadata.Custom["at_rest_encryption_algorithm"] != "AES256-TEST" {
			t.Errorf("at_rest_encryption_algorithm should be AES256-TEST for %s", obj.Key)
		}
		if obj.Metadata.Custom["at_rest_encryption_key_id"] != "key1" {
			t.Errorf("at_rest_encryption_key_id should be key1 for %s", obj.Key)
		}
	}
}

// TestLocalEncryptionContextCancellation tests context cancellation with encryption
func TestLocalEncryptionContextCancellation(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	t.Run("cancelled context on put", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // Cancel immediately

		err := storage.PutWithContext(ctx, "test/file.txt", strings.NewReader("data"))
		if err != context.Canceled {
			t.Errorf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("cancelled context on get", func(t *testing.T) {
		// Put a file first
		err := storage.Put("test/file.txt", strings.NewReader("data"))
		if err != nil {
			t.Fatalf("failed to put: %v", err)
		}

		// Try to get with cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err = storage.GetWithContext(ctx, "test/file.txt")
		if err != context.Canceled {
			t.Errorf("expected context.Canceled, got %v", err)
		}
	})
}

// TestLocalEncryptionLargeFile tests encryption with a larger file
// keyedEncrypter puts the key ID in front of the data and refuses data of
// another key, so a read with the wrong key fails.
type keyedEncrypter struct{ keyID string }

func (e keyedEncrypter) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(e.keyID+":"), data)), nil
}

func (e keyedEncrypter) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	sealed, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	plain, ok := bytes.CutPrefix(sealed, []byte(e.keyID+":"))
	if !ok {
		return nil, errors.New("encrypted with another key")
	}
	return io.NopCloser(bytes.NewReader(plain)), nil
}

func (e keyedEncrypter) Algorithm() string { return "KEYED-TEST" }
func (e keyedEncrypter) KeyID() string     { return e.keyID }

// keyedFactory returns a factory for the key IDs; the first one is the default.
func keyedFactory(keyIDs ...string) *mockEncrypterFactory {
	factory := &mockEncrypterFactory{defaultKeyID: keyIDs[0], encrypters: map[string]common.Encrypter{}}
	for _, id := range keyIDs {
		factory.encrypters[id] = keyedEncrypter{keyID: id}
	}
	return factory
}

// newKeyedStorage returns a store that encrypts with the key "old", and its
// directory.
func newKeyedStorage(t *testing.T) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	storage := New().(*Local)
	if err := storage.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("old"))
	return storage, dir
}

func checkBody(t *testing.T, storage *Local, key, want string) {
	t.Helper()
	r, err := storage.Get(key)
	if err != nil {
		t.Errorf("Get(%q): %v", key, err)
		return
	}
	defer func() { _ = r.Close() }()
	if body, err := io.ReadAll(r); err != nil || string(body) != want {
		t.Errorf("Get(%q) = %q, %v; want %q", key, body, err, want)
	}
}

func checkAtRestKey(t *testing.T, storage *Local, key, want string) {
	t.Helper()
	md, err := storage.GetMetadata(t.Context(), key)
	if err != nil {
		t.Errorf("GetMetadata(%q): %v", key, err)
		return
	}
	algorithm := ""
	if want != "" {
		algorithm = "KEYED-TEST"
	}
	if md.Custom[atRestKeyIDEntry] != want || md.Custom[atRestAlgorithmEntry] != algorithm {
		t.Errorf("the at-rest entries of %q are %v, want the key %q", key, md.Custom, want)
	}
}

// TestLocalAtRestKeyRotation makes another key the default and keeps the old
// one: old objects stay readable and new ones use the new key.
func TestLocalAtRestKeyRotation(t *testing.T) {
	storage, _ := newKeyedStorage(t)
	if err := storage.Put("before", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	if err := storage.Put("after", strings.NewReader("second")); err != nil {
		t.Fatal(err)
	}
	checkBody(t, storage, "before", "first")
	checkAtRestKey(t, storage, "before", "old")
	checkBody(t, storage, "after", "second")
	checkAtRestKey(t, storage, "after", "new")

	if err := storage.Put("before", strings.NewReader("third")); err != nil {
		t.Fatal(err)
	}
	checkBody(t, storage, "before", "third")
	checkAtRestKey(t, storage, "before", "new")
}

// TestLocalAtRestKeyRotationDuringUpload changes the default key between two
// parts of an upload.
func TestLocalAtRestKeyRotationDuringUpload(t *testing.T) {
	storage, _ := newKeyedStorage(t)
	ctx := t.Context()
	id, err := storage.InitiateMultipartUpload(ctx, "big", nil)
	if err != nil {
		t.Fatal(err)
	}
	var parts []common.CompletedPart
	first := strings.Repeat("a", common.MinPartSize)
	for i, body := range []string{first, "tail"} {
		part, err := storage.UploadPart(ctx, "big", id, i+1, strings.NewReader(body), int64(len(body)))
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, common.CompletedPart{PartNumber: i + 1, ETag: part.ETag})
		storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	}
	if err := storage.CompleteMultipartUpload(ctx, "big", id, parts); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	checkAtRestKey(t, storage, "big", "new")
	storage.SetAtRestEncrypterFactory(keyedFactory("newest", "new"))
	checkBody(t, storage, "big", first+"tail")
}

// TestLocalAtRestKeyNotRecorded reads an object that has no sidecar with the
// default key.
func TestLocalAtRestKeyNotRecorded(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "k"+metadataSuffix)); err != nil {
		t.Fatal(err)
	}
	checkBody(t, storage, "k", "body")
}

// TestLocalAtRestKeyUnreadable damages the sidecar that names the key. The
// store then reports an error and does not guess the key.
func TestLocalAtRestKeyUnreadable(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "k"+metadataSuffix), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := storage.Get("k"); err == nil {
		_ = r.Close()
		t.Error("Get reads an object whose key ID cannot be read")
	}
	if err := storage.UpdateMetadata(t.Context(), "k", nil); err == nil {
		t.Error("UpdateMetadata drops a key ID that cannot be read")
	}
}

// TestLocalUpdateMetadataKeepsAtRestKey updates the metadata of an object that
// is encrypted with a key that is no longer the default.
func TestLocalUpdateMetadataKeepsAtRestKey(t *testing.T) {
	foreign := map[string]string{"author": "a", atRestKeyIDEntry: "new", atRestAlgorithmEntry: "other"}
	for name, metadata := range map[string]*common.Metadata{
		"no metadata":        nil,
		"no custom metadata": {ContentType: "text/plain"},
		"entries left out":   {Custom: map[string]string{"author": "a"}},
		"other entries":      {Custom: foreign},
	} {
		t.Run(name, func(t *testing.T) {
			storage, _ := newKeyedStorage(t)
			if err := storage.Put("k", strings.NewReader("body")); err != nil {
				t.Fatal(err)
			}
			storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
			if err := storage.UpdateMetadata(t.Context(), "k", metadata); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			checkAtRestKey(t, storage, "k", "old")
			checkBody(t, storage, "k", "body")
		})
	}
	if foreign[atRestKeyIDEntry] != "new" {
		t.Error("UpdateMetadata changes the map of the caller")
	}

	t.Run("object without a key", func(t *testing.T) {
		storage, _ := newKeyedStorage(t)
		storage.SetAtRestEncrypterFactory(nil)
		if err := storage.Put("k", strings.NewReader("body")); err != nil {
			t.Fatal(err)
		}
		if err := storage.UpdateMetadata(t.Context(), "k", &common.Metadata{Custom: foreign}); err != nil {
			t.Fatalf("UpdateMetadata: %v", err)
		}
		checkAtRestKey(t, storage, "k", "")
		checkBody(t, storage, "k", "body")
	})
}

// newKeyedPair returns two handles on one directory. Both can read the keys "a"
// and "b"; the first encrypts with "a" and the second with "b".
func newKeyedPair(t *testing.T) (a, b *Local, dir string) {
	t.Helper()
	a, dir = newKeyedStorage(t)
	a.SetAtRestEncrypterFactory(keyedFactory("a", "b"))
	b = New().(*Local)
	if err := b.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	b.SetAtRestEncrypterFactory(keyedFactory("b", "a"))
	return a, b, dir
}

// atOnce runs the calls at the same time and reports their errors, except those
// that ignore accepts.
func atOnce(t *testing.T, ignore error, calls ...func() error) {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(calls))
	for i, call := range calls {
		wg.Go(func() {
			<-start
			errs[i] = call()
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil && (ignore == nil || !errors.Is(err, ignore)) {
			t.Fatalf("call %d: %v", i, err)
		}
	}
}

// updateWhile updates the metadata of "k" again and again while write runs.
func updateWhile(t *testing.T, s *Local, write func() error) {
	t.Helper()
	done := make(chan struct{})
	atOnce(t, nil, func() error {
		for {
			select {
			case <-done:
				return nil
			default:
			}
			if err := s.UpdateMetadata(context.Background(), "k", nil); err != nil {
				return err
			}
		}
	}, func() error {
		defer close(done)
		return write()
	})
}

// raceRounds is how often a test repeats two calls that race. The window of a
// wrong order spans the flush of a file, so a few rounds meet it.
const raceRounds = 60

// TestLocalAtRestKeyOfRacingWrites replaces an object through one handle while
// another handle on the directory changes the same object. The sidecar then
// names the key of the body that is left.
func TestLocalAtRestKeyOfRacingWrites(t *testing.T) {
	put := func(s *Local) error { return s.Put("k", strings.NewReader("body")) }
	for name, race := range map[string]func(t *testing.T, a, b *Local){
		"metadata update": func(t *testing.T, a, b *Local) {
			updateWhile(t, a, func() error { return put(b) })
		},
		"overwrite": func(t *testing.T, a, b *Local) {
			atOnce(t, nil, func() error { return put(a) }, func() error { return put(b) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, b, _ := newKeyedPair(t)
			for range raceRounds {
				if err := put(a); err != nil {
					t.Fatal(err)
				}
				race(t, a, b)
				checkBody(t, a, "k", "body")
				if t.Failed() {
					return
				}
			}
		})
	}
}

// TestLocalOverlappingRootsShareLock puts one object at the same time through
// two handles that reach its file by different keys. The sidecar then names the
// key of the body that is left.
func TestLocalOverlappingRootsShareLock(t *testing.T) {
	for name, tc := range map[string]struct{ bRoot, bKey string }{
		"root in a subdirectory": {bRoot: "sub", bKey: "k"},
		"symlinked directory":    {bRoot: ".", bKey: "link/k"},
	} {
		t.Run(name, func(t *testing.T) {
			_, dir := newKeyedStorage(t)
			if err := os.Mkdir(filepath.Join(dir, "sub"), 0o750); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(tc.bKey, "link/") {
				if err := os.Symlink("sub", filepath.Join(dir, "link")); err != nil {
					t.Skipf("no symlinks: %v", err)
				}
			}
			a := openKeyed(t, dir, "a", "b")
			b := openKeyed(t, filepath.Join(dir, tc.bRoot), "b", "a")
			for range raceRounds {
				atOnce(t, nil,
					func() error { return a.Put("sub/k", strings.NewReader("body")) },
					func() error { return b.Put(tc.bKey, strings.NewReader("body")) })
				checkBody(t, a, "sub/k", "body")
				checkBody(t, b, tc.bKey, "body")
				checkFiles(t, filepath.Join(dir, "sub"), "k", "k"+metadataSuffix)
				if t.Failed() {
					return
				}
			}
		})
	}
}

// TestLocalReplacedDirectory removes and makes the directory of an object again
// while a call holds the lock that belongs to the first one. The call then
// starts again with the lock of the new directory.
func TestLocalReplacedDirectory(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	put := func(body string) {
		t.Helper()
		if err := storage.Put("d/k", strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("first")
	root, err := storage.fsRoot()
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	err = retryReplaced(root, "d/k", func(held *objectDir) error {
		if len(seen) == 0 {
			if err := storage.Delete("d/k"); err != nil {
				t.Fatal(err)
			}
			checkFiles(t, dir)
			put("second")
		}
		body, err := root.ReadFile("d/k")
		seen = append(seen, string(body))
		return held.checked(err)
	})
	if want := []string{"old:second", "old:second"}; err != nil || !slices.Equal(seen, want) {
		t.Errorf("the call read %q, %v; want %q", seen, err, want)
	}
	if err := storage.Delete("d/k"); err != nil {
		t.Fatal(err)
	}
	if err := retryReplaced(root, "d/k", func(*objectDir) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the call without a directory returns %v, want ErrNotExist", err)
	}
}

// TestLocalAtRestKeyOfRacingRead reads an object through one handle while the
// other one replaces it with a body of another key.
func TestLocalAtRestKeyOfRacingRead(t *testing.T) {
	a, b, _ := newKeyedPair(t)
	if err := a.Put("k", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		defer close(done)
		for i := range raceRounds {
			if err := []*Local{b, a}[i%2].Put("k", strings.NewReader("body")); err != nil {
				t.Errorf("Put: %v", err)
				return
			}
		}
	})
	defer wg.Wait()
	for {
		select {
		case <-done:
			return
		default:
			checkBody(t, a, "k", "body")
			if t.Failed() {
				return
			}
		}
	}
}

// TestLocalAtRestKeyOfRacingUpload completes an upload while another handle
// updates the metadata of the object that the upload replaces.
func TestLocalAtRestKeyOfRacingUpload(t *testing.T) {
	a, b, _ := newKeyedPair(t)
	ctx := t.Context()
	for range raceRounds {
		if err := a.Put("k", strings.NewReader("body")); err != nil {
			t.Fatal(err)
		}
		id, err := b.InitiateMultipartUpload(ctx, "k", nil)
		if err != nil {
			t.Fatal(err)
		}
		part, err := b.UploadPart(ctx, "k", id, 1, strings.NewReader("upload"), 6)
		if err != nil {
			t.Fatal(err)
		}
		parts := []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}
		updateWhile(t, a, func() error { return b.CompleteMultipartUpload(ctx, "k", id, parts) })
		checkBody(t, a, "k", "upload")
		if t.Failed() {
			return
		}
	}
}

// TestLocalRacingDeleteLeavesNoSidecar deletes an object while another handle
// writes it or its metadata. The body and the sidecar stay or go together.
func TestLocalRacingDeleteLeavesNoSidecar(t *testing.T) {
	for name, write := range map[string]func(*Local) error{
		"overwrite":       func(s *Local) error { return s.Put("k", strings.NewReader("body")) },
		"metadata update": func(s *Local) error { return s.UpdateMetadata(context.Background(), "k", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			a, b, dir := newKeyedPair(t)
			for range raceRounds {
				if err := a.Put("k", strings.NewReader("body")); err != nil {
					t.Fatal(err)
				}
				atOnce(t, common.ErrKeyNotFound, func() error { return write(b) }, func() error { return a.Delete("k") })
				_, bodyErr := os.Stat(filepath.Join(dir, "k"))
				_, sidecarErr := os.Stat(filepath.Join(dir, "k"+metadataSuffix))
				if (bodyErr == nil) != (sidecarErr == nil) {
					t.Fatalf("body: %v; sidecar: %v; want both or neither", bodyErr, sidecarErr)
				}
			}
		})
	}
}

// TestLocalFailedOverwriteKeepsObject overwrites an object with metadata that is
// not valid. The call fails, and the stored object stays readable.
func TestLocalFailedOverwriteKeepsObject(t *testing.T) {
	a, b, dir := newKeyedPair(t)
	if err := a.Put("k", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	invalid := &common.Metadata{Custom: map[string]string{"": "value"}}
	if err := b.PutWithMetadata(t.Context(), "k", strings.NewReader("other"), invalid); err == nil {
		t.Fatal("PutWithMetadata accepts an empty metadata key")
	}
	checkBody(t, a, "k", "body")
	checkAtRestKey(t, a, "k", "a")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("the directory holds %v, want the object and its sidecar", entries)
	}
}

// interruptOverwrite runs write, which replaces the object "k", and leaves dir as
// a process does that stops between the two renames: the new body is stored and
// the stored sidecar is the one of the previous body. The second rename fails
// because a directory has the name of the sidecar while write runs.
func interruptOverwrite(t *testing.T, dir string, write func() error) {
	t.Helper()
	sidecar := filepath.Join(dir, "k"+metadataSuffix)
	aside := filepath.Join(t.TempDir(), "sidecar")
	if err := os.Rename(sidecar, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sidecar, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := write(); err == nil {
		t.Fatal("the overwrite does not report that the sidecar was not replaced")
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, sidecar); err != nil {
		t.Fatal(err)
	}
}

// openKeyed opens a new store on dir. It encrypts with the first key ID and can
// read all of them.
func openKeyed(t *testing.T, dir string, keyIDs ...string) *Local {
	t.Helper()
	storage := New().(*Local)
	if err := storage.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory(keyIDs...))
	return storage
}

// interruptedStore stores "k" with the key "old", interrupts an overwrite of it
// with the key "new", and opens the directory again with a third default key.
func interruptedStore(t *testing.T) (*Local, string) {
	t.Helper()
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	interruptOverwrite(t, dir, func() error {
		return storage.PutWithMetadata(t.Context(), "k", strings.NewReader("second"), &common.Metadata{ContentType: "text/second"})
	})
	return openKeyed(t, dir, "newest", "new", "old"), dir
}

func checkFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, want) {
		t.Errorf("the directory holds %q, want %q", names, want)
	}
}

// TestLocalInterruptedPut reads and changes an object whose overwrite stopped
// between the two renames. The metadata and the key ID are those of the body.
func TestLocalInterruptedPut(t *testing.T) {
	for name, use := range map[string]func(t *testing.T, s *Local, dir string){
		"read": func(t *testing.T, s *Local, _ string) {
			checkBody(t, s, "k", "second")
			checkAtRestKey(t, s, "k", "new")
		},
		"list": func(t *testing.T, s *Local, _ string) {
			result, err := s.ListWithOptions(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Objects) != 1 || result.Objects[0].Key != "k" || result.Objects[0].Metadata.ContentType != "text/second" {
				t.Errorf("the listing is %+v, want only the object with its new metadata", result.Objects)
			}
		},
		"metadata update": func(t *testing.T, s *Local, dir string) {
			if err := s.UpdateMetadata(t.Context(), "k", &common.Metadata{ContentType: "text/third"}); err != nil {
				t.Fatal(err)
			}
			checkBody(t, s, "k", "second")
			checkAtRestKey(t, s, "k", "new")
			if md, err := s.GetMetadata(t.Context(), "k"); err != nil || md.ContentType != "text/third" {
				t.Errorf("GetMetadata = %+v, %v; want the updated content type", md, err)
			}
			checkFiles(t, dir, "k", "k"+metadataSuffix)
		},
		"overwrite": func(t *testing.T, s *Local, dir string) {
			if err := s.Put("k", strings.NewReader("third")); err != nil {
				t.Fatal(err)
			}
			checkBody(t, s, "k", "third")
			checkAtRestKey(t, s, "k", "newest")
			checkFiles(t, dir, "k", "k"+metadataSuffix)
		},
		"second interruption": func(t *testing.T, s *Local, dir string) {
			interruptOverwrite(t, dir, func() error { return s.Put("k", strings.NewReader("third")) })
			s = openKeyed(t, dir, "other", "newest", "new", "old")
			// The sidecar of the first overwrite could not get its place, so the
			// store refused the second overwrite before it changed the object.
			checkBody(t, s, "k", "second")
			checkAtRestKey(t, s, "k", "new")
		},
		"delete with a sidecar that cannot be replaced": func(t *testing.T, s *Local, dir string) {
			sidecar := filepath.Join(dir, "k"+metadataSuffix)
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(sidecar, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := s.Delete("k"); err != nil {
				t.Fatal(err)
			}
			checkFiles(t, dir)
		},
		"delete": func(t *testing.T, s *Local, dir string) {
			if err := s.Delete("k"); err != nil {
				t.Fatal(err)
			}
			checkFiles(t, dir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := interruptedStore(t)
			use(t, s, dir)
		})
	}
}

// TestLocalInterruptedCompletion stops a multipart completion between the two
// renames. A new store reads the object with its key and completes the upload.
func TestLocalInterruptedCompletion(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	ctx := t.Context()
	if err := storage.Put("k", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	id, err := storage.InitiateMultipartUpload(ctx, "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	part, err := storage.UploadPart(ctx, "k", id, 1, strings.NewReader("upload"), 6)
	if err != nil {
		t.Fatal(err)
	}
	parts := []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}
	interruptOverwrite(t, dir, func() error { return storage.CompleteMultipartUpload(ctx, "k", id, parts) })

	storage = openKeyed(t, dir, "newest", "new", "old")
	checkBody(t, storage, "k", "upload")
	checkAtRestKey(t, storage, "k", "new")
	if err := storage.CompleteMultipartUpload(ctx, "k", id, parts); err != nil {
		t.Fatalf("CompleteMultipartUpload again: %v", err)
	}
	checkBody(t, storage, "k", "upload")
	checkAtRestKey(t, storage, "k", "newest")
}

// TestLocalOverwriteStoppedBeforeCommit reads and replaces an object next to the
// files of an overwrite that stopped before the rename of the body.
func TestLocalOverwriteStoppedBeforeCommit(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k", strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	if err := storage.Put("other", strings.NewReader("other")); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{"other": ".tmp-k.body", "other" + metadataSuffix: ".tmp-k.meta"} {
		if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
			t.Fatal(err)
		}
	}
	checkBody(t, storage, "k", "first")
	checkAtRestKey(t, storage, "k", "old")
	if keys, err := storage.List(""); err != nil || !slices.Equal(keys, []string{"k"}) {
		t.Errorf("List = %q, %v; want only the object", keys, err)
	}
	if err := storage.UpdateMetadata(t.Context(), "k", nil); err != nil {
		t.Fatal(err)
	}
	checkBody(t, storage, "k", "first")
	checkAtRestKey(t, storage, "k", "old")
	checkFiles(t, dir, "k", "k"+metadataSuffix)
}

// TestLocalInterruptedPutReplacedElsewhere replaces an object with its sidecar,
// as an earlier version does, after an overwrite that was interrupted. The
// waiting sidecar no longer belongs to the body.
func TestLocalInterruptedPutReplacedElsewhere(t *testing.T) {
	for name, tc := range map[string]struct {
		body     string
		sameTime bool
	}{
		"other size": {body: "replacement"},
		// The body that waits for its sidecar is "new:second".
		"same size and time": {body: "third!", sameTime: true},
	} {
		t.Run(name, func(t *testing.T) {
			storage, dir := interruptedStore(t)
			interrupted, err := os.Stat(filepath.Join(dir, "k"))
			if err != nil {
				t.Fatal(err)
			}
			other, otherDir := newKeyedStorage(t)
			if err := other.Put("k", strings.NewReader(tc.body)); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"k", "k" + metadataSuffix} {
				if err := os.Rename(filepath.Join(otherDir, name), filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.sameTime {
				if err := os.Chtimes(filepath.Join(dir, "k"), time.Time{}, interrupted.ModTime()); err != nil {
					t.Fatal(err)
				}
				replaced, err := os.Stat(filepath.Join(dir, "k"))
				if err != nil {
					t.Fatal(err)
				}
				if replaced.Size() != interrupted.Size() || !replaced.ModTime().Equal(interrupted.ModTime()) {
					t.Fatalf("the bodies differ in size or time: %+v and %+v", interrupted, replaced)
				}
			}
			checkBody(t, storage, "k", tc.body)
			checkAtRestKey(t, storage, "k", "old")
			// The next change of the object drops the sidecar that waits.
			if err := storage.UpdateMetadata(t.Context(), "k", nil); err != nil {
				t.Fatal(err)
			}
			checkBody(t, storage, "k", tc.body)
			checkAtRestKey(t, storage, "k", "old")
			checkFiles(t, dir, "k", "k"+metadataSuffix)
		})
	}
}

// TestLocalFailedCommitLeavesNothing puts an object whose name is a directory
// with objects in it, so the rename of the body fails.
// TestLocalFailedDeleteKeepsAtRestKey deletes an object whose body cannot be
// removed, because a directory with a file in it has its name during the call.
// The object stays readable after the default key changes.
func TestLocalFailedDeleteKeepsAtRestKey(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	body, aside := filepath.Join(dir, "k"), filepath.Join(t.TempDir(), "body")
	if err := os.Rename(body, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(body, "file"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := storage.Delete("k"); err == nil {
		t.Fatal("Delete does not report that the body was not removed")
	}
	if err := os.RemoveAll(body); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, body); err != nil {
		t.Fatal(err)
	}
	storage = openKeyed(t, dir, "new", "old")
	checkBody(t, storage, "k", "body")
	checkAtRestKey(t, storage, "k", "old")
}

// TestLocalSidecarWithoutBody uses a key whose sidecar is left from a delete that
// stopped after it removed the body. The object is gone for every call, and
// another delete or a put clears the sidecar.
func TestLocalSidecarWithoutBody(t *testing.T) {
	for name, use := range map[string]func(t *testing.T, s *Local, dir string){
		"read": func(t *testing.T, s *Local, _ string) {
			if r, err := s.Get("k"); !errors.Is(err, common.ErrKeyNotFound) {
				if err == nil {
					_ = r.Close()
				}
				t.Errorf("Get = %v, want ErrKeyNotFound", err)
			}
			if md, err := s.GetMetadata(t.Context(), "k"); !errors.Is(err, common.ErrMetadataNotFound) {
				t.Errorf("GetMetadata = %+v, %v; want ErrMetadataNotFound", md, err)
			}
			if err := s.UpdateMetadata(t.Context(), "k", nil); !errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("UpdateMetadata = %v, want ErrKeyNotFound", err)
			}
			if result, err := s.ListWithOptions(t.Context(), nil); err != nil || len(result.Objects) != 0 {
				t.Errorf("ListWithOptions = %+v, %v; want no object", result, err)
			}
		},
		"delete": func(t *testing.T, s *Local, dir string) {
			if err := s.Delete("k"); !errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("Delete = %v, want ErrKeyNotFound", err)
			}
			checkFiles(t, dir)
		},
		"put": func(t *testing.T, s *Local, dir string) {
			if err := s.Put("k", strings.NewReader("second")); err != nil {
				t.Fatal(err)
			}
			checkBody(t, s, "k", "second")
			checkAtRestKey(t, s, "k", "new")
			checkFiles(t, dir, "k", "k"+metadataSuffix)
		},
	} {
		t.Run(name, func(t *testing.T) {
			storage, dir := newKeyedStorage(t)
			if err := storage.Put("k", strings.NewReader("first")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "k")); err != nil {
				t.Fatal(err)
			}
			use(t, openKeyed(t, dir, "new", "old"), dir)
		})
	}
}

func TestLocalFailedCommitLeavesNothing(t *testing.T) {
	storage, dir := newKeyedStorage(t)
	if err := storage.Put("k/x", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := storage.Put("k", strings.NewReader("other")); err == nil {
		t.Fatal("Put replaces a directory that holds an object")
	}
	checkFiles(t, dir, "k")
	checkBody(t, storage, "k/x", "body")
}

func TestLocalEncryptionLargeFile(t *testing.T) {
	tmpDir := t.TempDir()
	storage := New().(*Local)
	err := storage.Configure(map[string]string{"path": tmpDir}, noCreds)
	if err != nil {
		t.Fatalf("failed to configure storage: %v", err)
	}

	// Set up encryption factory
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]common.Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"},
		},
	}
	storage.SetAtRestEncrypterFactory(factory)

	ctx := context.Background()
	key := "test/large-file.bin"

	// Create 1MB of data
	largeData := make([]byte, 1024*1024)
	for i := range largeData {
		largeData[i] = byte(i % 256)
	}

	// Put large file
	err = storage.Put(key, bytes.NewReader(largeData))
	if err != nil {
		t.Fatalf("failed to put large file: %v", err)
	}

	// Get and verify
	reader, err := storage.GetWithContext(ctx, key)
	if err != nil {
		t.Fatalf("failed to get large file: %v", err)
	}
	defer reader.Close()

	retrievedData, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("failed to read large file: %v", err)
	}

	if !bytes.Equal(retrievedData, largeData) {
		t.Error("large file data mismatch after encryption/decryption")
	}

	// Verify size in metadata
	metadata, err := storage.GetMetadata(ctx, key)
	if err != nil {
		t.Fatalf("failed to get metadata: %v", err)
	}

	// Note: Size will be larger due to encryption prefix
	if metadata.Size < int64(len(largeData)) {
		t.Errorf("metadata size %d should be >= original size %d", metadata.Size, len(largeData))
	}
}
