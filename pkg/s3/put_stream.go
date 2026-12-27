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

//go:build awss3

package s3

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	// streamPartSize is the part size for a body of unknown length. One part
	// is held in memory, and common.MaxParts of them are about 156 GiB.
	streamPartSize = int64(16 << 20)
	// streamBufferSize is the first size of the part buffer. It doubles as
	// data arrives, so a small body does not cost a whole part of memory.
	streamBufferSize = 64 << 10
	// maxEmptyReads is how many times in a row a reader may return no data
	// and no error before it is given up with io.ErrNoProgress.
	maxEmptyReads = 100
)

// putStream stores a body whose length is not known. A body that fits in one
// part is sent through send as a single PutObject; a longer one goes as a
// multipart upload of at most maxParts parts, with one part in memory at a
// time. Only io.EOF ends the object: any other error of data is returned and
// nothing is stored. A body with more than maxParts parts is errObjectTooLarge.
func (s *S3) putStream(ctx context.Context, in *s3.PutObjectInput, data io.Reader, maxParts int, send func(*s3.PutObjectInput) error) error {
	partSize := streamPartSize
	if s.partSize > 0 {
		partSize = max(s.partSize, int64(common.MinPartSize))
	}
	// The buffer takes one byte more than a part: that byte tells whether the
	// part is the last one, and is the first byte of the next part if not.
	buf, eof, err := fillPart(ctx, data, nil, partSize+1)
	if err != nil {
		return err
	}
	if int64(len(buf)) <= partSize {
		in.Body = bytes.NewReader(buf)
		return send(in)
	}
	return s.uploadParts(ctx, in, func(upload uploadPartFunc) error {
		for n := 1; ; n++ {
			length := min(int64(len(buf)), partSize)
			more := int64(len(buf)) > partSize
			if more && n >= maxParts {
				return fmt.Errorf("%w: a body of unknown size is limited to %d parts of %d bytes", errObjectTooLarge, maxParts, partSize)
			}
			if err := upload(bytes.NewReader(buf[:length]), length); err != nil {
				return err
			}
			if !more {
				return nil
			}
			buf[0] = buf[partSize]
			buf = buf[:1]
			if eof {
				continue
			}
			var err error
			if buf, eof, err = fillPart(ctx, data, buf, partSize+1); err != nil {
				return err
			}
		}
	})
}

// fillPart appends data from r to buf until buf holds limit bytes or r ends,
// and reports whether r ended. io.ReadFull does not fit here: it reports a
// short end as io.ErrUnexpectedEOF, which a reader also returns for a source
// that was cut off. The context is checked before each read, and its error is
// returned; a read that is blocked is not interrupted.
func fillPart(ctx context.Context, r io.Reader, buf []byte, limit int64) (_ []byte, eof bool, err error) {
	empty := 0
	for int64(len(buf)) < limit {
		if err := ctx.Err(); err != nil {
			return buf, false, err
		}
		if len(buf) == cap(buf) {
			grown := make([]byte, len(buf), min(max(2*int64(cap(buf)), streamBufferSize), limit))
			copy(grown, buf)
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		switch {
		case err == io.EOF:
			return buf, true, nil
		case err != nil:
			return buf, false, err
		case n > 0:
			empty = 0
		default:
			if empty++; empty >= maxEmptyReads {
				return buf, false, io.ErrNoProgress
			}
		}
	}
	return buf, false, nil
}
