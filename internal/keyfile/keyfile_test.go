//go:build unix

package keyfile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/gcm"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

// otherID is a well-formed access key ID that Add did not make.
const otherID = "TEST_ACCESS_KEY_ID_1"

// kekProvider wraps under a random key it holds, so a test does not wait for
// PBKDF2. It records every file key it is given or hands out.
type kekProvider struct {
	kek      enclave.ByteAccess
	fileKeys []enclave.ByteAccess
}

func newKEKProvider(t *testing.T) *kekProvider {
	t.Helper()
	return &kekProvider{kek: randomHandle(t, gcm.KeySize)}
}

func (p *kekProvider) WrapKey(_ context.Context, key enclave.ByteAccess) ([]byte, error) {
	aead, err := gcm.New(p.kek)
	if err != nil {
		return nil, err
	}
	p.fileKeys = append(p.fileKeys, key)
	var wrapped []byte
	err = key.WithBytes(func(b []byte) error {
		wrapped = aead.Seal(nil, nil, b, nil)
		return nil
	})
	return wrapped, err
}

func (p *kekProvider) UnwrapKey(_ context.Context, wrapped []byte) (enclave.ByteAccess, error) {
	aead, err := gcm.New(p.kek)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, wrapped, nil)
	if err != nil {
		return nil, keyseam.ErrUnwrap
	}
	key, err := enclave.NewMemory(plain)
	if err == nil {
		p.fileKeys = append(p.fileKeys, key)
	}
	return key, err
}

func randomHandle(t *testing.T, size int) enclave.ByteAccess {
	t.Helper()
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	h, err := enclave.NewMemory(b)
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	t.Cleanup(func() { _ = h.Destroy() })
	return h
}

func newPassphraseProvider(t *testing.T) *keyseam.PassphraseProvider {
	t.Helper()
	p, err := keyseam.NewPassphraseProvider(randomHandle(t, 24), 0)
	if err != nil {
		t.Fatalf("NewPassphraseProvider: %v", err)
	}
	return p
}

// reveal copies a secret out of locked memory for a comparison.
func reveal(t *testing.T, h enclave.ByteAccess) string {
	t.Helper()
	var s string
	if err := h.WithBytes(func(b []byte) error { s = string(b); return nil }); err != nil {
		t.Fatalf("WithBytes: %v", err)
	}
	return s
}

// newFile creates a key file with n access keys and returns its path, the IDs
// and the secrets.
func newFile(t *testing.T, p Provider, n int) (path string, ids, secrets []string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "keys.json")
	if err := Create(t.Context(), path, ProviderPassphrase, p); err != nil {
		t.Fatalf("Create: %v", err)
	}
	for range n {
		id, secret, err := Add(t.Context(), path, p)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		ids, secrets = append(ids, id), append(secrets, reveal(t, secret))
		if err := secret.Destroy(); err != nil {
			t.Fatalf("Destroy: %v", err)
		}
	}
	return path, ids, secrets
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

// edit changes the document in the file without the checks of update.
func edit(t *testing.T, path string, change func(*document)) {
	t.Helper()
	var doc document
	if err := json.Unmarshal(readFile(t, path), &doc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	change(&doc)
	data, err := json.Marshal(&doc)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	writeFile(t, path, data)
}

// prepareFunc changes the key file at path and returns the path to open.
type prepareFunc func(t *testing.T, path string) string

func chmod(mode fs.FileMode) prepareFunc {
	return func(t *testing.T, path string) string {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
}

func content(data string) prepareFunc {
	return func(t *testing.T, path string) string {
		t.Helper()
		writeFile(t, path, []byte(data))
		return path
	}
}

func change(f func(*document)) prepareFunc {
	return func(t *testing.T, path string) string {
		t.Helper()
		edit(t, path, f)
		return path
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	p := newPassphraseProvider(t)
	path, ids, secrets := newFile(t, p, 2)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	data := readFile(t, path)
	for i := range ids {
		if len(ids[i]) != 20 || len(secrets[i]) != 40 {
			t.Errorf("key %d: %d and %d characters, want 20 and 40", i, len(ids[i]), len(secrets[i]))
		}
		if bytes.Contains(data, []byte(secrets[i])) {
			t.Errorf("key %d: the file holds the plaintext secret", i)
		}
	}

	s, err := Open(t.Context(), path, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// The Store needs neither the provider nor the file after Open.
	if err := p.Close(); err != nil {
		t.Fatalf("Close provider: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	for i, id := range ids {
		principal, secret, err := s.ResolveAccessKey(t.Context(), id)
		if err != nil {
			t.Fatalf("ResolveAccessKey(%s): %v", id, err)
		}
		if reveal(t, secret) != secrets[i] {
			t.Errorf("key %d: the secret is not the one that Add returned", i)
		}
		if principal.ID != "s3key:"+id || len(principal.Roles) != 0 {
			t.Errorf("principal = %q with roles %v, want s3key:%s and none", principal.ID, principal.Roles, id)
		}
	}
	principal, secret, err := s.ResolveAccessKey(t.Context(), otherID)
	if !errors.Is(err, sigv4.ErrUnknownAccessKey) || principal != nil || secret != nil {
		t.Errorf("unknown access key: %v, %v, %v", principal, secret, err)
	}
}

func TestOpenRefuses(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	p := newKEKProvider(t)

	tests := []struct {
		name       string
		prepare    prepareFunc
		provider   Provider // p when nil
		noProvider bool
		ctx        context.Context
		want       error
	}{
		{name: "missing file", want: fs.ErrNotExist, prepare: func(_ *testing.T, path string) string {
			return path + ".missing"
		}},
		{name: "symbolic link", want: ErrNotRegular, prepare: func(t *testing.T, path string) string {
			link := path + ".link"
			if err := os.Symlink(path, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{name: "directory", want: ErrNotRegular, prepare: func(_ *testing.T, path string) string {
			return filepath.Dir(path)
		}},
		{name: "named pipe", want: ErrNotRegular, prepare: func(t *testing.T, path string) string {
			pipe := path + ".pipe"
			if err := syscall.Mkfifo(pipe, 0o600); err != nil {
				t.Fatal(err)
			}
			return pipe
		}},
		{name: "other owner", want: ErrNotOwner, prepare: func(t *testing.T, path string) string {
			if os.Geteuid() != 0 {
				return "/etc/passwd" // root owns it on every unix
			}
			if err := os.Chown(path, 1, -1); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{name: "group can read", want: ErrPermissions, prepare: chmod(0o640)},
		{name: "others can write", want: ErrPermissions, prepare: chmod(0o602)},
		{name: "over 1 MiB", want: ErrTooLarge, prepare: func(t *testing.T, path string) string {
			data := readFile(t, path)
			writeFile(t, path, append(data, bytes.Repeat([]byte(" "), MaxFileSize+1-len(data))...))
			return path
		}},
		{name: "empty file", want: ErrMalformed, prepare: content("")},
		{name: "not JSON", want: ErrMalformed, prepare: content("correct horse battery staple")},
		{name: "no version", want: ErrMalformed, prepare: content(`{"keys":[]}`)},
		{name: "unknown field", want: ErrMalformed, prepare: content(`{"version":1,"horse":true}`)},
		{name: "unknown version", want: ErrUnknownVersion, prepare: content(`{"version":2,"other":true}`)},
		{name: "unknown provider", want: ErrUnknownProvider, prepare: change(func(d *document) { d.Provider = "horse" })},
		{name: "no wrapped key", want: ErrMalformed, prepare: change(func(d *document) { d.WrappedKey = nil })},
		{name: "altered wrapped key", want: keyseam.ErrUnwrap, prepare: change(func(d *document) { d.WrappedKey[20] ^= 1 })},
		{name: "wrong key", want: keyseam.ErrUnwrap, provider: newKEKProvider(t)},
		{name: "no provider", want: keyseam.ErrNilProvider, noProvider: true},
		{name: "altered secret", want: ErrEntry, prepare: change(func(d *document) { d.Keys[1].Secret[0] ^= 1 })},
		{name: "altered nonce", want: ErrEntry, prepare: change(func(d *document) { d.Keys[1].Nonce[0] ^= 1 })},
		{name: "renamed entry", want: ErrEntry, prepare: change(func(d *document) { d.Keys[1].AccessKeyID = otherID })},
		{name: "swapped entries", want: ErrEntry, prepare: change(func(d *document) {
			d.Keys[0].AccessKeyID, d.Keys[1].AccessKeyID = d.Keys[1].AccessKeyID, d.Keys[0].AccessKeyID
		})},
		{name: "entry of another file", want: ErrEntry, prepare: func(t *testing.T, path string) string {
			other, _, _ := newFile(t, p, 1)
			var doc document
			if err := json.Unmarshal(readFile(t, other), &doc); err != nil {
				t.Fatal(err)
			}
			edit(t, path, func(d *document) { d.Keys = append(d.Keys, doc.Keys[0]) })
			return path
		}},
		{name: "repeated ID", want: ErrDuplicateKey, prepare: change(func(d *document) { d.Keys = append(d.Keys, d.Keys[0]) })},
		{name: "malformed ID", want: ErrMalformed, prepare: change(func(d *document) { d.Keys[1].AccessKeyID = "horse/with/slashes" })},
		{name: "short ID", want: ErrMalformed, prepare: change(func(d *document) { d.Keys[1].AccessKeyID = otherID[:15] })},
		{name: "short nonce", want: ErrMalformed, prepare: change(func(d *document) { d.Keys[1].Nonce = d.Keys[1].Nonce[1:] })},
		{name: "secret without a tag", want: ErrMalformed, prepare: change(func(d *document) { d.Keys[1].Secret = d.Keys[1].Secret[:tagSize-1] })},
		{name: "short secret", want: ErrShortSecret, prepare: func(t *testing.T, path string) string {
			addSecret(t, path, p, MinSecretSize-1)
			return path
		}},
		{name: "no key", want: ErrNoKeys, prepare: change(func(d *document) { d.Keys = nil })},
		{name: "context ended", want: context.Canceled, ctx: canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, _, secrets := newFile(t, p, 2)
			if tt.prepare != nil {
				path = tt.prepare(t, path)
			}
			provider, ctx := tt.provider, tt.ctx
			if provider == nil && !tt.noProvider {
				provider = p
			}
			if ctx == nil {
				ctx = t.Context()
			}
			mem := &recordingMemory{}
			s, err := open(ctx, path, provider, mem.New)
			if !errors.Is(err, tt.want) {
				t.Fatalf("open: %v, want %v", err, tt.want)
			}
			if s != nil {
				t.Error("open returned a Store with an error")
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the file", err)
			}
			for _, word := range append(secrets, "horse", "'c'") {
				if strings.Contains(err.Error(), word) {
					t.Errorf("error %q holds content of the file", err)
				}
			}
			checkDestroyed(t, "secret", mem.handles)
			checkDestroyed(t, "file key", p.fileKeys)
		})
	}
}

func TestOpenRefusesWrongPassphrase(t *testing.T) {
	t.Parallel()
	path, _, _ := newFile(t, newPassphraseProvider(t), 1)
	s, err := Open(t.Context(), path, newPassphraseProvider(t))
	if !errors.Is(err, keyseam.ErrUnwrap) || s != nil {
		t.Errorf("Open = %v, %v, want ErrUnwrap", s, err)
	}
}

// TestOpenAcceptsShortestSecret is the accepted side of the short secret case.
func TestOpenAcceptsShortestSecret(t *testing.T) {
	p := newKEKProvider(t)
	path, _, _ := newFile(t, p, 0)
	addSecret(t, path, p, MinSecretSize)
	s, err := Open(t.Context(), path, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestOpenWithoutLockedMemory(t *testing.T) {
	p := newKEKProvider(t)
	path, _, _ := newFile(t, p, 3)
	mem := &recordingMemory{failAt: 3}
	s, err := open(t.Context(), path, p, mem.New)
	if !errors.Is(err, enclave.ErrLockedMemoryUnavailable) || s != nil {
		t.Errorf("open = %v, %v, want ErrLockedMemoryUnavailable", s, err)
	}
	if len(mem.handles) != 2 {
		t.Errorf("%d secrets were opened before the refusal, want 2", len(mem.handles))
	}
	checkDestroyed(t, "secret", mem.handles)
	checkDestroyed(t, "file key", p.fileKeys)
}

func TestCloseDestroysSecrets(t *testing.T) {
	p := newKEKProvider(t)
	path, ids, _ := newFile(t, p, 2)
	s, err := Open(t.Context(), path, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	checkDestroyed(t, "file key", p.fileKeys)
	var handles []enclave.ByteAccess
	for _, id := range ids {
		_, secret, err := s.ResolveAccessKey(t.Context(), id)
		if err != nil {
			t.Fatalf("ResolveAccessKey: %v", err)
		}
		if !secret.IsAlive() {
			t.Fatal("the secret is destroyed before Close")
		}
		handles = append(handles, secret)
	}
	for range 2 {
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	checkDestroyed(t, "secret", handles)
	for i, h := range handles {
		if err := h.WithBytes(func([]byte) error { return nil }); !errors.Is(err, enclave.ErrEnclaveDestroyed) {
			t.Errorf("WithBytes after Close: %v, want ErrEnclaveDestroyed", err)
		}
		_, secret, err := s.ResolveAccessKey(t.Context(), ids[i])
		if !errors.Is(err, enclave.ErrEnclaveDestroyed) || secret != nil {
			t.Errorf("ResolveAccessKey after Close = %v, %v, want ErrEnclaveDestroyed", secret, err)
		}
	}
}

func TestCreateRefuses(t *testing.T) {
	p := newKEKProvider(t)
	path, _, _ := newFile(t, p, 1)
	before := readFile(t, path)
	if err := Create(t.Context(), path, ProviderPassphrase, p); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Create over a file: %v, want ErrExist", err)
	}
	if !bytes.Equal(readFile(t, path), before) {
		t.Error("Create changed the file that exists")
	}
	path += ".other"
	if err := Create(t.Context(), path, "other", p); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("Create with an unknown provider: %v, want ErrUnknownProvider", err)
	}
	if err := Create(t.Context(), path, ProviderXKMS, nil); !errors.Is(err, keyseam.ErrNilProvider) {
		t.Errorf("Create with no provider: %v, want ErrNilProvider", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused Create left a file: %v", err)
	}
}

func TestRemoveAndList(t *testing.T) {
	p := newKEKProvider(t)
	path, ids, _ := newFile(t, p, 3)
	checkList(t, path, ids)
	if err := Remove(path, ids[1]); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	checkList(t, path, []string{ids[0], ids[2]})
	if err := Remove(path, ids[1]); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("second Remove: %v, want ErrKeyNotFound", err)
	}
	checkList(t, path, []string{ids[0], ids[2]})

	s, err := Open(t.Context(), path, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()
	if _, _, err := s.ResolveAccessKey(t.Context(), ids[1]); !errors.Is(err, sigv4.ErrUnknownAccessKey) {
		t.Errorf("removed access key: %v, want ErrUnknownAccessKey", err)
	}
	if _, err := List(path + ".missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("List of a missing file: %v, want ErrNotExist", err)
	}
}

// TestChangeRefused checks that a change that fails leaves the file as it was
// and no temporary file behind.
func TestChangeRefused(t *testing.T) {
	p := newKEKProvider(t)
	tests := []struct {
		name     string
		prepare  prepareFunc
		provider Provider
		want     error
	}{
		{name: "wrong key", provider: newKEKProvider(t), want: keyseam.ErrUnwrap},
		{name: "file check", provider: p, prepare: chmod(0o644), want: ErrPermissions},
		{name: "malformed file", provider: p, prepare: content("{}"), want: ErrMalformed},
		{name: "full file", provider: p, want: ErrTooLarge, prepare: func(t *testing.T, path string) string {
			size := len(readFile(t, path))
			edit(t, path, func(d *document) { d.Keys[0].Secret = make([]byte, (MaxFileSize-size)/4*3) })
			return path
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, _, _ := newFile(t, p, 1)
			if tt.prepare != nil {
				path = tt.prepare(t, path)
			}
			before := readFile(t, path)
			id, secret, err := Add(t.Context(), path, tt.provider)
			if !errors.Is(err, tt.want) || id != "" || secret != nil {
				t.Errorf("Add = %q, %v, %v, want %v", id, secret, err, tt.want)
			}
			if !bytes.Equal(readFile(t, path), before) {
				t.Error("a refused Add changed the file")
			}
			if _, err := os.Lstat(path + newSuffix); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused Add left a temporary file: %v", err)
			}
			checkDestroyed(t, "file key", p.fileKeys)
		})
	}
}

// noDirSync makes the sync of the directory of path fail: the process can change
// its entries but not open it.
func noDirSync(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens every directory")
	}
	dir := filepath.Dir(path)
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
}

// TestChangeNotDurable checks that a change whose directory is not synced is
// told apart from one that was not made, and that Add keeps its access key.
func TestChangeNotDurable(t *testing.T) {
	p := newKEKProvider(t)
	path, ids, _ := newFile(t, p, 1)
	noDirSync(t, path)

	id, secret, err := Add(t.Context(), path, p)
	if !errors.Is(err, ErrNotDurable) || !errors.Is(err, fs.ErrPermission) || secret == nil {
		t.Fatalf("Add = %q, %v, %v, want an access key and ErrNotDurable", id, secret, err)
	}
	defer func() { _ = secret.Destroy() }()
	if !strings.Contains(err.Error(), id) {
		t.Errorf("error %q does not name access key %s", err, id)
	}
	checkList(t, path, append(ids, id))
	store, err := Open(t.Context(), path, p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	_, stored, err := store.ResolveAccessKey(t.Context(), id)
	if err != nil {
		t.Fatalf("ResolveAccessKey: %v", err)
	}
	if reveal(t, stored) != reveal(t, secret) {
		t.Error("the secret in the file is not the one Add returned")
	}

	if err := Remove(path, id); !errors.Is(err, ErrNotDurable) {
		t.Errorf("Remove: %v, want ErrNotDurable", err)
	}
	checkList(t, path, ids)
	if err := Remove(path, id); !errors.Is(err, ErrKeyNotFound) || errors.Is(err, ErrNotDurable) {
		t.Errorf("Remove of a missing access key: %v, want only ErrKeyNotFound", err)
	}
	other := filepath.Join(filepath.Dir(path), "other.json")
	if err := Create(t.Context(), other, ProviderPassphrase, p); !errors.Is(err, ErrNotDurable) {
		t.Errorf("Create: %v, want ErrNotDurable", err)
	}
	checkList(t, other, []string{})
}

func TestChangeBusy(t *testing.T) {
	p := newKEKProvider(t)
	path, ids, _ := newFile(t, p, 1)
	writeFile(t, path+newSuffix, nil)
	if _, _, err := Add(t.Context(), path, p); !errors.Is(err, ErrBusy) {
		t.Errorf("Add during a change: %v, want ErrBusy", err)
	}
	if err := Remove(path, ids[0]); !errors.Is(err, ErrBusy) {
		t.Errorf("Remove during a change: %v, want ErrBusy", err)
	}
	if _, err := os.Lstat(path + newSuffix); err != nil {
		t.Errorf("the temporary file of the other change is gone: %v", err)
	}
	checkList(t, path, ids)
}

// TestFormat opens an entry with the additional data written out, so a change
// of the format does not pass unseen.
func TestFormat(t *testing.T) {
	p := newKEKProvider(t)
	path, ids, secrets := newFile(t, p, 1)
	var doc struct {
		Version    int    `json:"version"`
		Provider   string `json:"provider"`
		WrappedKey []byte `json:"wrapped_key"`
		Keys       []struct {
			AccessKeyID string `json:"access_key_id"`
			Nonce       []byte `json:"nonce"`
			Secret      []byte `json:"secret"`
		} `json:"keys"`
	}
	dec := json.NewDecoder(bytes.NewReader(readFile(t, path)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if doc.Version != 1 || doc.Provider != "passphrase" || len(doc.Keys) != 1 || doc.Keys[0].AccessKeyID != ids[0] {
		t.Fatalf("document = %+v", doc)
	}
	fileKey, err := p.UnwrapKey(t.Context(), doc.WrappedKey)
	if err != nil {
		t.Fatalf("UnwrapKey: %v", err)
	}
	defer func() { _ = fileKey.Destroy() }()
	aead, err := gcm.New(fileKey)
	if err != nil {
		t.Fatalf("gcm.New: %v", err)
	}
	sealed := append(bytes.Clone(doc.Keys[0].Nonce), doc.Keys[0].Secret...)
	plain, err := aead.Open(nil, nil, sealed, []byte("objstore-s3-keys\x00\x00\x00\x01"+ids[0]))
	if err != nil || string(plain) != secrets[0] {
		t.Errorf("the entry does not open with the documented additional data: %v", err)
	}
}

func FuzzParse(f *testing.F) {
	valid, err := (&document{
		Version: formatVersion, Provider: ProviderPassphrase, WrappedKey: []byte{1},
		Keys: []entry{{AccessKeyID: otherID, Nonce: make([]byte, nonceSize), Secret: make([]byte, tagSize+MinSecretSize)}},
	}).encode()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add(append(bytes.Clone(valid), valid...))
	f.Add(valid[:len(valid)/2])
	f.Add([]byte(`{"version":1,"provider":"xkms","wrapped_key":"AA==","keys":null}`))
	f.Add([]byte(`{"version":1,"provider":"passphrase","wrapped_key":"*"}`))
	f.Add([]byte(`{"version":4294967296}`))
	f.Add([]byte(`{"version":2}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := parse(data)
		if err != nil {
			if doc != nil {
				t.Error("parse returned a document with an error")
			}
			return
		}
		if doc.Version != formatVersion || !knownProvider(doc.Provider) || len(doc.WrappedKey) == 0 {
			t.Errorf("parse accepted %q", data)
		}
		seen := map[string]bool{}
		for _, e := range doc.Keys {
			if seen[e.AccessKeyID] || !validAccessKeyID(e.AccessKeyID) ||
				len(e.Nonce) != nonceSize || len(e.Secret) < tagSize+MinSecretSize {
				t.Errorf("parse accepted the entry %+v", e)
			}
			seen[e.AccessKeyID] = true
		}
		out, err := doc.encode()
		if errors.Is(err, ErrTooLarge) {
			return
		}
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		again, err := parse(out)
		if err != nil || !reflect.DeepEqual(again, doc) {
			t.Errorf("parse of the encoded document = %+v, %v, want %+v", again, err, doc)
		}
	})
}

// recordingMemory is enclave.NewMemory that keeps the handles it made. When
// failAt is set, that call finds no locked memory.
type recordingMemory struct {
	handles []enclave.ByteAccess
	failAt  int
}

func (m *recordingMemory) New(b []byte) (enclave.ByteAccess, error) {
	if m.failAt > 0 && len(m.handles)+1 == m.failAt {
		enclave.Wipe(b)
		return nil, enclave.ErrLockedMemoryUnavailable
	}
	h, err := enclave.NewMemory(b)
	if err == nil {
		m.handles = append(m.handles, h)
	}
	return h, err
}

func checkDestroyed(t *testing.T, what string, handles []enclave.ByteAccess) {
	t.Helper()
	for i, h := range handles {
		if h.IsAlive() {
			t.Errorf("%s %d is not destroyed", what, i)
		}
	}
}

func checkList(t *testing.T, path string, want []string) {
	t.Helper()
	got, err := List(path)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, %v, want %v", got, err, want)
	}
}

// addSecret adds an entry with a secret of the given size, which Add never
// makes.
func addSecret(t *testing.T, path string, p Provider, size int) {
	t.Helper()
	secret := randomHandle(t, size)
	// The result of a short secret does not parse, so it is checked by Open.
	err := update(path, func(d *document) error {
		return d.add(t.Context(), p, otherID, secret)
	})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
}
