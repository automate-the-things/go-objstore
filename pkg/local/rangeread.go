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
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Local implements common.RangeReader.
var _ common.RangeReader = (*Local)(nil)

// objectETag is the ETag of an object file: its modification time in whole
// seconds and its size.
func objectETag(modTime time.Time, size int64) string {
	return fmt.Sprintf("%d-%d", modTime.Unix(), size)
}

// GetRange implements common.RangeReader. The size, the ETag and the bytes
// come from one open handle; a put publishes an object by rename, so the
// handle stays on its revision.
//
// With an at-rest encrypter factory set it returns an error wrapping
// common.ErrNotSupported before it opens the file: each object is encrypted
// as one stream.
func (l *Local) GetRange(ctx context.Context, key string, r common.ByteRange) (*common.RangeResult, error) {
	if l.atRestEncrypterFactory != nil {
		return nil, fmt.Errorf("%w: ranged read of an object encrypted at rest", common.ErrNotSupported)
	}
	if err := l.validateKey(key); err != nil {
		return nil, err
	}
	// Resolve refuses an invalid range whatever the size, so it is checked
	// here before the object is opened.
	if _, _, err := r.Resolve(0); errors.Is(err, common.ErrInvalidArgument) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	file, err := root.Open(rootName(key))
	if err != nil {
		// A key below an object names no object: the path then leads through
		// a file, which is ENOTDIR.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		return nil, err
	}
	res, err := openRange(file, key, r)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return res, nil
}

// openRange resolves r against the open object file. The body of the result
// owns the file; on an error the caller still does.
func openRange(file *os.File, key string, r common.ByteRange) (*common.RangeResult, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		// A directory is a prefix of other keys, not an object.
		return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	offset, length, err := r.Resolve(info.Size())
	if err != nil {
		return nil, err
	}
	return &common.RangeResult{
		Body:   &rangeBody{Reader: io.NewSectionReader(file, offset, length), Closer: file},
		Offset: offset,
		Length: length,
		Size:   info.Size(),
		ETag:   objectETag(info.ModTime(), info.Size()),
	}, nil
}

// rangeBody reads a section of an object file and closes the file.
type rangeBody struct {
	io.Reader
	io.Closer
}
