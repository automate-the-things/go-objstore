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

package common

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Test error variables
var (
	errTestInvalidEncryptedData = errors.New("invalid encrypted data")
	errTestEncrypterNotFound    = errors.New("encrypter not found")
	errTestNotFound             = errors.New("not found")
)

// mockEncrypter implements Encrypter for testing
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
		return nil, errTestInvalidEncryptedData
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

// mockEncrypterFactory implements EncrypterFactory for testing
type mockEncrypterFactory struct {
	defaultKeyID string
	encrypters   map[string]Encrypter
}

func (m *mockEncrypterFactory) DefaultKeyID() string {
	return m.defaultKeyID
}

func (m *mockEncrypterFactory) GetEncrypter(keyID string) (Encrypter, error) {
	if enc, ok := m.encrypters[keyID]; ok {
		return enc, nil
	}
	return nil, errTestEncrypterNotFound
}

func (m *mockEncrypterFactory) Close() error {
	return nil
}

// mockStorage implements Storage for testing encrypted storage
type mockUnderlyingStorage struct {
	data     map[string][]byte
	metadata map[string]*Metadata
}

func newMockUnderlyingStorage() *mockUnderlyingStorage {
	return &mockUnderlyingStorage{
		data:     make(map[string][]byte),
		metadata: make(map[string]*Metadata),
	}
}

func (m *mockUnderlyingStorage) Configure(settings map[string]string, _ Credentials) error {
	return nil
}

func (m *mockUnderlyingStorage) Put(key string, data io.Reader) error {
	return m.PutWithContext(context.Background(), key, data)
}

func (m *mockUnderlyingStorage) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	content, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	m.data[key] = content
	m.metadata[key] = &Metadata{Size: int64(len(content))}
	return nil
}

func (m *mockUnderlyingStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *Metadata) error {
	content, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	m.data[key] = content
	m.metadata[key] = metadata
	return nil
}

func (m *mockUnderlyingStorage) Get(key string) (io.ReadCloser, error) {
	return m.GetWithContext(context.Background(), key)
}

func (m *mockUnderlyingStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	data, ok := m.data[key]
	if !ok {
		return nil, errTestNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *mockUnderlyingStorage) GetMetadata(ctx context.Context, key string) (*Metadata, error) {
	metadata, ok := m.metadata[key]
	if !ok {
		return nil, errTestNotFound
	}
	return metadata, nil
}

func (m *mockUnderlyingStorage) UpdateMetadata(ctx context.Context, key string, metadata *Metadata) error {
	if _, ok := m.data[key]; !ok {
		return errTestNotFound
	}
	m.metadata[key] = metadata
	return nil
}

func (m *mockUnderlyingStorage) Delete(key string) error {
	return m.DeleteWithContext(context.Background(), key)
}

func (m *mockUnderlyingStorage) DeleteWithContext(ctx context.Context, key string) error {
	delete(m.data, key)
	delete(m.metadata, key)
	return nil
}

func (m *mockUnderlyingStorage) Exists(ctx context.Context, key string) (bool, error) {
	_, ok := m.data[key]
	return ok, nil
}

func (m *mockUnderlyingStorage) List(prefix string) ([]string, error) {
	return m.ListWithContext(context.Background(), prefix)
}

func (m *mockUnderlyingStorage) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for key := range m.data {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (m *mockUnderlyingStorage) ListWithOptions(ctx context.Context, opts *ListOptions) (*ListResult, error) {
	var objects []*ObjectInfo
	for key := range m.data {
		if opts.Prefix == "" || strings.HasPrefix(key, opts.Prefix) {
			objects = append(objects, &ObjectInfo{
				Key:      key,
				Metadata: m.metadata[key],
			})
		}
	}
	return &ListResult{Objects: objects}, nil
}

func (m *mockUnderlyingStorage) Archive(key string, destination Archiver) error {
	return nil
}

func (m *mockUnderlyingStorage) AddPolicy(policy LifecyclePolicy) error {
	return nil
}

func (m *mockUnderlyingStorage) RemovePolicy(id string) error {
	return nil
}

func (m *mockUnderlyingStorage) GetPolicies() ([]LifecyclePolicy, error) {
	return []LifecyclePolicy{}, nil
}

// Tests

func TestNewEncryptedStorage(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)
	if storage == nil {
		t.Fatal("Expected encrypted storage, got nil")
	}
}

func TestEncryptedStorage_Configure(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)
	err := storage.Configure(map[string]string{"test": "value"}, Credentials{})
	if err != nil {
		t.Errorf("Configure failed: %v", err)
	}
}

func TestEncryptedStorage_PutAndGet(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put encrypted data
	testData := "hello world"
	err := storage.Put("test.txt", strings.NewReader(testData))
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Verify underlying storage has encrypted data
	underlyingData := underlying.data["test.txt"]
	if !bytes.HasPrefix(underlyingData, []byte("ENCRYPTED:")) {
		t.Error("Data in underlying storage should be encrypted")
	}

	// Get decrypted data
	reader, err := storage.Get("test.txt")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	defer func() { _ = reader.Close() }()

	decrypted, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}

	if string(decrypted) != testData {
		t.Errorf("Decrypted data = %s, want %s", string(decrypted), testData)
	}
}

func TestEncryptedStorage_PutWithContext(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	testData := "context test"
	err := storage.PutWithContext(context.Background(), "test.txt", strings.NewReader(testData))
	if err != nil {
		t.Fatalf("PutWithContext failed: %v", err)
	}

	// Verify data was encrypted
	if !bytes.HasPrefix(underlying.data["test.txt"], []byte("ENCRYPTED:")) {
		t.Error("Data should be encrypted")
	}
}

func TestEncryptedStorage_PutWithMetadata(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	metadata := &Metadata{
		ContentType: "text/plain",
		Custom:      map[string]string{"user": "test"},
	}

	testData := "metadata test"
	err := storage.PutWithMetadata(context.Background(), "test.txt", strings.NewReader(testData), metadata)
	if err != nil {
		t.Fatalf("PutWithMetadata failed: %v", err)
	}

	// Verify encryption metadata was added
	storedMetadata := underlying.metadata["test.txt"]
	if storedMetadata.Custom["encryption_algorithm"] != "AES256" {
		t.Error("Encryption algorithm not set in metadata")
	}
	if storedMetadata.Custom["encryption_key_id"] != "key1" {
		t.Error("Encryption key ID not set in metadata")
	}
	// Verify original custom metadata preserved
	if storedMetadata.Custom["user"] != "test" {
		t.Error("Original custom metadata not preserved")
	}
}

func TestEncryptedStorage_GetWithContext(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put data
	testData := "context get test"
	_ = storage.PutWithContext(context.Background(), "test.txt", strings.NewReader(testData))

	// Get with context
	reader, err := storage.GetWithContext(context.Background(), "test.txt")
	if err != nil {
		t.Fatalf("GetWithContext failed: %v", err)
	}
	defer func() { _ = reader.Close() }()

	decrypted, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}

	if string(decrypted) != testData {
		t.Errorf("Decrypted data = %s, want %s", string(decrypted), testData)
	}
}

func TestEncryptedStorage_GetMetadata(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put with metadata
	metadata := &Metadata{ContentType: "text/plain"}
	_ = storage.PutWithMetadata(context.Background(), "test.txt", strings.NewReader("test"), metadata)

	// Get metadata
	retrieved, err := storage.GetMetadata(context.Background(), "test.txt")
	if err != nil {
		t.Fatalf("GetMetadata failed: %v", err)
	}

	if retrieved.ContentType != "text/plain" {
		t.Errorf("ContentType = %s, want text/plain", retrieved.ContentType)
	}
}

func TestEncryptedStorage_UpdateMetadata(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put data
	_ = storage.Put("test.txt", strings.NewReader("test"))

	// Update metadata
	newMetadata := &Metadata{ContentType: "application/json"}
	err := storage.UpdateMetadata(context.Background(), "test.txt", newMetadata)
	if err != nil {
		t.Fatalf("UpdateMetadata failed: %v", err)
	}

	// Verify update
	retrieved, _ := storage.GetMetadata(context.Background(), "test.txt")
	if retrieved.ContentType != "application/json" {
		t.Error("Metadata not updated")
	}
}

func TestEncryptedStorage_Delete(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put data
	_ = storage.Put("test.txt", strings.NewReader("test"))

	// Delete
	err := storage.Delete("test.txt")
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Verify deletion
	_, err = storage.Get("test.txt")
	if err == nil {
		t.Error("Object should be deleted")
	}
}

func TestEncryptedStorage_DeleteWithContext(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put data
	_ = storage.Put("test.txt", strings.NewReader("test"))

	// Delete with context
	err := storage.DeleteWithContext(context.Background(), "test.txt")
	if err != nil {
		t.Fatalf("DeleteWithContext failed: %v", err)
	}
}

func TestEncryptedStorage_Exists(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Check non-existent
	exists, err := storage.Exists(context.Background(), "test.txt")
	if err != nil {
		t.Fatalf("Exists failed: %v", err)
	}
	if exists {
		t.Error("Object should not exist")
	}

	// Put data
	_ = storage.Put("test.txt", strings.NewReader("test"))

	// Check exists
	exists, err = storage.Exists(context.Background(), "test.txt")
	if err != nil {
		t.Fatalf("Exists failed: %v", err)
	}
	if !exists {
		t.Error("Object should exist")
	}
}

func TestEncryptedStorage_List(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put some objects
	storage.Put("logs/app.log", strings.NewReader("log1"))
	storage.Put("logs/error.log", strings.NewReader("log2"))
	storage.Put("data/file.txt", strings.NewReader("data"))

	// List with prefix
	keys, err := storage.List("logs/")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(keys) != 2 {
		t.Errorf("Expected 2 keys with logs/ prefix, got %d", len(keys))
	}
}

func TestEncryptedStorage_ListWithContext(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put objects
	storage.Put("file1.txt", strings.NewReader("data1"))
	storage.Put("file2.txt", strings.NewReader("data2"))

	// List with context
	keys, err := storage.ListWithContext(context.Background(), "")
	if err != nil {
		t.Fatalf("ListWithContext failed: %v", err)
	}

	if len(keys) != 2 {
		t.Errorf("Expected 2 keys, got %d", len(keys))
	}
}

func TestEncryptedStorage_ListWithOptions(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Put objects
	storage.Put("logs/app.log", strings.NewReader("log1"))
	storage.Put("data/file.txt", strings.NewReader("data"))

	// List with options
	result, err := storage.ListWithOptions(context.Background(), &ListOptions{Prefix: "logs/"})
	if err != nil {
		t.Fatalf("ListWithOptions failed: %v", err)
	}

	if len(result.Objects) != 1 {
		t.Errorf("Expected 1 object with logs/ prefix, got %d", len(result.Objects))
	}
}

func TestEncryptedStorage_Archive(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Archive (just pass through)
	err := storage.Archive("test.txt", nil)
	if err != nil {
		t.Errorf("Archive failed: %v", err)
	}
}

func TestEncryptedStorage_LifecyclePolicies(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "key1",
		encrypters: map[string]Encrypter{
			"key1": &mockEncrypter{keyID: "key1", algorithm: "AES256"},
		},
	}

	storage := NewEncryptedStorage(underlying, factory)

	// Add policy
	policy := LifecyclePolicy{ID: "test"}
	err := storage.AddPolicy(policy)
	if err != nil {
		t.Errorf("AddPolicy failed: %v", err)
	}

	// Get policies
	policies, err := storage.GetPolicies()
	if err != nil {
		t.Errorf("GetPolicies failed: %v", err)
	}
	if policies == nil {
		t.Error("Expected policies slice")
	}

	// Remove policy
	err = storage.RemovePolicy("test")
	if err != nil {
		t.Errorf("RemovePolicy failed: %v", err)
	}
}

// keyedEncrypter binds its ciphertext to its key ID, so data decrypts only
// with the key that encrypted it.
type keyedEncrypter struct {
	keyID string
}

func (k *keyedEncrypter) prefix() []byte { return []byte("ENC[" + k.keyID + "]:") }

func (k *keyedEncrypter) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	content, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(append(k.prefix(), content...))), nil
}

func (k *keyedEncrypter) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	content, err := io.ReadAll(data)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(content, k.prefix()) {
		return nil, errTestInvalidEncryptedData
	}
	return io.NopCloser(bytes.NewReader(bytes.TrimPrefix(content, k.prefix()))), nil
}

func (k *keyedEncrypter) Algorithm() string { return "test-keyed" }
func (k *keyedEncrypter) KeyID() string     { return k.keyID }

func newKeyedFactory(defaultKeyID string) *mockEncrypterFactory {
	return &mockEncrypterFactory{
		defaultKeyID: defaultKeyID,
		encrypters: map[string]Encrypter{
			"keyA": &keyedEncrypter{keyID: "keyA"},
			"keyB": &keyedEncrypter{keyID: "keyB"},
		},
	}
}

func readAllString(t *testing.T, s Storage, key string) string {
	t.Helper()
	rc, err := s.GetWithContext(context.Background(), key)
	if err != nil {
		t.Fatalf("GetWithContext(%q): %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return string(got)
}

// TestEncryptedStorage_KeyChange_AllWritePaths is the regression test for
// #226: an object written with key A still decrypts after the default key
// changes to B, whichever write path stored it.
func TestEncryptedStorage_KeyChange_AllWritePaths(t *testing.T) {
	ctx := context.Background()
	writes := map[string]func(s Storage, key string, data io.Reader) error{
		"Put": func(s Storage, key string, data io.Reader) error {
			return s.Put(key, data)
		},
		"PutWithContext": func(s Storage, key string, data io.Reader) error {
			return s.PutWithContext(ctx, key, data)
		},
		"PutWithMetadata": func(s Storage, key string, data io.Reader) error {
			return s.PutWithMetadata(ctx, key, data, &Metadata{ContentType: "text/plain"})
		},
		"PutWithMetadata_nil": func(s Storage, key string, data io.Reader) error {
			return s.PutWithMetadata(ctx, key, data, nil)
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			underlying := newMockUnderlyingStorage()
			const plaintext = "secret written with key A"

			writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
			if err := write(writerA, "obj", bytes.NewReader([]byte(plaintext))); err != nil {
				t.Fatalf("write: %v", err)
			}

			md, err := underlying.GetMetadata(ctx, "obj")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if got := md.Custom["encryption_key_id"]; got != "keyA" {
				t.Errorf("encryption_key_id = %q, want keyA", got)
			}
			if got := md.Custom["encryption_algorithm"]; got != "test-keyed" {
				t.Errorf("encryption_algorithm = %q, want test-keyed", got)
			}

			// The default key changes to B.
			readerB := NewEncryptedStorage(underlying, newKeyedFactory("keyB"))
			if got := readAllString(t, readerB, "obj"); got != plaintext {
				t.Errorf("read after key change = %q, want %q", got, plaintext)
			}
		})
	}
}

// An UpdateMetadata without encryption fields must not drop the key id the
// object was written under: after the default key changes the object still
// decrypts with the original key (#226).
func TestEncryptedStorage_UpdateMetadata_KeepsKeyIDAcrossKeyChange(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()
	const plaintext = "secret written with key A"

	writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	if err := writerA.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte(plaintext)), &Metadata{ContentType: "text/plain"}); err != nil {
		t.Fatalf("write: %v", err)
	}

	update := &Metadata{
		ContentType: "application/json",
		Custom: map[string]string{
			"owner":                "alice",
			"encryption_key_id":    "keyB",
			"encryption_algorithm": "forged",
		},
	}
	if err := writerA.UpdateMetadata(ctx, "obj", update); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if got := update.Custom["encryption_key_id"]; got != "keyB" {
		t.Errorf("caller's metadata modified: encryption_key_id = %q", got)
	}

	md, err := underlying.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md.ContentType != "application/json" || md.Custom["owner"] != "alice" {
		t.Errorf("update not applied: %+v", md)
	}
	if got := md.Custom["encryption_key_id"]; got != "keyA" {
		t.Errorf("encryption_key_id = %q, want keyA", got)
	}
	if got := md.Custom["encryption_algorithm"]; got != "test-keyed" {
		t.Errorf("encryption_algorithm = %q, want test-keyed", got)
	}

	// An update with no custom metadata at all keeps the key id too.
	if err := writerA.UpdateMetadata(ctx, "obj", &Metadata{ContentType: "text/csv"}); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}

	// The default key changes to B.
	readerB := NewEncryptedStorage(underlying, newKeyedFactory("keyB"))
	if got := readAllString(t, readerB, "obj"); got != plaintext {
		t.Errorf("read after update and key change = %q, want %q", got, plaintext)
	}
}

// A nil UpdateMetadata through the wrapper is an empty update: it keeps the
// stored encryption_* entries, so the object still decrypts with its key
// after the default key changes (#243).
func TestEncryptedStorage_UpdateMetadata_NilKeepsKeyID(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()
	const plaintext = "secret written with key A"

	writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	if err := writerA.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte(plaintext)), &Metadata{ContentType: "text/plain"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writerA.UpdateMetadata(ctx, "obj", nil); err != nil {
		t.Fatalf("UpdateMetadata(nil): %v", err)
	}

	md, err := underlying.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md == nil {
		t.Fatal("stored metadata is nil after a nil update")
	}
	if got := md.Custom["encryption_key_id"]; got != "keyA" {
		t.Errorf("encryption_key_id = %q, want keyA", got)
	}

	// The default key changes to B.
	readerB := NewEncryptedStorage(underlying, newKeyedFactory("keyB"))
	if got := readAllString(t, readerB, "obj"); got != plaintext {
		t.Errorf("read after nil update and key change = %q, want %q", got, plaintext)
	}
}

// gatedMetadataStorage stops the first GetMetadata after arm until release
// is closed, so a test can act inside UpdateMetadata's read-then-write.
type gatedMetadataStorage struct {
	*mockUnderlyingStorage
	armed   atomic.Bool
	inGet   chan struct{}
	release chan struct{}
}

func (g *gatedMetadataStorage) GetMetadata(ctx context.Context, key string) (*Metadata, error) {
	if g.armed.CompareAndSwap(true, false) {
		close(g.inGet)
		<-g.release
	}
	return g.mockUnderlyingStorage.GetMetadata(ctx, key)
}

// A put through the wrapper cannot land between UpdateMetadata's read of the
// stored encryption_* entries and its write: the update would otherwise
// write the old key ID over the new one (#243).
func TestEncryptedStorage_UpdateMetadata_SerializedWithPut(t *testing.T) {
	ctx := context.Background()
	gated := &gatedMetadataStorage{
		mockUnderlyingStorage: newMockUnderlyingStorage(),
		inGet:                 make(chan struct{}),
		release:               make(chan struct{}),
	}
	writerA := NewEncryptedStorage(gated, newKeyedFactory("keyA"))
	if err := writerA.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("old")), &Metadata{}); err != nil {
		t.Fatalf("write A: %v", err)
	}

	// The default key is now B; one wrapper serves both calls.
	writerB := NewEncryptedStorage(gated, newKeyedFactory("keyB"))
	gated.armed.Store(true)
	updated := make(chan error, 1)
	go func() {
		updated <- writerB.UpdateMetadata(ctx, "obj", &Metadata{Custom: map[string]string{"owner": "alice"}})
	}()
	<-gated.inGet

	const plaintext = "new, under key B"
	put := make(chan error, 1)
	go func() {
		put <- writerB.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte(plaintext)), &Metadata{})
	}()
	var putErr error
	putDone := false
	select {
	case putErr = <-put:
		putDone = true
		t.Errorf("put finished inside UpdateMetadata's read-then-write")
	case <-time.After(50 * time.Millisecond):
	}
	close(gated.release)
	if err := <-updated; err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if !putDone {
		putErr = <-put
	}
	if putErr != nil {
		t.Fatalf("put B: %v", putErr)
	}

	md, err := gated.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got := md.Custom["encryption_key_id"]; got != "keyB" {
		t.Errorf("encryption_key_id = %q, want keyB", got)
	}
	if got := readAllString(t, writerA, "obj"); got != plaintext {
		t.Errorf("read = %q, want %q", got, plaintext)
	}
}

// "obj" and "./obj" name one local file, so a put through either spelling
// waits for an UpdateMetadata of the other (#243).
func TestEncryptedStorage_UpdateMetadata_SerializedAcrossSpellings(t *testing.T) {
	ctx := context.Background()
	gated := &gatedMetadataStorage{
		mockUnderlyingStorage: newMockUnderlyingStorage(),
		inGet:                 make(chan struct{}),
		release:               make(chan struct{}),
	}
	w := NewEncryptedStorage(gated, newKeyedFactory("keyB"))
	if err := w.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("old")), &Metadata{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	gated.armed.Store(true)
	updated := make(chan error, 1)
	go func() { updated <- w.UpdateMetadata(ctx, "obj", &Metadata{}) }()
	<-gated.inGet

	put := make(chan error, 1)
	go func() { put <- w.PutWithMetadata(ctx, "./obj", bytes.NewReader([]byte("new")), &Metadata{}) }()
	putDone := false
	select {
	case <-put:
		putDone = true
		t.Error("put of ./obj finished inside UpdateMetadata of obj")
	case <-time.After(50 * time.Millisecond):
	}
	close(gated.release)
	if err := <-updated; err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if !putDone {
		if err := <-put; err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	if got := lockName("a//b/../c"); got != "a/c" {
		t.Errorf("lockName = %q, want a/c", got)
	}
}

// TestEncryptedStorage_UpdateMetadata_EncryptionFieldsAnyCase covers #245: the
// encryption_ entries are matched whatever their case, so a caller cannot
// slip in Encryption_key_id (which S3 stores as encryption_key_id), and a
// backend that returns the stored entries in another case still has them
// carried over.
func TestEncryptedStorage_UpdateMetadata_EncryptionFieldsAnyCase(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()

	writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	if err := writerA.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("secret")), &Metadata{}); err != nil {
		t.Fatalf("write: %v", err)
	}

	update := &Metadata{Custom: map[string]string{
		"owner":                "alice",
		"Encryption_key_id":    "keyB",
		"ENCRYPTION_ALGORITHM": "forged",
	}}
	if err := writerA.UpdateMetadata(ctx, "obj", update); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	md, err := underlying.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	want := map[string]string{
		"owner":                "alice",
		"encryption_key_id":    "keyA",
		"encryption_algorithm": "test-keyed",
	}
	if len(md.Custom) != len(want) {
		t.Fatalf("custom metadata = %v, want %v", md.Custom, want)
	}
	for k, v := range want {
		if md.Custom[k] != v {
			t.Errorf("Custom[%q] = %q, want %q", k, md.Custom[k], v)
		}
	}

	// The backend returns the stored entries capitalised: they are still
	// recognised and carried over.
	if err := underlying.UpdateMetadata(ctx, "obj", &Metadata{Custom: map[string]string{
		"Encryption_key_id":    "keyA",
		"Encryption_algorithm": "test-keyed",
	}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := writerA.UpdateMetadata(ctx, "obj", &Metadata{Custom: map[string]string{"owner": "bob"}}); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	md, err = underlying.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md.Custom["Encryption_key_id"] != "keyA" || md.Custom["Encryption_algorithm"] != "test-keyed" || md.Custom["owner"] != "bob" {
		t.Errorf("custom metadata after update = %v", md.Custom)
	}
}

func TestEncryptedStorage_UpdateMetadata_MissingObject(t *testing.T) {
	storage := NewEncryptedStorage(newMockUnderlyingStorage(), newKeyedFactory("keyA"))
	err := storage.UpdateMetadata(context.Background(), "missing", &Metadata{ContentType: "text/plain"})
	if !errors.Is(err, errTestNotFound) {
		t.Errorf("UpdateMetadata on missing object: err = %v, want %v", err, errTestNotFound)
	}
}

// A caller-supplied encryption_key_id (or algorithm) in PutWithMetadata is
// overwritten with the key the object is really encrypted under (#226).
func TestEncryptedStorage_PutWithMetadata_OverwritesCallerKeyID(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()
	const plaintext = "secret written with key A"

	writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	meta := &Metadata{Custom: map[string]string{
		"encryption_key_id":    "keyB",
		"encryption_algorithm": "forged",
	}}
	if err := writerA.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte(plaintext)), meta); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}

	md, err := underlying.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got := md.Custom["encryption_key_id"]; got != "keyA" {
		t.Errorf("encryption_key_id = %q, want keyA", got)
	}
	if got := md.Custom["encryption_algorithm"]; got != "test-keyed" {
		t.Errorf("encryption_algorithm = %q, want test-keyed", got)
	}

	readerB := NewEncryptedStorage(underlying, newKeyedFactory("keyB"))
	if got := readAllString(t, readerB, "obj"); got != plaintext {
		t.Errorf("read after key change = %q, want %q", got, plaintext)
	}
}

// TestEncryptedStorage_MissingKeyID_UsesDefault: an object stored without
// encryption_key_id keeps today's behaviour and decrypts with the default key.
func TestEncryptedStorage_MissingKeyID_UsesDefault(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()
	cipher, err := (&keyedEncrypter{keyID: "keyB"}).Encrypt(ctx, bytes.NewReader([]byte("legacy")))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if err := underlying.PutWithContext(ctx, "legacy", cipher); err != nil {
		t.Fatalf("underlying put: %v", err)
	}

	if got := readAllString(t, NewEncryptedStorage(underlying, newKeyedFactory("keyB")), "legacy"); got != "legacy" {
		t.Errorf("read with default keyB = %q, want legacy", got)
	}

	// With another default key the legacy object does not decrypt, as before.
	if _, err := NewEncryptedStorage(underlying, newKeyedFactory("keyA")).GetWithContext(ctx, "legacy"); err == nil {
		t.Error("read with default keyA: want error, got nil")
	}
}
