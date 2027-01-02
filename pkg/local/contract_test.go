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

package local_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// newStorage returns a local store in a fresh directory.
func newStorage(t *testing.T) common.Storage {
	t.Helper()
	s := local.New()
	if err := s.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if c, ok := s.(interface{ Close() }); ok {
		t.Cleanup(c.Close)
	}
	return s
}

func TestStorageContract(t *testing.T) {
	storagetest.Run(t, newStorage)
}

// atRestHeader precedes the content headerEncrypter stores.
const atRestHeader = "at-rest:"

var errNoHeader = errors.New("stored content has no at-rest header")

// headerEncrypter stands for an at-rest encrypter: what it stores differs from
// the plaintext and is longer. It is its own factory.
type headerEncrypter struct{}

func (headerEncrypter) Encrypt(_ context.Context, plaintext io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(atRestHeader), plaintext)), nil
}

func (headerEncrypter) Decrypt(_ context.Context, ciphertext io.Reader) (io.ReadCloser, error) {
	b, err := io.ReadAll(ciphertext)
	if err != nil {
		return nil, err
	}
	plaintext, ok := strings.CutPrefix(string(b), atRestHeader)
	if !ok {
		return nil, errNoHeader
	}
	return io.NopCloser(strings.NewReader(plaintext)), nil
}

func (headerEncrypter) Algorithm() string { return "header" }
func (headerEncrypter) KeyID() string     { return "test" }

func (e headerEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (headerEncrypter) DefaultKeyID() string                            { return "test" }
func (headerEncrypter) Close() error                                    { return nil }

// TestEncryptedStorageContract runs the suite over a store that encrypts at
// rest, whose metadata size is the length of the encrypted content.
func TestEncryptedStorageContract(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) common.Storage {
		s := newStorage(t)
		l, ok := s.(interface {
			SetAtRestEncrypterFactory(factory common.EncrypterFactory)
		})
		if !ok {
			t.Fatalf("%T takes no at-rest encrypter", s)
		}
		l.SetAtRestEncrypterFactory(headerEncrypter{})
		return s
	}, storagetest.WithStoredSize(func(plaintext int64) int64 {
		return plaintext + int64(len(atRestHeader))
	}), storagetest.WithStoreFields(map[string]string{
		"at_rest_encryption_algorithm": "header",
		"at_rest_encryption_key_id":    "test",
	}))
}

// errStream is the error of a decrypting stream that fails to close.
var errStream = errors.New("stream does not close")

// trackingEncrypter is headerEncrypter that keeps every source it is given to
// decrypt. Its decrypting stream closes as closeStream says.
type trackingEncrypter struct {
	headerEncrypter
	sources     []io.Reader
	decryptErr  error
	closeStream func(source io.Reader) error
}

func (e *trackingEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }

func (e *trackingEncrypter) Decrypt(ctx context.Context, ciphertext io.Reader) (io.ReadCloser, error) {
	e.sources = append(e.sources, ciphertext)
	if e.decryptErr != nil {
		return nil, e.decryptErr
	}
	r, err := e.headerEncrypter.Decrypt(ctx, ciphertext)
	if err != nil {
		return nil, err
	}
	return trackedStream{r, func() error { return e.closeStream(ciphertext) }}, nil
}

type trackedStream struct {
	io.Reader
	closeFn func() error
}

func (s trackedStream) Close() error { return s.closeFn() }

// closed fails the test unless the encrypter was given n sources and each of
// them is closed.
func (e *trackingEncrypter) closed(t *testing.T, n int) {
	t.Helper()
	if len(e.sources) != n {
		t.Fatalf("Decrypt got %d sources, want %d", len(e.sources), n)
	}
	for i, src := range e.sources {
		if _, err := src.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
			t.Errorf("read of source %d = %v, want fs.ErrClosed: the file is still open", i, err)
		}
	}
}

// newTrackedStorage returns a local store that encrypts with enc and holds the
// object "k" with the content "body".
func newTrackedStorage(t *testing.T, enc *trackingEncrypter) *local.Local {
	t.Helper()
	l, ok := newStorage(t).(*local.Local)
	if !ok {
		t.Fatal("local.New returns no *local.Local")
	}
	l.SetAtRestEncrypterFactory(enc)
	if err := l.Put("k", strings.NewReader("body")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return l
}

// TestEncryptedReadClosesFile checks that a read of an encrypted object closes
// the object file with the stream, whatever the encrypter does with its source.
func TestEncryptedReadClosesFile(t *testing.T) {
	for name, tc := range map[string]struct {
		closeStream func(io.Reader) error
		want        error
	}{
		"stream leaves its source open": {func(io.Reader) error { return nil }, nil},
		"stream fails to close":         {func(io.Reader) error { return errStream }, errStream},
		"stream closes its source": {func(source io.Reader) error {
			if c, ok := source.(io.Closer); ok {
				return c.Close()
			}
			return nil
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			enc := &trackingEncrypter{closeStream: tc.closeStream}
			r, err := newTrackedStorage(t, enc).Get("k")
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if b, err := io.ReadAll(r); err != nil || string(b) != "body" {
				t.Errorf("content = %q, %v, want body", b, err)
			}
			if err := r.Close(); !errors.Is(err, tc.want) {
				t.Errorf("Close = %v, want %v", err, tc.want)
			}
			enc.closed(t, 1)
		})
	}

	t.Run("decrypt fails", func(t *testing.T) {
		enc := &trackingEncrypter{decryptErr: errNoHeader}
		if _, err := newTrackedStorage(t, enc).Get("k"); !errors.Is(err, errNoHeader) {
			t.Errorf("Get = %v, want %v", err, errNoHeader)
		}
		enc.closed(t, 1)
	})

	t.Run("archive", func(t *testing.T) {
		enc := &trackingEncrypter{closeStream: func(io.Reader) error { return nil }}
		if err := newTrackedStorage(t, enc).Archive("k", newStorage(t)); err != nil {
			t.Errorf("Archive: %v", err)
		}
		enc.closed(t, 1)
	})
}

// TestUpdateMetadataKeepsAtRestFields checks that the fields which record the
// at-rest encryption are the store's alone: an update neither drops nor sets
// them, and does not change the map of the caller.
func TestUpdateMetadataKeepsAtRestFields(t *testing.T) {
	fields := map[string]string{
		"at_rest_encryption_algorithm": "header",
		"at_rest_encryption_key_id":    "test",
	}
	forged := map[string]string{"owner": "alice", "At_Rest_Encryption_Key_ID": "x", "at_rest_encryption_key_id": "y"}

	encrypted := newTrackedStorage(t, &trackingEncrypter{})
	plain := newStorage(t)
	if err := plain.Put("k", strings.NewReader("body")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	withOwner := maps.Clone(fields)
	withOwner["owner"] = "alice"
	for name, tc := range map[string]struct {
		s    common.Storage
		md   *common.Metadata
		want map[string]string
	}{
		"nil metadata":               {encrypted, nil, fields},
		"fields of the caller":       {encrypted, &common.Metadata{Custom: maps.Clone(forged)}, withOwner},
		"store without an encrypter": {plain, &common.Metadata{Custom: maps.Clone(forged)}, map[string]string{"owner": "alice"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.s.UpdateMetadata(t.Context(), "k", tc.md); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			got, err := tc.s.GetMetadata(t.Context(), "k")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if !maps.Equal(got.Custom, tc.want) {
				t.Errorf("Custom = %v, want %v", got.Custom, tc.want)
			}
			if tc.md != nil && !maps.Equal(tc.md.Custom, forged) {
				t.Errorf("the map of the caller is now %v", tc.md.Custom)
			}
		})
	}
}

// cancelReader cancels a context when its content is first read.
type cancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return r.Reader.Read(p)
}

// TestLocalExpectations covers what local does beyond the contract.
func TestLocalExpectations(t *testing.T) {
	s := newStorage(t)

	if err := s.Delete("missing"); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("Delete of a missing key = %v, want ErrKeyNotFound", err)
	}

	md := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "alice"}}
	if err := s.PutWithMetadata(t.Context(), "m", strings.NewReader("x"), md); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	got, err := s.GetMetadata(t.Context(), "m")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got.ContentType != "text/plain" || !maps.Equal(got.Custom, map[string]string{"owner": "alice"}) {
		t.Errorf("metadata after PutWithMetadata = %+v", got)
	}

	// A context cancelled during the copy does not stop the write.
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.PutWithContext(ctx, "late", cancelReader{strings.NewReader("whole"), cancel}); err != nil {
		t.Errorf("PutWithContext cancelled during the copy = %v, want nil", err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("the context was not cancelled during the copy")
	}
	r, err := s.Get("late")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = r.Close() }()
	if b, err := io.ReadAll(r); err != nil || string(b) != "whole" {
		t.Errorf("content after the cancelled write = %q, %v, want whole", b, err)
	}

	if err := s.PutWithContext(ctx, "early", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Errorf("PutWithContext with a cancelled context = %v, want context.Canceled", err)
	}
	if ok, err := s.Exists(t.Context(), "early"); err != nil || ok {
		t.Errorf("Exists(early) = %v, %v, want false", ok, err)
	}
}
