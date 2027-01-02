// Package keyfile keeps the access keys of the S3 API in one file, with every
// secret encrypted.
//
// The file is one JSON document:
//
//	{"version":1,"provider":"passphrase","wrapped_key":"...","keys":[{"access_key_id":"...","nonce":"...","secret":"..."}]}
//
// Binary fields are base64. wrapped_key is a 32-byte file key as
// [Provider].WrapKey returned it. Each secret is sealed with AES-256-GCM under
// the file key with a fresh 12-byte nonce. Its additional data is the text
// "objstore-s3-keys", the version as a big-endian uint32 and the access key ID,
// so an entry does not open under another ID or version.
//
// The file is opened only when it is a regular file that the process owns, that
// nobody else can read or write, and that is at most [MaxFileSize] long. The
// checks are made on the open file. A platform without them refuses the file.
//
// The file key and the secrets are held in go-enclave locked memory. When
// locked memory is not available the call fails with an error that matches
// enclave.ErrLockedMemoryUnavailable. No error holds a secret or any other
// content of a file that does not parse.
//
// Whoever can write the file can remove an entry or put back an older file;
// the file checks are the only guard against that.
package keyfile

import (
	"context"
	"errors"
	"fmt"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/gcm"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

const (
	// ProviderPassphrase names keyseam.PassphraseProvider in a key file.
	ProviderPassphrase = "passphrase"

	// ProviderXKMS names a go-xkms provider in a key file. The program that
	// links go-xkms supplies it.
	ProviderXKMS = "xkms"

	// SubjectPrefix comes before the access key ID in the ID of the principal
	// that an access key resolves to.
	SubjectPrefix = "s3key:"

	// MaxFileSize is the largest key file in bytes that is read or written.
	MaxFileSize = 1 << 20

	// MinSecretSize is the shortest secret in bytes that is accepted: 112 bits,
	// the shortest HMAC key that FIPS 140-3 approves.
	MinSecretSize = 14
)

var (
	// ErrUnsupportedPlatform reports a platform without the file checks.
	ErrUnsupportedPlatform = errors.New("a key file is not supported on this platform")

	// ErrNotRegular reports a path that is a symbolic link, a directory or
	// another thing that is not a regular file.
	ErrNotRegular = errors.New("not a regular file")

	// ErrNotOwner reports a file that the effective user of the process does
	// not own.
	ErrNotOwner = errors.New("not owned by the user of this process")

	// ErrPermissions reports a file that its group or others have access to.
	ErrPermissions = errors.New("the group or others have access; set the mode to 0600")

	// ErrTooLarge reports a file above MaxFileSize.
	ErrTooLarge = errors.New("larger than 1 MiB")

	// ErrMalformed reports a file that is not a key file document.
	ErrMalformed = errors.New("malformed key file")

	// ErrUnknownVersion reports a format version that this package does not
	// read.
	ErrUnknownVersion = errors.New("unknown key file version")

	// ErrUnknownProvider reports a provider name that is not ProviderPassphrase
	// or ProviderXKMS.
	ErrUnknownProvider = errors.New("unknown key provider")

	// ErrDuplicateKey reports an access key ID that is in the file twice.
	ErrDuplicateKey = errors.New("repeated access key ID")

	// ErrShortSecret reports a secret under MinSecretSize.
	ErrShortSecret = errors.New("secret is too short")

	// ErrNoKeys reports a file with no access key.
	ErrNoKeys = errors.New("no access key in the file")

	// ErrEntry reports an entry that does not open under the file key: it was
	// altered, or moved from another access key ID or another file.
	ErrEntry = errors.New("the entry does not open")

	// ErrKeyNotFound reports an access key ID that is not in the file.
	ErrKeyNotFound = errors.New("access key not found")

	// ErrBusy reports that the temporary file of a change exists already.
	ErrBusy = errors.New("another change is in progress, or one was cut short; if none is running, remove the file")

	// ErrNotDurable reports a change that is in the file, while the directory
	// could not be synced: a crash of the system can still undo it.
	ErrNotDurable = errors.New("the file is changed, but a system crash can still undo the change")
)

// Provider wraps and unwraps the file key. It stays the caller's: no function
// of this package closes or keeps it, so the caller closes it, and with it
// destroys a passphrase, as soon as the call returns.
type Provider = keyseam.Provider

// Store holds the access keys of an opened key file. It does not change after
// Open and is safe for concurrent use.
type Store struct {
	secrets map[string]enclave.ByteAccess
}

var _ sigv4.KeyResolver = (*Store)(nil)

// Open reads the key file at path, unwraps its file key with p and opens every
// secret into locked memory. The file key is destroyed before Open returns.
// When the file is refused, so is every secret that was already opened.
//
// The file is not read again: a changed file takes a new Open.
func Open(ctx context.Context, path string, p Provider) (*Store, error) {
	return open(ctx, path, p, enclave.NewMemory)
}

// memoryFunc moves a secret into locked memory and wipes the slice it is given,
// as enclave.NewMemory does.
type memoryFunc func([]byte) (enclave.ByteAccess, error)

func open(ctx context.Context, path string, p Provider, newMemory memoryFunc) (*Store, error) {
	doc, err := load(path)
	if err != nil {
		return nil, fileError(path, err)
	}
	if len(doc.Keys) == 0 {
		return nil, fileError(path, ErrNoKeys)
	}
	fileKey, err := doc.openFileKey(ctx, p)
	if err != nil {
		return nil, fileError(path, err)
	}
	s := &Store{secrets: make(map[string]enclave.ByteAccess, len(doc.Keys))}
	err = errors.Join(s.openSecrets(ctx, doc, fileKey.Handle(), newMemory), fileKey.Close())
	if err != nil {
		return nil, fileError(path, errors.Join(err, s.Close()))
	}
	return s, nil
}

// openSecrets opens every entry of doc into s. On error s holds the secrets
// opened until then.
func (s *Store) openSecrets(ctx context.Context, doc *document, fileKey enclave.ByteAccess, newMemory memoryFunc) error {
	aead, err := gcm.New(fileKey)
	if err != nil {
		return err
	}
	for i := range doc.Keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := &doc.Keys[i]
		plain, err := e.open(aead, doc.Version)
		if err != nil {
			return err
		}
		secret, err := newMemory(plain) // wipes plain on every path
		if err != nil {
			return fmt.Errorf("access key %s: %w", e.AccessKeyID, err)
		}
		s.secrets[e.AccessKeyID] = secret
	}
	return nil
}

// ResolveAccessKey returns the principal and the secret of accessKeyID. The ID
// of the principal is SubjectPrefix and the access key ID, and it has no roles:
// the role map of the server gives them. The secret stays the Store's. An
// access key that is not in the file matches sigv4.ErrUnknownAccessKey, and
// every access key of a closed Store matches enclave.ErrEnclaveDestroyed.
func (s *Store) ResolveAccessKey(
	_ context.Context, accessKeyID string,
) (*adapters.Principal, enclave.ByteAccess, error) {
	secret, ok := s.secrets[accessKeyID]
	if !ok {
		return nil, nil, sigv4.ErrUnknownAccessKey
	}
	if !secret.IsAlive() {
		return nil, nil, fmt.Errorf("keyfile: the store is closed: %w", enclave.ErrEnclaveDestroyed)
	}
	return &adapters.Principal{
		ID:   SubjectPrefix + accessKeyID,
		Name: accessKeyID,
		Type: "access_key",
	}, secret, nil
}

// Close destroys every secret. It waits for a secret that is being read, and it
// may be called more than once.
func (s *Store) Close() error {
	var errs []error
	for _, secret := range s.secrets {
		errs = append(errs, secret.Destroy())
	}
	return errors.Join(errs...)
}

// fileError adds the path of the key file to err.
func fileError(path string, err error) error {
	return fmt.Errorf("keyfile: %s: %w", path, err)
}
