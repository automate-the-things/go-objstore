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
	"context"
	"fmt"
	"io"
	"strings"
)

// readCloser combines an io.Reader with a list of Closers to be closed when Close is called.
// This is used to ensure that both the decrypted stream and the underlying encrypted reader
// are closed together when the caller is done reading.
type readCloser struct {
	io.Reader
	closes []io.Closer
}

func (rc *readCloser) Close() error {
	var first error
	for _, c := range rc.closes {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// encryptedStorage wraps any Storage implementation with transparent encryption.
// All data written is encrypted, and all data read is decrypted.
type encryptedStorage struct {
	underlying       Storage
	encrypterFactory EncrypterFactory
	defaultKeyID     string
}

// NewEncryptedStorage creates a new encrypted storage wrapper.
// The underlying storage backend will store encrypted data.
// The encrypterFactory provides encryption/decryption operations.
//
// The wrapper encrypts each object as one stream, and separately encrypted
// parts do not join into such a stream. It therefore offers neither
// MultipartUploader nor BucketManager, whatever the wrapped storage offers,
// and the facade reports ErrNotSupported for a wrapped backend.
func NewEncryptedStorage(underlying Storage, encrypterFactory EncrypterFactory) Storage {
	return &encryptedStorage{
		underlying:       underlying,
		encrypterFactory: encrypterFactory,
		defaultKeyID:     encrypterFactory.DefaultKeyID(),
	}
}

// Configure passes the settings and the credential handles through to the
// underlying storage unchanged.
func (e *encryptedStorage) Configure(settings map[string]string, creds Credentials) error {
	return e.underlying.Configure(settings, creds)
}

// Put encrypts data and stores it in the underlying storage
func (e *encryptedStorage) Put(key string, data io.Reader) error {
	return e.PutWithContext(context.Background(), key, data)
}

// PutWithContext encrypts data and stores it in the underlying storage with context support
func (e *encryptedStorage) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	// Store through the metadata path so the key ID is recorded (#226):
	// without it the object only decrypts while the default key is unchanged.
	return e.putEncrypted(ctx, key, data, &Metadata{})
}

// PutWithMetadata encrypts data and stores it with metadata
func (e *encryptedStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *Metadata) error {
	if metadata == nil {
		metadata = &Metadata{}
	}
	return e.putEncrypted(ctx, key, data, metadata)
}

// putEncrypted is the single write path of the encrypted storage: it encrypts
// data with the default key, records the algorithm and key ID in metadata and
// stores both in the underlying storage.
func (e *encryptedStorage) putEncrypted(ctx context.Context, key string, data io.Reader, metadata *Metadata) error {
	encrypter, err := e.encrypterFactory.GetEncrypter(e.defaultKeyID)
	if err != nil {
		return err
	}

	encryptedData, err := encrypter.Encrypt(ctx, data)
	if err != nil {
		return err
	}
	defer func() { _ = encryptedData.Close() }()

	recordEncryption(metadata, encrypter)

	return e.underlying.PutWithMetadata(ctx, key, encryptedData, metadata)
}

// recordEncryption stores the encrypter's algorithm and key ID in the custom
// metadata; GetWithContext reads encryption_key_id to pick the decryption key.
func recordEncryption(metadata *Metadata, encrypter Encrypter) {
	if metadata.Custom == nil {
		metadata.Custom = make(map[string]string)
	}
	metadata.Custom["encryption_algorithm"] = encrypter.Algorithm()
	metadata.Custom["encryption_key_id"] = encrypter.KeyID()
}

// Get retrieves and decrypts data from the underlying storage
func (e *encryptedStorage) Get(key string) (io.ReadCloser, error) {
	return e.GetWithContext(context.Background(), key)
}

// storedMetadata reads the metadata record of an object. A backend that returns
// neither a record nor an error is reported as ErrMetadataNotFound, because
// without the record the key of the object is unknown.
func (e *encryptedStorage) storedMetadata(ctx context.Context, key string) (*Metadata, error) {
	metadata, err := e.underlying.GetMetadata(ctx, key)
	if err != nil {
		return nil, err
	}
	if metadata == nil {
		return nil, fmt.Errorf("%w: %s", ErrMetadataNotFound, key)
	}
	return metadata, nil
}

// errRecordMissing is the error of a read or an update of an object that is stored
// without its metadata record. It is a fault of the store, not an absent object.
var errRecordMissing = fmt.Errorf("%w: the metadata of a stored object is missing", ErrInternal)

// metadataReadError returns the error of a read whose metadata lookup failed
// with err. When the lookup found nothing, it opens the data too: the missing
// record of a stored object is an internal error, and an object whose data cannot
// be read is reported with the error of the data read, as the underlying storage
// reports it. A backend can need the record to open the data, so notFoundError
// checks a data read that found nothing.
func (e *encryptedStorage) metadataReadError(ctx context.Context, key string, err error) error {
	if Classify(err) != CodeNotFound {
		return err
	}
	data, dataErr := e.underlying.GetWithContext(ctx, key)
	if dataErr != nil {
		return e.notFoundError(ctx, key, dataErr)
	}
	_ = data.Close()
	return errRecordMissing
}

// notFoundError returns the error of a read or an update that failed with err.
// When err says that something was not found, it asks whether the object exists: the
// missing record of a stored object is an internal error, and only an object that is
// absent is reported as not found.
func (e *encryptedStorage) notFoundError(ctx context.Context, key string, err error) error {
	if Classify(err) != CodeNotFound {
		return err
	}
	exists, existsErr := e.underlying.Exists(ctx, key)
	if existsErr != nil {
		return existsErr
	}
	if exists {
		return errRecordMissing
	}
	return err
}

// GetWithContext retrieves and decrypts data from the underlying storage with context support.
// It fails when the metadata that names the key cannot be read, with ErrInternal when
// the object is stored and its record is not.
// The returned ReadCloser's Close method closes both the decrypted stream and the underlying
// encrypted reader, so the caller must not close encryptedData independently.
func (e *encryptedStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	// Get metadata to determine which key was used for encryption
	metadata, err := e.storedMetadata(ctx, key)
	if err != nil {
		return nil, e.metadataReadError(ctx, key, err)
	}
	// An object stored without a key ID uses the default key.
	keyID := metadata.Custom["encryption_key_id"]
	if keyID == "" {
		keyID = e.defaultKeyID
	}

	// Get the encrypted data
	encryptedData, err := e.underlying.GetWithContext(ctx, key)
	if err != nil {
		// The record can be gone since the lookup.
		return nil, e.notFoundError(ctx, key, err)
	}

	// Get encrypter for decryption — close encryptedData on any error path.
	encrypter, err := e.encrypterFactory.GetEncrypter(keyID)
	if err != nil {
		_ = encryptedData.Close()
		return nil, err
	}

	// Decrypt the data — close encryptedData on any error path.
	decryptedData, err := encrypter.Decrypt(ctx, encryptedData)
	if err != nil {
		_ = encryptedData.Close()
		return nil, err
	}

	// Return a composite ReadCloser that closes both streams when the caller is done.
	return &readCloser{
		Reader: decryptedData,
		closes: []io.Closer{decryptedData, encryptedData},
	}, nil
}

// GetMetadata retrieves metadata for an object (metadata is not encrypted)
func (e *encryptedStorage) GetMetadata(ctx context.Context, key string) (*Metadata, error) {
	return e.underlying.GetMetadata(ctx, key)
}

// UpdateMetadata replaces the object's metadata but keeps every
// "encryption_*" entry of the stored metadata: backends replace the whole
// record, so without this an update would drop encryption_key_id and the
// object would no longer decrypt after the default key changes. Caller
// supplied "encryption_*" entries are ignored. The caller's metadata is not
// modified, and nil counts as empty metadata. It fails with ErrInternal when the object is stored and its record
// is not, because the key ID would be lost.
func (e *encryptedStorage) UpdateMetadata(ctx context.Context, key string, metadata *Metadata) error {
	if metadata == nil {
		metadata = &Metadata{}
	}
	existing, err := e.storedMetadata(ctx, key)
	if err != nil {
		return e.notFoundError(ctx, key, err)
	}

	updated := *metadata
	updated.Custom = make(map[string]string, len(metadata.Custom))
	for k, v := range metadata.Custom {
		if !isEncryptionField(k) {
			updated.Custom[k] = v
		}
	}
	for k, v := range existing.Custom {
		if isEncryptionField(k) {
			updated.Custom[k] = v
		}
	}
	if len(updated.Custom) == 0 {
		updated.Custom = nil
	}
	return e.underlying.UpdateMetadata(ctx, key, &updated)
}

// isEncryptionField reports whether a custom metadata key is owned by the
// encrypted storage wrapper.
func isEncryptionField(k string) bool {
	const prefix = "encryption_"
	return len(k) >= len(prefix) && strings.EqualFold(k[:len(prefix)], prefix)
}

// Delete removes an object from the underlying storage
func (e *encryptedStorage) Delete(key string) error {
	return e.underlying.Delete(key)
}

// DeleteWithContext removes an object from the underlying storage with context support
func (e *encryptedStorage) DeleteWithContext(ctx context.Context, key string) error {
	return e.underlying.DeleteWithContext(ctx, key)
}

// Exists checks if an object exists in the underlying storage
func (e *encryptedStorage) Exists(ctx context.Context, key string) (bool, error) {
	return e.underlying.Exists(ctx, key)
}

// List returns a list of keys from the underlying storage
func (e *encryptedStorage) List(prefix string) ([]string, error) {
	return e.underlying.List(prefix)
}

// ListWithContext returns a list of keys from the underlying storage with context support
func (e *encryptedStorage) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	return e.underlying.ListWithContext(ctx, prefix)
}

// ListWithOptions returns a paginated list of objects with metadata
func (e *encryptedStorage) ListWithOptions(ctx context.Context, opts *ListOptions) (*ListResult, error) {
	return e.underlying.ListWithOptions(ctx, opts)
}

// Archive copies an encrypted object to another backend
func (e *encryptedStorage) Archive(key string, destination Archiver) error {
	return e.underlying.Archive(key, destination)
}

// LifecycleManager delegation

func (e *encryptedStorage) AddPolicy(policy LifecyclePolicy) error {
	return e.underlying.AddPolicy(policy)
}

func (e *encryptedStorage) RemovePolicy(id string) error {
	return e.underlying.RemovePolicy(id)
}

func (e *encryptedStorage) GetPolicies() ([]LifecyclePolicy, error) {
	return e.underlying.GetPolicies()
}

// Ensure encryptedStorage implements Storage interface at compile time
var _ Storage = (*encryptedStorage)(nil)
