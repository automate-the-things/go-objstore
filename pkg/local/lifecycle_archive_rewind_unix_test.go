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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errUnsigned = errors.New("the body cannot be read twice")

// signedPut stores what a destination stores that reads the body to sign it,
// goes back to the start and sends it. It asks for the size first.
func signedPut(_ string, r io.Reader) (string, error) {
	body, ok := r.(io.ReadSeeker)
	if !ok {
		return "", errUnsigned
	}
	start, err := body.Seek(0, io.SeekCurrent)
	if err != nil {
		return "", err
	}
	size, err := body.Seek(0, io.SeekEnd)
	if err != nil {
		return "", err
	}
	var sent []byte
	for range 2 {
		if _, err := body.Seek(start, io.SeekStart); err != nil {
			return "", err
		}
		if sent, err = io.ReadAll(body); err != nil {
			return "", err
		}
		if int64(len(sent)) != size {
			return "", io.ErrUnexpectedEOF
		}
	}
	return string(sent), nil
}

// TestArchive_DestinationSignsTheUpload: a destination that reads the body
// twice gets it twice, with and without metadata.
func TestArchive_DestinationSignsTheUpload(t *testing.T) {
	for name, destination := range map[string]common.Archiver{
		"with metadata":    &metadataStore{archiveStore: archiveStore{onPut: signedPut}},
		"without metadata": &archiveStore{onPut: signedPut},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			for key, body := range map[string]string{"logs/a": oldBody, "logs/empty": ""} {
				putOldBody(t, l, key, body)
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
					t.Errorf("ArchiveIfUnmodified(%s) = %v", key, err)
				}
				requireSource(t, l, key, false)
			}
		})
	}
}

// TestArchive_SeekInTheBody: the source goes only when the destination stored
// all of it, wherever it went in the body.
func TestArchive_SeekInTheBody(t *testing.T) {
	const key, body = "logs/a", "0123456789"
	// read reads n bytes of the body.
	read := func(r io.Reader, n int64) (string, error) {
		data, err := io.ReadAll(io.LimitReader(r, n))
		return string(data), err
	}
	for name, tc := range map[string]struct {
		put  func(body io.ReadSeeker) (string, error)
		want error // nil when the source goes
	}{
		"start again in the middle": {func(b io.ReadSeeker) (string, error) {
			if _, err := read(b, 4); err != nil {
				return "", err
			}
			if at, err := b.Seek(-4, io.SeekCurrent); at != 0 || err != nil {
				return "", errors.Join(errDestination, err)
			}
			return read(b, 100)
		}, nil},
		"size in the middle": {func(b io.ReadSeeker) (string, error) {
			first, err := read(b, 4)
			if err != nil {
				return "", err
			}
			if at, err := b.Seek(0, io.SeekEnd); at != int64(len(body)) || err != nil {
				return "", errors.Join(errDestination, err)
			}
			if nothing, err := read(b, 100); nothing != "" || err != nil {
				return "", errors.Join(errDestination, err)
			}
			if _, err := b.Seek(4, io.SeekStart); err != nil {
				return "", err
			}
			rest, err := read(b, 100)
			return first + rest, err
		}, nil},
		"back to the start after all": {func(b io.ReadSeeker) (string, error) {
			all, err := read(b, 100)
			if err != nil {
				return "", err
			}
			_, err = b.Seek(0, io.SeekStart)
			return all, err
		}, nil},
		"half after a rewind": {func(b io.ReadSeeker) (string, error) {
			if _, err := read(b, 100); err != nil {
				return "", err
			}
			if _, err := b.Seek(0, io.SeekStart); err != nil {
				return "", err
			}
			return read(b, 5)
		}, errArchiveNotVerified},
		"left at the end": {func(b io.ReadSeeker) (string, error) {
			_, err := b.Seek(0, io.SeekEnd)
			return "", err
		}, errArchiveNotVerified},
		"over a part": {func(b io.ReadSeeker) (string, error) {
			_, err := b.Seek(5, io.SeekStart)
			return "", err
		}, errBodySeek},
		"back to the middle": {func(b io.ReadSeeker) (string, error) {
			if _, err := read(b, 100); err != nil {
				return "", err
			}
			_, err := b.Seek(-5, io.SeekEnd)
			return "", err
		}, errBodySeek},
		"unknown whence": {func(b io.ReadSeeker) (string, error) {
			_, err := b.Seek(0, 9)
			return "", err
		}, errBodySeek},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldBody(t, l, key, body)
			destination := &archiveStore{onPut: func(_ string, r io.Reader) (string, error) {
				b, ok := r.(io.ReadSeeker)
				if !ok {
					return "", errUnsigned
				}
				return tc.put(b)
			}}
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, tc.want) {
				t.Errorf("ArchiveIfUnmodified() = %v, want %v", err, tc.want)
			}
			requireSource(t, l, key, tc.want != nil)
		})
	}
}

// brokenSeeker reads one byte and then fails, and can seek.
type brokenSeeker struct{ io.Reader }

func (brokenSeeker) Seek(int64, int) (int64, error) { return 0, nil }

// TestArchive_ReadErrorStaysAfterRewind: a destination cannot rewind over a
// read error, so what it stored in spite of it is never taken for the content.
func TestArchive_ReadErrorStaysAfterRewind(t *testing.T) {
	source := brokenSeeker{iotest.TimeoutReader(iotest.OneByteReader(strings.NewReader(oldBody)))}
	body, err := newCopyBody(t.Context(), source, sha256.New())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(body); !errors.Is(err, iotest.ErrTimeout) {
		t.Fatalf("read = %v, want the read error", err)
	}
	if _, err := body.(io.Seeker).Seek(0, io.SeekStart); !errors.Is(err, iotest.ErrTimeout) {
		t.Errorf("Seek() = %v, want the read error", err)
	}
	if err := body.readRest(); !errors.Is(err, iotest.ErrTimeout) {
		t.Errorf("readRest() = %v, want the read error", err)
	}
}

// TestArchive_EncryptedSourceCannotRewind: the content of an object encrypted
// at rest can be read once. A destination that needs it twice reports that, and
// the object stays.
func TestArchive_EncryptedSourceCannotRewind(t *testing.T) {
	l := openStores(t, t.TempDir(), 1)[0]
	l.SetAtRestEncrypterFactory(rotatedFactory("first"))
	putOldObject(t, l, "logs/a")
	destination := &metadataStore{archiveStore: archiveStore{onPut: signedPut}}
	if err := l.ArchiveIfUnmodified(t.Context(), "logs/a", ageOf(t, l, "logs/a"), destination); !errors.Is(err, errUnsigned) {
		t.Errorf("ArchiveIfUnmodified() = %v, want the error of the destination", err)
	}
	requireSource(t, l, "logs/a", true)
}
