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
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/internal/wrappedstore"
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
//
// The result is a ConditionalDeleter or a ConditionalArchiver, or has a
// CurrentPolicy method, exactly when underlying is or has, so a caller's type
// assertion on the wrapper gives the answer of the wrapped storage. These calls
// go to it unchanged.
func NewEncryptedStorage(underlying Storage, encrypterFactory EncrypterFactory) Storage {
	e := &encryptedStorage{
		underlying:       underlying,
		encrypterFactory: encrypterFactory,
		defaultKeyID:     encrypterFactory.DefaultKeyID(),
	}
	deleter, deletes := underlying.(ConditionalDeleter)
	archiver, archives := underlying.(ConditionalArchiver)
	policies, rereads := underlying.(currentPolicyReader)
	// Each struct has the methods of the capabilities it embeds. They keep the
	// wrapped storage in unexported fields, since who gets hold of it could
	// write plaintext to it or read the ciphertext.
	switch {
	case deletes && archives && rereads:
		return &struct {
			*encryptedStorage
			conditionalDelete
			conditionalArchive
			policyReread
		}{e, conditionalDelete{deleter}, conditionalArchive{archiver}, policyReread{policies}}
	case deletes && archives:
		return &struct {
			*encryptedStorage
			conditionalDelete
			conditionalArchive
		}{e, conditionalDelete{deleter}, conditionalArchive{archiver}}
	case deletes && rereads:
		return &struct {
			*encryptedStorage
			conditionalDelete
			policyReread
		}{e, conditionalDelete{deleter}, policyReread{policies}}
	case archives && rereads:
		return &struct {
			*encryptedStorage
			conditionalArchive
			policyReread
		}{e, conditionalArchive{archiver}, policyReread{policies}}
	case deletes:
		return &struct {
			*encryptedStorage
			conditionalDelete
		}{e, conditionalDelete{deleter}}
	case archives:
		return &struct {
			*encryptedStorage
			conditionalArchive
		}{e, conditionalArchive{archiver}}
	case rereads:
		return &struct {
			*encryptedStorage
			policyReread
		}{e, policyReread{policies}}
	default:
		return e
	}
}

// conditionalDelete forwards the conditional delete to the wrapped storage.
type conditionalDelete struct{ to ConditionalDeleter }

// DeleteIfUnmodified implements ConditionalDeleter.
func (c conditionalDelete) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	return c.to.DeleteIfUnmodified(ctx, key, lastModified)
}

// conditionalArchive forwards the conditional archive to the wrapped storage.
type conditionalArchive struct{ to ConditionalArchiver }

// ArchiveIfUnmodified implements ConditionalArchiver.
func (c conditionalArchive) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination Archiver) error {
	return c.to.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// currentPolicyReader is a storage that can look a lifecycle policy up again
// when a pass is about to act for it.
type currentPolicyReader interface {
	CurrentPolicy(policy *LifecyclePolicy) (LifecyclePolicy, bool, error)
}

// policyReread forwards the second look at a lifecycle policy to the wrapped
// storage.
type policyReread struct{ to currentPolicyReader }

// CurrentPolicy returns the answer of the wrapped storage.
func (p policyReread) CurrentPolicy(policy *LifecyclePolicy) (LifecyclePolicy, bool, error) {
	return p.to.CurrentPolicy(policy)
}

// revisionHolder returns what holds the policies of the wrapped storage with
// their revisions, for a lifecycle pass, and nil when nothing does.
func (e *encryptedStorage) revisionHolder() policyrev.Holder[LifecyclePolicy] {
	return policyrev.Of[LifecyclePolicy](e.underlying)
}

func init() {
	wrappedstore.Register(func(v any) any {
		// The method is found on each struct NewEncryptedStorage returns.
		if wrapper, ok := v.(interface{ wrappedStorage() Storage }); ok {
			return wrapper.wrappedStorage()
		}
		return nil
	})
	providerrule.RegisterSource(func(v any) *providerrule.Source[LifecyclePolicy] {
		wrapper, ok := v.(interface {
			ruleSource() *providerrule.Source[LifecyclePolicy]
			wrappedStorage() Storage
		})
		if !ok {
			return nil
		}
		source := wrapper.ruleSource()
		if source == nil || source.Store != any(wrapper.wrappedStorage()) {
			return source
		}
		// GetPolicies of the wrapper gives what that of the store does, so the
		// one read tells all for the wrapper too.
		return &providerrule.Source[LifecyclePolicy]{Store: v, Read: source.Read}
	})
}

// ruleSource returns what reads the rules of the wrapped storage with a context,
// and nil when nothing does. Its Store is still the store in a wrapper that
// embeds one, since GetPolicies of that wrapper can give other rules.
func (e *encryptedStorage) ruleSource() *providerrule.Source[LifecyclePolicy] {
	return providerrule.SourceOf[LifecyclePolicy](e.underlying)
}

// wrappedStorage returns the storage that holds the encrypted objects. It is
// not exported, because who holds that storage could write plaintext to it or
// read the ciphertext.
func (e *encryptedStorage) wrappedStorage() Storage { return e.underlying }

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

// GetWithContext retrieves and decrypts data from the underlying storage with context support.
// The returned ReadCloser's Close method closes both the decrypted stream and the underlying
// encrypted reader, so the caller must not close encryptedData independently.
func (e *encryptedStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	// Get metadata to determine which key was used for encryption
	metadata, err := e.underlying.GetMetadata(ctx, key)
	var keyID string
	if err == nil && metadata != nil && metadata.Custom != nil {
		keyID = metadata.Custom["encryption_key_id"]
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
// record, so without this an update would drop encryption_key_id and the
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
var _ Storage = (*encryptedStorage)(nil)
