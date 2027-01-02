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

package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestRangeRead(t *testing.T) {
	storagetest.RunRangeRead(t, func(t *testing.T) common.Storage {
		return newConfigured(t, t.TempDir())
	})
}

func TestRangeRead_AtRestEncryptionRefused(t *testing.T) {
	l, _, _ := newClockedLocal(t, nil)
	if err := l.Put("k", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	l.SetAtRestEncrypterFactory(&errorEncrypterFactory{err: errors.New("must not be asked")})

	// The missing key gives the same answer: the file is not looked up.
	for _, key := range []string{"k", "missing"} {
		res, err := common.ReadRange(context.Background(), l, key, common.ByteRange{Length: 1})
		if !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("%s: err = %v, want ErrNotSupported", key, err)
		}
		if res != nil {
			t.Errorf("%s: result = %+v, want nil", key, res)
		}
	}
}

func TestRangeRead_ETagMatchesMetadata(t *testing.T) {
	ctx := context.Background()
	l, _, _ := newClockedLocal(t, nil)

	check := func(after string) {
		t.Helper()
		md, err := l.GetMetadata(ctx, "k")
		if err != nil {
			t.Fatal(err)
		}
		res, err := l.GetRange(ctx, "k", common.ByteRange{Length: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if md.ETag == "" || res.ETag != md.ETag {
			t.Errorf("after %s: ETag = %q, GetMetadata has %q", after, res.ETag, md.ETag)
		}
		if res.Size != md.Size {
			t.Errorf("after %s: Size = %d, GetMetadata has %d", after, res.Size, md.Size)
		}
	}

	if err := l.PutWithMetadata(ctx, "k", strings.NewReader("first"), nil); err != nil {
		t.Fatal(err)
	}
	check("a put")

	if err := l.UpdateMetadata(ctx, "k", &common.Metadata{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	check("UpdateMetadata")

	id, err := l.InitiateMultipartUpload(ctx, "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := completeOne(t, l, "k", id, "assembled"); err != nil {
		t.Fatal(err)
	}
	check("a multipart completion")
}

// overlapEncrypter stores the bytes as they are. A put asks for Algorithm
// after it published the object file and before it writes the sidecar, and
// between runs there.
type overlapEncrypter struct{ between func() }

func (e *overlapEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (e *overlapEncrypter) Close() error                                  { return nil }
func (e *overlapEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}
func (e *overlapEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}
func (e *overlapEncrypter) DefaultKeyID() string { return "none" }
func (e *overlapEncrypter) KeyID() string        { return "none" }
func (e *overlapEncrypter) Algorithm() string {
	if between := e.between; between != nil {
		e.between = nil
		between()
	}
	return "none"
}

// TestRangeRead_ETagMatchesMetadataAfterOverlappingPuts runs a whole put
// between the object file and the sidecar of another put of the same key. The
// file is then of the one put and the sidecar of the other.
func TestRangeRead_ETagMatchesMetadataAfterOverlappingPuts(t *testing.T) {
	ctx := context.Background()
	l, _, dir := newClockedLocal(t, nil)
	overlapped := false
	outer := newConfigured(t, dir)
	outer.SetAtRestEncrypterFactory(&overlapEncrypter{between: func() {
		overlapped = true
		if err := l.Put("k", strings.NewReader("the longer object")); err != nil {
			t.Error(err)
		}
	}})
	if err := outer.Put("k", strings.NewReader("short")); err != nil {
		t.Fatal(err)
	}
	if !overlapped {
		t.Fatal("the puts did not overlap")
	}

	res, err := l.GetRange(ctx, "k", common.ByteRange{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if got, err := io.ReadAll(res.Body); err != nil || string(got) != "the longer object" {
		t.Fatalf("body = %q, %v, want the object of the inner put", got, err)
	}
	md, err := l.GetMetadata(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if md.ETag != res.ETag || md.Size != res.Size {
		t.Errorf("GetMetadata has size %d ETag %q, GetRange %d and %q", md.Size, md.ETag, res.Size, res.ETag)
	}
	list, err := l.ListWithOptions(ctx, &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Objects) != 1 || list.Objects[0].Metadata.ETag != res.ETag || list.Objects[0].Metadata.Size != res.Size {
		t.Errorf("the listing does not have one object of size %d and ETag %q", res.Size, res.ETag)
	}
}

// TestGetMetadata_ObjectFileMissing checks that a sidecar alone, which a put
// that overlaps a delete can leave, is not the metadata of an object.
func TestGetMetadata_ObjectFileMissing(t *testing.T) {
	l, _, dir := newClockedLocal(t, nil)
	if err := l.Put("k", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "k")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.GetMetadata(context.Background(), "k"); !errors.Is(err, common.ErrMetadataNotFound) {
		t.Errorf("err = %v, want ErrMetadataNotFound", err)
	}
}

// TestGetMetadata_DirectoryAtTheKey checks that a sidecar left alone does not
// describe the directory a later put of a longer key creates at its name.
func TestGetMetadata_DirectoryAtTheKey(t *testing.T) {
	l, _, dir := newClockedLocal(t, nil)
	if err := l.Put("a", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := l.Put("a/b", strings.NewReader("other")); err != nil {
		t.Fatal(err)
	}
	if md, err := l.GetMetadata(context.Background(), "a"); !errors.Is(err, common.ErrMetadataNotFound) {
		t.Errorf("GetMetadata = %+v, %v, want ErrMetadataNotFound", md, err)
	}
	if _, err := l.GetRange(context.Background(), "a", common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("GetRange: err = %v, want ErrKeyNotFound", err)
	}
}

func TestRangeRead_DirectoryIsNotAnObject(t *testing.T) {
	l, _, _ := newClockedLocal(t, nil)
	if err := l.Put("dir/k", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.GetRange(context.Background(), "dir", common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("err = %v, want ErrKeyNotFound", err)
	}
}

func TestRangeRead_KeyBelowAnObject(t *testing.T) {
	l, _, _ := newClockedLocal(t, nil)
	if err := l.Put("a", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a/b", "a/b/c"} {
		if _, err := l.GetRange(context.Background(), key, common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
			t.Errorf("%s: err = %v, want ErrKeyNotFound", key, err)
		}
	}
}

func TestRangeRead_NoPath(t *testing.T) {
	if _, err := (&Local{}).GetRange(context.Background(), "k", common.ByteRange{}); !errors.Is(err, common.ErrPathNotSet) {
		t.Errorf("err = %v, want ErrPathNotSet", err)
	}
}

// openFiles counts the open files of this process with the given path.
func openFiles(t *testing.T, path string) int {
	t.Helper()
	const fdDir = "/proc/self/fd"
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		t.Skipf("the open files of the process cannot be listed: %v", err)
	}
	n := 0
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(fdDir, e.Name())); err == nil && target == path {
			n++
		}
	}
	return n
}

func TestRangeRead_ClosesTheFile(t *testing.T) {
	ctx := context.Background()
	l, _, dir := newClockedLocal(t, nil)
	if err := l.Put("dir/k", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(dir, "dir", "k")

	res, err := l.GetRange(ctx, "dir/k", common.ByteRange{})
	if err != nil {
		t.Fatal(err)
	}
	if n := openFiles(t, object); n != 1 {
		t.Fatalf("%d open files with the body open, want 1", n)
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if n := openFiles(t, object); n != 0 {
		t.Errorf("%d open files after Close, want none", n)
	}

	if _, err := l.GetRange(ctx, "dir/k", common.ByteRange{Offset: 4}); !errors.Is(err, common.ErrRangeNotSatisfiable) {
		t.Fatalf("err = %v, want ErrRangeNotSatisfiable", err)
	}
	if n := openFiles(t, object); n != 0 {
		t.Errorf("%d open files after a range that cannot be satisfied, want none", n)
	}

	if _, err := l.GetRange(ctx, "dir", common.ByteRange{}); !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("err = %v, want ErrKeyNotFound", err)
	}
	if n := openFiles(t, filepath.Dir(object)); n != 0 {
		t.Errorf("%d open directories after a read of a directory, want none", n)
	}
}
