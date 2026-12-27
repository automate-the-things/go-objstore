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
	// streamPartSize is the size of the first parts of a body of unknown length.
	streamPartSize = int64(16 << 20)
	// streamMaxPartSize is the largest part such a body grows to. One part is
	// held in memory, so it bounds the memory of an upload. It also sets the
	// largest body, about 2.9 TiB: parts of common.MaxPartSize, which reach
	// maxObjectSize, would each need 5 GiB of memory.
	streamMaxPartSize = int64(512 << 20)
	// streamGrowEvery is the number of parts after which the size doubles.
	streamGrowEvery = 1000
	// streamBufferSize is the first size of the part buffer. It doubles as
	// data arrives, so a small body does not cost a whole part of memory.
	streamBufferSize = 64 << 10
	// maxEmptyReads is how many times in a row a reader may return no data
	// and no error before it is given up with io.ErrNoProgress.
	maxEmptyReads = 100
)

// partSchedule gives the size of each part of a body whose length is not known.
type partSchedule struct {
	first   int64 // size of the first part
	largest int64 // the size stops to grow here
	every   int   // the size doubles after this many parts
	count   int   // the most parts of one upload
}

// streamSchedule is the schedule of putStream for this backend. A configured
// part size over streamMaxPartSize is used for every part.
func (s *S3) streamSchedule() partSchedule {
	first := streamPartSize
	if s.partSize > 0 {
		first = min(max(s.partSize, int64(common.MinPartSize)), int64(common.MaxPartSize))
	}
	return partSchedule{first: first, largest: max(first, streamMaxPartSize), every: streamGrowEvery, count: common.MaxParts}
}

// size is the size of part n, counted from 1.
func (p partSchedule) size(n int) int64 {
	size := p.first
	for grown := (n - 1) / p.every; grown > 0 && size < p.largest; grown-- {
		size *= 2
	}
	return min(size, p.largest)
}

// total is the size of the largest body the schedule can hold.
func (p partSchedule) total() int64 {
	var sum int64
	for n := 1; n <= p.count; n++ {
		sum += p.size(n)
	}
	return sum
}

// putStream stores a body whose length is not known. A body that fits in one
// part is sent through send as a single PutObject; a longer one goes as a
// multipart upload with the parts of schedule, with one part in memory at a
// time. Only io.EOF ends the object: any other error of data is returned and
// nothing is stored. A body that the schedule cannot hold is errObjectTooLarge.
func (s *S3) putStream(ctx context.Context, in *s3.PutObjectInput, data io.Reader, schedule partSchedule, send func(*s3.PutObjectInput) error) error {
	partSize := schedule.size(1)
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
			if more && n >= schedule.count {
				return fmt.Errorf("%w: a body of unknown size is limited to %d bytes in %d parts", errObjectTooLarge, schedule.total(), schedule.count)
			}
			if err := upload(bytes.NewReader(buf[:length]), length); err != nil {
				return err
			}
			if !more {
				return nil
			}
			buf[0] = buf[partSize]
			buf = buf[:1]
			partSize = schedule.size(n + 1)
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
