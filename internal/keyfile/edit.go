package keyfile

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/gcm"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
)

const (
	accessKeyIDSize = 20
	secretSize      = 40

	// Both alphabets have a power of two characters, so a masked random byte
	// picks each of them equally often. The secret's has none that a URL or a
	// shell treats in a special way.
	accessKeyIDAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	secretAlphabet      = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
)

// Create writes a new key file at path, mode 0600, with a new file key wrapped
// by p and no access key. provider is the name of p that the file records:
// ProviderPassphrase or ProviderXKMS. An existing path is left as it is and
// gives an error that matches fs.ErrExist. After an error that matches
// ErrNotDurable the file is there.
func Create(ctx context.Context, path, provider string, p Provider) error {
	if !knownProvider(provider) {
		return fileError(path, ErrUnknownProvider)
	}
	fileKey, wrapped, err := keyseam.NewDataKey(ctx, p)
	if err != nil {
		return fileError(path, err)
	}
	if err := fileKey.Close(); err != nil {
		return fileError(path, err)
	}
	doc := &document{Version: formatVersion, Provider: provider, WrappedKey: wrapped, Keys: []entry{}}
	if err := writeNew(path, doc); err != nil {
		return fileError(path, err)
	}
	return nil
}

// Add makes a new access key and writes it to the key file at path. It returns
// the access key ID, 20 characters, and the secret, 40 characters. The caller
// owns the secret and destroys it; no later call returns it again. With an error
// that matches ErrNotDurable the access key is in the file, and Add returns it
// too; with any other error it returns neither value, and the file is unchanged.
func Add(ctx context.Context, path string, p Provider) (string, enclave.ByteAccess, error) {
	id, err := newAccessKeyID()
	if err != nil {
		return "", nil, fileError(path, err)
	}
	secret, err := newSecret()
	if err != nil {
		return "", nil, fileError(path, err)
	}
	err = update(path, func(doc *document) error {
		return doc.add(ctx, p, id, secret)
	})
	if errors.Is(err, ErrNotDurable) {
		return id, secret, fileError(path, fmt.Errorf("access key %s: %w", id, err))
	}
	if err != nil {
		return "", nil, fileError(path, errors.Join(err, secret.Destroy()))
	}
	return id, secret, nil
}

// Remove removes an access key from the key file at path. An access key that is
// not in the file gives an error that matches ErrKeyNotFound. After an error
// that matches ErrNotDurable the access key is gone from the file.
func Remove(path, accessKeyID string) error {
	err := update(path, func(doc *document) error {
		n := len(doc.Keys)
		doc.Keys = slices.DeleteFunc(doc.Keys, func(e entry) bool { return e.AccessKeyID == accessKeyID })
		if len(doc.Keys) == n {
			return ErrKeyNotFound
		}
		return nil
	})
	if err != nil {
		return fileError(path, err)
	}
	return nil
}

// List returns the access key IDs in the key file at path, in the order of the
// file. It opens no secret.
func List(path string) ([]string, error) {
	doc, err := load(path)
	if err != nil {
		return nil, fileError(path, err)
	}
	ids := make([]string, 0, len(doc.Keys))
	for i := range doc.Keys {
		ids = append(ids, doc.Keys[i].AccessKeyID)
	}
	return ids, nil
}

// Verify reports whether p opens the file key of the key file at path. It opens
// no secret.
func Verify(ctx context.Context, path string, p Provider) error {
	doc, err := load(path)
	if err != nil {
		return fileError(path, err)
	}
	fileKey, err := doc.openFileKey(ctx, p)
	if err == nil {
		err = fileKey.Close()
	}
	if err != nil {
		return fileError(path, err)
	}
	return nil
}

// ProviderName returns the name of the provider that wraps the file key of the
// key file at path: ProviderPassphrase or ProviderXKMS. It needs no key.
func ProviderName(path string) (string, error) {
	doc, err := load(path)
	if err != nil {
		return "", fileError(path, err)
	}
	return doc.Provider, nil
}

// add seals secret under the file key and appends it to the document.
func (d *document) add(ctx context.Context, p Provider, accessKeyID string, secret enclave.ByteAccess) error {
	fileKey, err := d.openFileKey(ctx, p)
	if err != nil {
		return err
	}
	aead, err := gcm.New(fileKey.Handle())
	if err != nil {
		return errors.Join(err, fileKey.Close())
	}
	e, err := seal(aead, d.Version, accessKeyID, secret)
	if err = errors.Join(err, fileKey.Close()); err != nil {
		return fmt.Errorf("access key %s: %w", accessKeyID, err)
	}
	d.Keys = append(d.Keys, e)
	return nil
}

// newAccessKeyID returns a random access key ID. It has 100 random bits, so it
// does not repeat.
func newAccessKeyID() (string, error) {
	id := make([]byte, accessKeyIDSize)
	if err := randomText(id, accessKeyIDAlphabet); err != nil {
		return "", err
	}
	return string(id), nil
}

// newSecret returns a random secret, made in locked memory and read-only.
func newSecret() (enclave.ByteAccess, error) {
	return newLocked(secretSize, func(b []byte) error {
		return randomText(b, secretAlphabet)
	})
}

// newLocked returns size bytes of locked memory that fill has written and that
// are read-only from then on.
func newLocked(size int, fill func([]byte) error) (enclave.ByteAccess, error) {
	mem, err := enclave.NewMemorySized(size)
	if err != nil {
		return nil, err
	}
	err = mem.WithBytes(fill)
	var f enclave.Freezer
	if err == nil && enclave.As(mem, &f) {
		err = f.Freeze()
	}
	if err != nil {
		return nil, errors.Join(err, mem.Destroy())
	}
	return mem, nil
}

// randomText fills b with random characters of alphabet, in place. The length
// of alphabet is a power of two.
func randomText(b []byte, alphabet string) error {
	if _, err := rand.Read(b); err != nil {
		return err
	}
	for i, c := range b {
		b[i] = alphabet[int(c)&(len(alphabet)-1)]
	}
	return nil
}
