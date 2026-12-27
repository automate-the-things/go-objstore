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
	"io"
	"maps"
	"strconv"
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

	depth          int    // 1 for the layer next to the store, 2 for the one around it, ...
	algorithmField string // custom metadata entry with the algorithm of this layer
	keyIDField     string // custom metadata entry with the key ID of this layer
}

// Custom metadata entries of the innermost layer.
const (
	encryptionAlgorithmField = "encryption_algorithm"
	encryptionKeyIDField     = "encryption_key_id"
)

// NewEncryptedStorage creates a new encrypted storage wrapper.
// The underlying storage backend will store encrypted data.
// The encrypterFactory provides encryption/decryption operations.
//
// The wrapper encrypts each object as one stream, and separately encrypted
// parts do not join into such a stream. It therefore offers neither
// MultipartUploader nor BucketManager, whatever the wrapped storage offers,
// and the facade reports ErrNotSupported for a wrapped backend.
//
// The wrapper is a ConditionalPutter exactly when the wrapped storage is one.
//
// An encrypted storage can wrap another one. The innermost layer records its
// key ID as encryption_key_id, the layers around it as encryption_key_id_2,
// encryption_key_id_3 and so on, and the algorithm likewise. The layers are
// counted only while one directly wraps the other: a type of the caller
// between them hides the inner layer.
func NewEncryptedStorage(underlying Storage, encrypterFactory EncrypterFactory) Storage {
	e := &encryptedStorage{
		underlying:       underlying,
		encrypterFactory: encrypterFactory,
		defaultKeyID:     encrypterFactory.DefaultKeyID(),
		depth:            encryptionDepth(underlying) + 1,
		algorithmField:   encryptionAlgorithmField,
		keyIDField:       encryptionKeyIDField,
	}
	if e.depth > 1 {
		suffix := "_" + strconv.Itoa(e.depth)
		e.algorithmField += suffix
		e.keyIDField += suffix
	}
	if creator, ok := underlying.(ConditionalPutter); ok {
		return &encryptedCreator{encryptedStorage: e, creator: creator}
	}
	return e
}

// encryptionDepth returns the number of encryption layers of storage.
func encryptionDepth(storage Storage) int {
	switch s := storage.(type) {
	case *encryptedStorage:
		return s.depth
	case *encryptedCreator:
		return s.depth
	default:
		return 0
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
	return e.putEncrypted(ctx, key, data, &Metadata{}, e.underlying.PutWithMetadata)
}

// PutWithMetadata encrypts data and stores it with metadata
func (e *encryptedStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *Metadata) error {
	if metadata == nil {
		metadata = &Metadata{}
	}
	return e.putEncrypted(ctx, key, data, metadata, e.underlying.PutWithMetadata)
}

// encryptedCreator is the encryptedStorage over a storage that has the atomic
// create. NewEncryptedStorage returns it only for such a storage, so a type
// assertion to ConditionalPutter tells the truth however many wrappers there
// are.
type encryptedCreator struct {
	*encryptedStorage
	creator ConditionalPutter // the underlying storage
}

// PutIfAbsent encrypts data and creates the object with the atomic create of
// the underlying storage, see ConditionalPutter. A create that fails does not
// change the caller's metadata.
func (e *encryptedCreator) PutIfAbsent(ctx context.Context, key string, data io.Reader, metadata *Metadata) error {
	if metadata == nil {
		metadata = &Metadata{}
	}
	stored := *metadata
	stored.Custom = maps.Clone(metadata.Custom)
	if err := e.putEncrypted(ctx, key, data, &stored, e.creator.PutIfAbsent); err != nil {
		return err
	}
	*metadata = stored
	return nil
}

// putEncrypted is the single write path of the encrypted storage: it encrypts
// data with the default key, records the algorithm and key ID in metadata and
// stores both with put, a method of the underlying storage.
func (e *encryptedStorage) putEncrypted(ctx context.Context, key string, data io.Reader, metadata *Metadata,
	put func(context.Context, string, io.Reader, *Metadata) error) error {
	encrypter, err := e.encrypterFactory.GetEncrypter(e.defaultKeyID)
	if err != nil {
		return err
	}

	encryptedData, err := encrypter.Encrypt(ctx, data)
	if err != nil {
		return err
	}
	defer func() { _ = encryptedData.Close() }()

	e.recordEncryption(metadata, encrypter)

	return put(ctx, key, encryptedData, metadata)
}

// recordEncryption stores the encrypter's algorithm and key ID in the custom
// metadata, in the fields of this layer; GetWithContext reads the key ID to
// pick the decryption key.
func (e *encryptedStorage) recordEncryption(metadata *Metadata, encrypter Encrypter) {
	if metadata.Custom == nil {
		metadata.Custom = make(map[string]string)
	}
	metadata.Custom[e.algorithmField] = encrypter.Algorithm()
	metadata.Custom[e.keyIDField] = encrypter.KeyID()
}

// Get retrieves and decrypts data from the underlying storage
func (e *encryptedStorage) Get(key string) (io.ReadCloser, error) {
	return e.GetWithContext(context.Background(), key)
}

// GetWithContext retrieves and decrypts data from the underlying storage with context support.
// The returned ReadCloser's Close method closes both the decrypted stream and the underlying
// encrypted reader, so the caller must not close encryptedData independently.
func (e *encryptedStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	// Get metadata to determine which key was used for encryption
	metadata, err := e.underlying.GetMetadata(ctx, key)
	var keyID string
	if err == nil && metadata != nil && metadata.Custom != nil {
		keyID = metadata.Custom[e.keyIDField]
		if keyID == "" {
			// Before each layer had a field of its own, all wrote this one.
			keyID = metadata.Custom[encryptionKeyIDField]
		}
	}
	// If no key ID found in metadata, use default
	if keyID == "" {
		keyID = e.defaultKeyID
	}

	// Get the encrypted data
	encryptedData, err := e.underlying.GetWithContext(ctx, key)
	if err != nil {
		return nil, err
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

// UpdateMetadata updates metadata for an object (metadata is not encrypted)
// UpdateMetadata replaces the object's metadata but keeps every
// "encryption_*" entry of the stored metadata: backends replace the whole
// record, so without this an update would drop the key ID of a layer and the
// object would no longer decrypt after the default key changes. Caller
// supplied "encryption_*" entries are ignored. The caller's metadata is not
// modified.
func (e *encryptedStorage) UpdateMetadata(ctx context.Context, key string, metadata *Metadata) error {
	if metadata == nil {
		return e.underlying.UpdateMetadata(ctx, key, metadata)
	}
	existing, err := e.underlying.GetMetadata(ctx, key)
	if err != nil {
		return err
	}

	updated := *metadata
	updated.Custom = make(map[string]string, len(metadata.Custom))
	for k, v := range metadata.Custom {
		if !isEncryptionField(k) {
			updated.Custom[k] = v
		}
	}
	if existing != nil {
		for k, v := range existing.Custom {
			if isEncryptionField(k) {
				updated.Custom[k] = v
			}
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
var (
	_ Storage           = (*encryptedStorage)(nil)
	_ ConditionalPutter = (*encryptedCreator)(nil)
)
