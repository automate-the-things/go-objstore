package keyfile

import (
	"bytes"
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/gcm"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
)

const (
	// formatVersion is the only version of the document that is read and
	// written.
	formatVersion = 1

	// sealContext starts the additional data of every sealed secret.
	sealContext = "objstore-s3-keys"

	nonceSize = 12
	tagSize   = gcm.Overhead - nonceSize

	// An access key ID has the length and the characters that AWS documents.
	minAccessKeyID = 16
	maxAccessKeyID = 128
)

// document is the content of a key file.
type document struct {
	Version    uint32  `json:"version"`
	Provider   string  `json:"provider"`
	WrappedKey []byte  `json:"wrapped_key"`
	Keys       []entry `json:"keys"`
}

// entry is one access key. Secret is the sealed secret with its tag.
type entry struct {
	AccessKeyID string `json:"access_key_id"`
	Nonce       []byte `json:"nonce"`
	Secret      []byte `json:"secret"`
}

// parse reads a document and checks everything that needs no key. The JSON
// decoder's errors quote their input, which may be a secret when the path names
// the wrong file, so they are not passed on.
func parse(data []byte) (*document, error) {
	// The version comes first: another version may have other fields.
	var head struct {
		Version *uint32 `json:"version"`
	}
	if err := json.Unmarshal(data, &head); err != nil || head.Version == nil {
		return nil, ErrMalformed
	}
	if *head.Version != formatVersion {
		return nil, fmt.Errorf("%w %d", ErrUnknownVersion, *head.Version)
	}

	var doc document
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, ErrMalformed
	}
	if !knownProvider(doc.Provider) {
		return nil, ErrUnknownProvider
	}
	if len(doc.WrappedKey) == 0 {
		return nil, fmt.Errorf("%w: no wrapped_key", ErrMalformed)
	}
	seen := make(map[string]bool, len(doc.Keys))
	for i := range doc.Keys {
		e := &doc.Keys[i]
		if !validAccessKeyID(e.AccessKeyID) {
			return nil, fmt.Errorf("%w: keys[%d]: malformed access key ID", ErrMalformed, i)
		}
		if seen[e.AccessKeyID] {
			return nil, fmt.Errorf("%w %s", ErrDuplicateKey, e.AccessKeyID)
		}
		seen[e.AccessKeyID] = true
		if len(e.Nonce) != nonceSize || len(e.Secret) < tagSize {
			return nil, fmt.Errorf("%w: access key %s: wrong length of nonce or secret", ErrMalformed, e.AccessKeyID)
		}
		if len(e.Secret)-tagSize < MinSecretSize {
			return nil, fmt.Errorf("access key %s: %w", e.AccessKeyID, ErrShortSecret)
		}
	}
	return &doc, nil
}

// encode returns the document as it is written.
func (d *document) encode() ([]byte, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if len(data) > MaxFileSize {
		return nil, ErrTooLarge
	}
	return data, nil
}

// openFileKey unwraps the file key with p. The caller closes it.
func (d *document) openFileKey(ctx context.Context, p Provider) (*keyseam.DataKey, error) {
	key, err := keyseam.OpenDataKey(ctx, p, d.WrappedKey)
	if err != nil {
		return nil, fmt.Errorf("unwrap the file key of provider %s: %w", d.Provider, err)
	}
	return key, nil
}

// seal returns the entry of an access key with secret sealed under aead.
func seal(aead cipher.AEAD, version uint32, accessKeyID string, secret enclave.ByteAccess) (entry, error) {
	// The gcm AEAD's NonceSize is 0: it draws the 96-bit nonce itself and puts
	// it in front of the sealed secret.
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return entry{}, err
	}
	var sealed []byte
	err := secret.WithBytes(func(b []byte) error {
		sealed = aead.Seal(nil, nonce, b, additionalData(version, accessKeyID))
		return nil
	})
	if err != nil {
		return entry{}, err
	}
	return entry{
		AccessKeyID: accessKeyID,
		Nonce:       sealed[:nonceSize:nonceSize],
		Secret:      sealed[nonceSize:],
	}, nil
}

// open returns the secret of the entry. The caller wipes it.
func (e *entry) open(aead cipher.AEAD, version uint32) ([]byte, error) {
	sealed := make([]byte, 0, len(e.Nonce)+len(e.Secret))
	sealed = append(append(sealed, e.Nonce...), e.Secret...)
	plain, err := aead.Open(nil, nil, sealed, additionalData(version, e.AccessKeyID))
	if err != nil {
		return nil, fmt.Errorf("access key %s: %w", e.AccessKeyID, ErrEntry)
	}
	return plain, nil
}

// additionalData binds a sealed secret to the version and the access key ID.
// The fields before the ID have a fixed length, so no two inputs give the same
// bytes.
func additionalData(version uint32, accessKeyID string) []byte {
	ad := make([]byte, 0, len(sealContext)+4+len(accessKeyID))
	ad = append(ad, sealContext...)
	ad = binary.BigEndian.AppendUint32(ad, version)
	return append(ad, accessKeyID...)
}

func knownProvider(name string) bool {
	return name == ProviderPassphrase || name == ProviderXKMS
}

// validAccessKeyID reports whether id has 16 to 128 ASCII letters, digits and
// underscores.
func validAccessKeyID(id string) bool {
	if len(id) < minAccessKeyID || len(id) > maxAccessKeyID {
		return false
	}
	for _, c := range []byte(id) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
		default:
			return false
		}
	}
	return true
}
