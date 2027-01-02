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
	"testing"
)

// errClose is returned by errorCloseReadCloser.Close to drive the error
// branch inside readCloser.Close.
var errClose = errors.New("close error")

// errorCloseReadCloser wraps an io.Reader and returns an error from Close.
type errorCloseReadCloser struct {
	io.Reader
}

func (e *errorCloseReadCloser) Close() error { return errClose }

// errEncrypter returns errors from Encrypt or Decrypt.
type errEncrypter struct {
	encryptErr error
	decryptErr error
	keyID      string
	algorithm  string
}

func (e *errEncrypter) Encrypt(_ context.Context, _ io.Reader) (io.ReadCloser, error) {
	if e.encryptErr != nil {
		return nil, e.encryptErr
	}
	return io.NopCloser(bytes.NewReader([]byte("ENCRYPTED:data"))), nil
}

func (e *errEncrypter) Decrypt(_ context.Context, _ io.Reader) (io.ReadCloser, error) {
	if e.decryptErr != nil {
		return nil, e.decryptErr
	}
	return io.NopCloser(bytes.NewReader([]byte("data"))), nil
}

func (e *errEncrypter) Algorithm() string { return e.algorithm }
func (e *errEncrypter) KeyID() string     { return e.keyID }

// errEncrypterFactory returns an error from GetEncrypter for a specific key.
type errEncrypterFactory struct {
	defaultKeyID  string
	getErr        error
	goodEncrypter Encrypter
}

func (f *errEncrypterFactory) DefaultKeyID() string { return f.defaultKeyID }

func (f *errEncrypterFactory) GetEncrypter(keyID string) (Encrypter, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.goodEncrypter, nil
}

func (f *errEncrypterFactory) Close() error { return nil }

// erroringStorage is a Storage that returns errors from selected operations.
type erroringStorage struct {
	*mockUnderlyingStorage
	getErr        error
	putErr        error
	putMetaErr    error
	getMetaErr    error
	getMetaResult *Metadata
}

func (s *erroringStorage) GetWithContext(_ context.Context, _ string) (io.ReadCloser, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.mockUnderlyingStorage.GetWithContext(context.Background(), "")
}

func (s *erroringStorage) GetMetadata(_ context.Context, _ string) (*Metadata, error) {
	if s.getMetaErr != nil {
		return nil, s.getMetaErr
	}
	return s.getMetaResult, nil
}

func (s *erroringStorage) PutWithContext(_ context.Context, _ string, _ io.Reader) error {
	if s.putErr != nil {
		return s.putErr
	}
	return nil
}

func (s *erroringStorage) PutWithMetadata(_ context.Context, _ string, _ io.Reader, _ *Metadata) error {
	if s.putMetaErr != nil {
		return s.putMetaErr
	}
	return nil
}

// TestReadCloser_Close_ErrorPropagation verifies that readCloser.Close
// returns the first error it encounters and continues closing the rest.
func TestReadCloser_Close_ErrorPropagation(t *testing.T) {
	// Two closers: first errors, second is a NopCloser. Close must return
	// the first error.
	rc := &readCloser{
		Reader: strings.NewReader("data"),
		closes: []io.Closer{
			&errorCloseReadCloser{Reader: strings.NewReader("x")},
			io.NopCloser(strings.NewReader("y")),
		},
	}
	err := rc.Close()
	if !errors.Is(err, errClose) {
		t.Errorf("Close() = %v, want errClose", err)
	}
}

// TestReadCloser_Close_MultipleErrors verifies that readCloser.Close
// returns only the first error even when multiple closers fail.
func TestReadCloser_Close_MultipleErrors(t *testing.T) {
	rc := &readCloser{
		Reader: strings.NewReader("data"),
		closes: []io.Closer{
			&errorCloseReadCloser{Reader: strings.NewReader("a")},
			&errorCloseReadCloser{Reader: strings.NewReader("b")},
		},
	}
	err := rc.Close()
	if !errors.Is(err, errClose) {
		t.Errorf("Close() = %v, want errClose", err)
	}
}

// TestEncryptedStorage_PutWithContext_GetEncrypterError verifies that
// PutWithContext propagates an error returned by GetEncrypter.
func TestEncryptedStorage_PutWithContext_GetEncrypterError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	errGet := errors.New("key not found")
	factory := &errEncrypterFactory{
		defaultKeyID: "missing",
		getErr:       errGet,
	}
	storage := NewEncryptedStorage(underlying, factory)

	err := storage.PutWithContext(context.Background(), "k", strings.NewReader("data"))
	if !errors.Is(err, errGet) {
		t.Errorf("PutWithContext() error = %v, want %v", err, errGet)
	}
}

// TestEncryptedStorage_PutWithContext_EncryptError verifies that
// PutWithContext propagates an error returned by Encrypt.
func TestEncryptedStorage_PutWithContext_EncryptError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	errEnc := errors.New("encrypt failed")
	factory := &errEncrypterFactory{
		defaultKeyID: "k1",
		goodEncrypter: &errEncrypter{
			encryptErr: errEnc,
			keyID:      "k1",
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	err := storage.PutWithContext(context.Background(), "k", strings.NewReader("data"))
	if !errors.Is(err, errEnc) {
		t.Errorf("PutWithContext() error = %v, want %v", err, errEnc)
	}
}

// TestEncryptedStorage_PutWithMetadata_GetEncrypterError verifies that
// PutWithMetadata propagates an error returned by GetEncrypter.
func TestEncryptedStorage_PutWithMetadata_GetEncrypterError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	errGet := errors.New("factory error")
	factory := &errEncrypterFactory{
		defaultKeyID: "missing",
		getErr:       errGet,
	}
	storage := NewEncryptedStorage(underlying, factory)

	meta := &Metadata{Custom: map[string]string{"x": "y"}}
	err := storage.PutWithMetadata(context.Background(), "k", strings.NewReader("data"), meta)
	if !errors.Is(err, errGet) {
		t.Errorf("PutWithMetadata() error = %v, want %v", err, errGet)
	}
}

// TestEncryptedStorage_PutWithMetadata_NilCustom verifies that
// PutWithMetadata initialises metadata.Custom when it is nil.
func TestEncryptedStorage_PutWithMetadata_NilCustom(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "k1",
		encrypters: map[string]Encrypter{
			"k1": &mockEncrypter{keyID: "k1", algorithm: "AES256"},
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	// Pass metadata with nil Custom — code must initialise it.
	meta := &Metadata{}
	err := storage.PutWithMetadata(context.Background(), "k", strings.NewReader("hello"), meta)
	if err != nil {
		t.Fatalf("PutWithMetadata() unexpected error: %v", err)
	}

	stored := underlying.metadata["k"]
	if stored == nil || stored.Custom == nil {
		t.Fatal("metadata.Custom was not initialised")
	}
	if stored.Custom["encryption_key_id"] != "k1" {
		t.Errorf("encryption_key_id = %q, want k1", stored.Custom["encryption_key_id"])
	}
}

// TestEncryptedStorage_GetWithContext_GetEncrypterError verifies that
// GetWithContext closes the encrypted reader and propagates a GetEncrypter
// error encountered after the underlying read succeeded.
func TestEncryptedStorage_GetWithContext_GetEncrypterError(t *testing.T) {
	// Pre-populate underlying with raw data so GetWithContext can read it.
	underlying := newMockUnderlyingStorage()
	underlying.data["k"] = []byte("raw")
	underlying.metadata["k"] = &Metadata{}

	errGet := errors.New("encrypter unavailable")
	factory := &errEncrypterFactory{
		defaultKeyID: "k1",
		getErr:       errGet,
	}
	storage := NewEncryptedStorage(underlying, factory)

	_, err := storage.GetWithContext(context.Background(), "k")
	if !errors.Is(err, errGet) {
		t.Errorf("GetWithContext() error = %v, want %v", err, errGet)
	}
}

// TestEncryptedStorage_PutWithMetadata_EncryptError verifies that
// PutWithMetadata propagates an error returned by Encrypt.
func TestEncryptedStorage_PutWithMetadata_EncryptError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	errEnc := errors.New("encrypt failed")
	factory := &errEncrypterFactory{
		defaultKeyID: "k1",
		goodEncrypter: &errEncrypter{
			encryptErr: errEnc,
			keyID:      "k1",
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	meta := &Metadata{}
	err := storage.PutWithMetadata(context.Background(), "k", strings.NewReader("data"), meta)
	if !errors.Is(err, errEnc) {
		t.Errorf("PutWithMetadata() error = %v, want %v", err, errEnc)
	}
}

// TestEncryptedStorage_GetWithContext_GetError verifies that GetWithContext
// returns an error when the underlying Get fails.
func TestEncryptedStorage_GetWithContext_GetError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "k1",
		encrypters: map[string]Encrypter{
			"k1": &mockEncrypter{keyID: "k1", algorithm: "AES256"},
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	// "missing" key was never stored.
	_, err := storage.GetWithContext(context.Background(), "missing")
	if err == nil {
		t.Error("GetWithContext() expected error for missing key, got nil")
	}
}

// TestEncryptedStorage_GetWithContext_KeyFromMetadata verifies that
// GetWithContext reads the encryption key ID from object metadata when it is
// present.
func TestEncryptedStorage_GetWithContext_KeyFromMetadata(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	factory := &mockEncrypterFactory{
		defaultKeyID: "k1",
		encrypters: map[string]Encrypter{
			"k1": &mockEncrypter{keyID: "k1", algorithm: "AES256"},
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	// PutWithMetadata stores encryption_key_id in the custom metadata, which
	// GetWithContext will find and use.
	meta := &Metadata{}
	if err := storage.PutWithMetadata(context.Background(), "k", strings.NewReader("hello"), meta); err != nil {
		t.Fatalf("PutWithMetadata() failed: %v", err)
	}

	reader, err := storage.GetWithContext(context.Background(), "k")
	if err != nil {
		t.Fatalf("GetWithContext() failed: %v", err)
	}
	defer func() { _ = reader.Close() }()

	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() failed: %v", err)
	}
	if string(data) != "hello" {
		t.Errorf("decrypted = %q, want %q", data, "hello")
	}
}

// Metadata naming a key id the factory does not know fails the read; it
// never falls back to the default key (#226).
func TestEncryptedStorage_GetWithContext_UnknownKeyID_NoFallback(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()

	writerA := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	if err := writerA.PutWithMetadata(ctx, "obj", strings.NewReader("secret"), nil); err != nil {
		t.Fatalf("PutWithMetadata() failed: %v", err)
	}

	// keyA is gone; only the default key B is known.
	onlyB := &mockEncrypterFactory{
		defaultKeyID: "keyB",
		encrypters:   map[string]Encrypter{"keyB": &keyedEncrypter{keyID: "keyB"}},
	}
	reader, err := NewEncryptedStorage(underlying, onlyB).GetWithContext(ctx, "obj")
	if err == nil {
		_ = reader.Close()
		t.Fatal("GetWithContext() succeeded, want an error for the unknown key id")
	}
	if !errors.Is(err, errTestEncrypterNotFound) {
		t.Errorf("GetWithContext() err = %v, want %v", err, errTestEncrypterNotFound)
	}
}

// TestEncryptedStorage_GetWithContext_DecryptError verifies that
// GetWithContext closes the encrypted reader and propagates a Decrypt error.
func TestEncryptedStorage_GetWithContext_DecryptError(t *testing.T) {
	underlying := newMockUnderlyingStorage()
	// Store raw bytes — the mock encrypter expects "ENCRYPTED:" prefix for
	// Decrypt, so raw bytes will cause the decrypt error we want.
	underlying.data["k"] = []byte("not-encrypted-data")
	underlying.metadata["k"] = &Metadata{}

	factory := &mockEncrypterFactory{
		defaultKeyID: "k1",
		encrypters: map[string]Encrypter{
			"k1": &mockEncrypter{keyID: "k1", algorithm: "AES256"},
		},
	}
	storage := NewEncryptedStorage(underlying, factory)

	_, err := storage.GetWithContext(context.Background(), "k")
	if !errors.Is(err, errTestInvalidEncryptedData) {
		t.Errorf("GetWithContext() error = %v, want errTestInvalidEncryptedData", err)
	}
}

// lookupStorage is a Storage whose GetMetadata answers with a fixed record and
// error; every other call goes to the wrapped storage.
type lookupStorage struct {
	Storage
	metadata *Metadata
	err      error
}

func (s *lookupStorage) GetMetadata(context.Context, string) (*Metadata, error) {
	return s.metadata, s.err
}

// TestEncryptedStorage_GetWithContext_MetadataLookup checks which key a read
// uses: the default key only when the metadata was read and names no key. The
// stored object is encrypted with the default key, so a read that ignores a
// failed lookup succeeds.
func TestEncryptedStorage_GetWithContext_MetadataLookup(t *testing.T) {
	ctx := context.Background()
	errLookup := errors.New("metadata lookup failed")
	for name, tc := range map[string]struct {
		metadata *Metadata
		err      error
		want     error
	}{
		"read failed":     {nil, errLookup, errLookup},
		"canceled":        {nil, context.Canceled, context.Canceled},
		"record missing":  {nil, ErrMetadataNotFound, ErrInternal},
		"key not found":   {nil, ErrKeyNotFound, ErrInternal},
		"no record":       {nil, nil, ErrInternal},
		"record, no key":  {&Metadata{}, nil, nil},
		"record, key set": {&Metadata{Custom: map[string]string{"encryption_key_id": "keyA"}}, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			underlying := newMockUnderlyingStorage()
			if err := NewEncryptedStorage(underlying, newKeyedFactory("keyA")).Put("obj", strings.NewReader("secret")); err != nil {
				t.Fatalf("Put() failed: %v", err)
			}

			storage := NewEncryptedStorage(&lookupStorage{underlying, tc.metadata, tc.err}, newKeyedFactory("keyA"))
			if tc.want == nil {
				if got := readAllString(t, storage, "obj"); got != "secret" {
					t.Errorf("read = %q, want secret", got)
				}
				return
			}
			reader, err := storage.GetWithContext(ctx, "obj")
			if err == nil {
				_ = reader.Close()
			}
			if !errors.Is(err, tc.want) || Classify(err) == CodeNotFound {
				t.Errorf("GetWithContext() error = %v, want %v and not a missing object", err, tc.want)
			}
		})
	}
}

// TestEncryptedStorage_GetWithContext_AbsentObject checks that an absent object
// is reported with the error of the data read of the wrapped storage.
func TestEncryptedStorage_GetWithContext_AbsentObject(t *testing.T) {
	underlying := &lookupStorage{newMockUnderlyingStorage(), nil, ErrMetadataNotFound}
	_, err := NewEncryptedStorage(underlying, newKeyedFactory("keyA")).GetWithContext(context.Background(), "missing")
	if !errors.Is(err, errTestNotFound) {
		t.Errorf("GetWithContext() error = %v, want %v", err, errTestNotFound)
	}
}

// existsErrStorage is a Storage whose Exists fails.
type existsErrStorage struct {
	Storage
	err error
}

func (s *existsErrStorage) Exists(context.Context, string) (bool, error) {
	return false, s.err
}

// TestEncryptedStorage_UpdateMetadata_NoRecord checks that an update fails when
// the stored record cannot be read: the new one would lose the key ID. Only an
// absent object is reported as not found.
func TestEncryptedStorage_UpdateMetadata_NoRecord(t *testing.T) {
	ctx := context.Background()
	errLookup := errors.New("metadata lookup failed")
	errExists := errors.New("exists failed")
	for name, tc := range map[string]struct {
		key    string
		lookup error
		exists error
		want   error
		code   ErrorCode
	}{
		"stored, no record":        {"obj", nil, nil, ErrInternal, CodeInternal},
		"stored, record not found": {"obj", ErrMetadataNotFound, nil, ErrInternal, CodeInternal},
		"stored, lookup failed":    {"obj", errLookup, errExists, errLookup, CodeInternal},
		"absent, no record":        {"absent", nil, nil, ErrMetadataNotFound, CodeNotFound},
		"absent, key not found":    {"absent", ErrKeyNotFound, nil, ErrKeyNotFound, CodeNotFound},
		"no answer":                {"obj", nil, errExists, errExists, CodeInternal},
	} {
		t.Run(name, func(t *testing.T) {
			underlying := newMockUnderlyingStorage()
			if err := NewEncryptedStorage(underlying, newKeyedFactory("keyA")).Put("obj", strings.NewReader("secret")); err != nil {
				t.Fatalf("Put() failed: %v", err)
			}
			var backend Storage = &lookupStorage{underlying, nil, tc.lookup}
			if tc.exists != nil {
				backend = &existsErrStorage{backend, tc.exists}
			}

			err := NewEncryptedStorage(backend, newKeyedFactory("keyA")).UpdateMetadata(ctx, tc.key, &Metadata{ContentType: "text/plain"})
			if !errors.Is(err, tc.want) || Classify(err) != tc.code {
				t.Errorf("UpdateMetadata() error = %v with code %d, want %v with code %d", err, Classify(err), tc.want, tc.code)
			}
			if got := underlying.metadata["obj"].Custom["encryption_key_id"]; got != "keyA" {
				t.Errorf("stored encryption_key_id = %q, want keyA", got)
			}
		})
	}
}

// dataErrStorage fails to open the data of every object with err.
type dataErrStorage struct {
	Storage
	err error
}

func (s *dataErrStorage) GetWithContext(context.Context, string) (io.ReadCloser, error) {
	return nil, s.err
}

// TestEncryptedStorage_GetWithContext_DataNeedsRecord reads through a backend that
// needs the metadata record to open the data. A stored object is never reported as
// absent, and an absent one still is.
func TestEncryptedStorage_GetWithContext_DataNeedsRecord(t *testing.T) {
	errData := errors.New("data read failed")
	errExists := errors.New("exists failed")
	for name, tc := range map[string]struct {
		key    string
		record *Metadata
		data   error
		exists error
		want   error
		code   ErrorCode
	}{
		"stored, no record":              {"obj", nil, ErrMetadataNotFound, nil, ErrInternal, CodeInternal},
		"stored, record gone after read": {"obj", &Metadata{}, ErrMetadataNotFound, nil, ErrInternal, CodeInternal},
		"stored, data read failed":       {"obj", nil, errData, errExists, errData, CodeInternal},
		"no answer":                      {"obj", nil, ErrMetadataNotFound, errExists, errExists, CodeInternal},
		"absent":                         {"absent", nil, ErrMetadataNotFound, nil, ErrMetadataNotFound, CodeNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			underlying := newMockUnderlyingStorage()
			if err := NewEncryptedStorage(underlying, newKeyedFactory("keyA")).Put("obj", strings.NewReader("secret")); err != nil {
				t.Fatalf("Put() failed: %v", err)
			}
			var backend Storage = &lookupStorage{underlying, tc.record, nil}
			if tc.record == nil {
				backend = &lookupStorage{underlying, nil, ErrMetadataNotFound}
			}
			backend = &dataErrStorage{backend, tc.data}
			if tc.exists != nil {
				backend = &existsErrStorage{backend, tc.exists}
			}

			reader, err := NewEncryptedStorage(backend, newKeyedFactory("keyA")).GetWithContext(context.Background(), tc.key)
			if err == nil {
				_ = reader.Close()
			}
			if !errors.Is(err, tc.want) || Classify(err) != tc.code {
				t.Errorf("GetWithContext() error = %v with code %d, want %v with code %d", err, Classify(err), tc.want, tc.code)
			}
		})
	}
}

// TestEncryptedStorage_UpdateMetadata_Nil checks that nil metadata is an empty
// replacement: it fails when the stored record is missing, and otherwise clears
// the metadata but not the key ID, so the object opens after a key change.
func TestEncryptedStorage_UpdateMetadata_Nil(t *testing.T) {
	ctx := context.Background()
	underlying := newMockUnderlyingStorage()
	storage := NewEncryptedStorage(underlying, newKeyedFactory("keyA"))
	metadata := &Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "alice"}}
	if err := storage.PutWithMetadata(ctx, "obj", strings.NewReader("secret"), metadata); err != nil {
		t.Fatalf("PutWithMetadata() failed: %v", err)
	}

	noRecord := NewEncryptedStorage(&lookupStorage{underlying, nil, nil}, newKeyedFactory("keyA"))
	if err := noRecord.UpdateMetadata(ctx, "obj", nil); !errors.Is(err, ErrInternal) {
		t.Errorf("UpdateMetadata() without a record: error = %v, want %v", err, ErrInternal)
	}
	if err := storage.UpdateMetadata(ctx, "absent", nil); Classify(err) != CodeNotFound && !errors.Is(err, errTestNotFound) {
		t.Errorf("UpdateMetadata() of an absent object: error = %v, want not found", err)
	}

	if err := storage.UpdateMetadata(ctx, "obj", nil); err != nil {
		t.Fatalf("UpdateMetadata() failed: %v", err)
	}
	stored := underlying.metadata["obj"]
	if stored == nil {
		t.Fatal("the update removed the record")
	}
	if stored.ContentType != "" || stored.Custom["owner"] != "" {
		t.Errorf("stored metadata = %+v, want only the encryption fields", stored)
	}
	if got := stored.Custom["encryption_key_id"]; got != "keyA" {
		t.Errorf("stored encryption_key_id = %q, want keyA", got)
	}
	if got := readAllString(t, NewEncryptedStorage(underlying, newKeyedFactory("keyB")), "obj"); got != "secret" {
		t.Errorf("read after the key change = %q, want secret", got)
	}
}
