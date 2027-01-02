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
	"errors"
	"io"
	"slices"
	"testing"
	"testing/iotest"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func newStreamStore() (*S3, *classRecorder) {
	r := newClassRecorder()
	return &S3{svc: r, bucket: "bucket-one", partSize: common.MinPartSize}, r
}

// nothingStored fails the test when a failed Put left an object or an upload.
func nothingStored(t *testing.T, r *classRecorder) {
	t.Helper()
	b := r.buckets["bucket-one"]
	if len(b.objects) != 0 || len(b.uploads) != 0 {
		t.Errorf("objects = %d, open uploads = %d, want none", len(b.objects), len(b.uploads))
	}
}

// A body goes as one PutObject when it fits in a part, the exact fit
// included, and as a multipart upload when it does not.
func TestS3_PutStream_Sizes(t *testing.T) {
	const part = common.MinPartSize
	for _, tt := range []struct {
		name        string
		size        int
		puts, parts int
	}{
		{"empty", 0, 1, 0},
		{"one byte", 1, 1, 0},
		{"exactly one part", part, 1, 0},
		{"one part and one byte", part + 1, 0, 2},
		{"exactly two parts", 2 * part, 0, 2},
		{"three parts", 2*part + 3, 0, 3},
	} {
		data := patterned(tt.size)
		for name, body := range map[string]io.Reader{
			"EOF after the data": onlyReader{bytes.NewReader(data)},
			"EOF with the data":  onlyReader{iotest.DataErrReader(bytes.NewReader(data))},
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				s, r := newStreamStore()
				if err := s.Put("k", body); err != nil {
					t.Fatalf("Put: %v", err)
				}
				if o := r.buckets["bucket-one"].objects["k"]; o == nil || !bytes.Equal(o.data, data) {
					t.Errorf("stored %d bytes, want the %d written", len(r.object("k")), len(data))
				}
				if r.puts != tt.puts || len(r.bodyTypes) != tt.parts {
					t.Errorf("puts = %d, parts = %d, want %d and %d", r.puts, len(r.bodyTypes), tt.puts, tt.parts)
				}
				if n := len(r.buckets["bucket-one"].uploads); n != 0 || r.aborts != 0 {
					t.Errorf("open uploads = %d, aborts = %d", n, r.aborts)
				}
			})
		}
	}
}

// countingReader counts the bytes read from it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// A part is sent before the next one is read, but for the byte that shows
// that there is a next one.
func TestS3_PutStream_ReadsOnePartAhead(t *testing.T) {
	s, r := newStreamStore()
	src := &countingReader{r: bytes.NewReader(patterned(3*common.MinPartSize + 1))}
	sent := 0
	r.onUploadPart = func(context.Context) {
		sent++
		if most := sent*common.MinPartSize + 1; src.n > most {
			t.Errorf("part %d: %d bytes read, want at most %d", sent, src.n, most)
		}
	}
	if err := s.Put("k", src); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if sent != 4 {
		t.Errorf("parts = %d, want 4", sent)
	}
}

// Metadata, content headers and storage class are carried both ways.
func TestS3_PutStream_CarriesMetadata(t *testing.T) {
	md := &common.Metadata{ContentType: "text/plain", ContentEncoding: "gzip", Custom: map[string]string{"a": "b"}}
	for name, size := range map[string]int{"single": 10, "multipart": common.MinPartSize + 1} {
		t.Run(name, func(t *testing.T) {
			s, r := newStreamStore()
			s.storageClass = string(types.StorageClassStandardIa)
			if err := s.PutWithMetadata(context.Background(), "k", onlyReader{bytes.NewReader(patterned(size))}, md); err != nil {
				t.Fatalf("PutWithMetadata: %v", err)
			}
			o := r.buckets["bucket-one"].objects["k"]
			if o == nil {
				t.Fatal("no object stored")
			}
			if aws.ToString(o.ctype) != "text/plain" || aws.ToString(o.cenc) != "gzip" || o.meta["a"] != "b" {
				t.Errorf("type %q, encoding %q, custom %v", aws.ToString(o.ctype), aws.ToString(o.cenc), o.meta)
			}
			classes := append(append([]string{}, r.putClasses...), r.createClasses...)
			if len(classes) != 1 || classes[0] != "STANDARD_IA" {
				t.Errorf("storage classes = %v, want one STANDARD_IA", classes)
			}
		})
	}
}

// emptyReader never returns data, an error or an end.
type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, nil }

// Only io.EOF ends the object. A reader that fails, in any part, stores
// nothing.
func TestS3_PutStream_ReaderError(t *testing.T) {
	boom := errors.New("boom")
	for _, tt := range []struct {
		name string
		tail io.Reader
		want error
	}{
		{"error", iotest.ErrReader(boom), boom},
		{"unexpected EOF", iotest.ErrReader(io.ErrUnexpectedEOF), io.ErrUnexpectedEOF},
		{"no progress", emptyReader{}, io.ErrNoProgress},
	} {
		for where, size := range map[string]int{
			"at the start":          0,
			"in the first part":     10,
			"after the first part":  common.MinPartSize,
			"in the second part":    common.MinPartSize + 10,
			"after the second part": 2 * common.MinPartSize,
		} {
			t.Run(tt.name+"/"+where, func(t *testing.T) {
				s, r := newStreamStore()
				body := io.MultiReader(bytes.NewReader(patterned(size)), tt.tail)
				if err := s.Put("k", body); !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
				nothingStored(t, r)
				if r.puts != 0 {
					t.Errorf("PutObject calls = %d, want 0", r.puts)
				}
				wantAborts := 0
				if size > common.MinPartSize {
					wantAborts = 1
				}
				if r.aborts != wantAborts || len(r.createClasses) != wantAborts {
					t.Errorf("creates = %d, aborts = %d, want %d of each", len(r.createClasses), r.aborts, wantAborts)
				}
			})
		}
	}
}

// A canceled context stops the read of the body and stores nothing.
func TestS3_PutStream_CanceledContext(t *testing.T) {
	t.Run("before the first part", func(t *testing.T) {
		s, r := newStreamStore()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		src := &countingReader{r: bytes.NewReader(patterned(10))}
		if err := s.PutWithContext(ctx, "k", src); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if src.n != 0 || r.puts != 0 {
			t.Errorf("read %d bytes, PutObject calls = %d, want none", src.n, r.puts)
		}
		nothingStored(t, r)
	})
	t.Run("after a part", func(t *testing.T) {
		s, r := newStreamStore()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.onUploadPart = func(context.Context) { cancel() }
		src := &countingReader{r: bytes.NewReader(patterned(3 * common.MinPartSize))}
		if err := s.PutWithContext(ctx, "k", src); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if src.n > common.MinPartSize+1 {
			t.Errorf("read %d bytes after the cancel", src.n-common.MinPartSize-1)
		}
		if r.aborts != 1 {
			t.Errorf("aborts = %d, want 1", r.aborts)
		}
		nothingStored(t, r)
	})
}

// A failed request aborts the upload.
// cancelingReader gives short reads of r and calls cancel with the read that
// follows skip bytes. It counts the reads made after that one.
type cancelingReader struct {
	r      io.Reader
	skip   int
	cancel context.CancelFunc
	done   bool
	late   int
}

func (c *cancelingReader) Read(p []byte) (int, error) {
	if c.done {
		c.late++
	}
	if c.skip > 0 {
		n, err := c.r.Read(p[:min(len(p), c.skip)])
		c.skip -= n
		return n, err
	}
	n, err := c.r.Read(p[:min(len(p), 10)])
	if !c.done {
		c.done = true
		c.cancel()
	}
	return n, err
}

// A cancel inside a part stops the read of that part: the reader is not called
// again, and an upload that is open is aborted.
func TestS3_PutStream_CanceledInsideAPart(t *testing.T) {
	for name, tt := range map[string]struct{ skip, parts, aborts int }{
		"first part":  {0, 0, 0},
		"second part": {common.MinPartSize + 1, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, r := newStreamStore()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			src := &cancelingReader{r: bytes.NewReader(patterned(tt.skip + 1000)), skip: tt.skip, cancel: cancel}
			if err := s.PutWithContext(ctx, "k", src); !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
			if src.late != 0 {
				t.Errorf("reads after the cancel = %d, want 0", src.late)
			}
			if r.puts != 0 || len(r.bodyTypes) != tt.parts || r.aborts != tt.aborts {
				t.Errorf("puts = %d, parts = %d, aborts = %d, want 0, %d and %d", r.puts, len(r.bodyTypes), r.aborts, tt.parts, tt.aborts)
			}
			nothingStored(t, r)
		})
	}
}

func TestS3_PutStream_RequestFailureAborts(t *testing.T) {
	boom := errors.New("boom")
	for op, aborts := range map[string]int{"CreateMultipartUpload": 0, "UploadPart": 1, "CompleteMultipartUpload": 1} {
		t.Run(op, func(t *testing.T) {
			s, r := newStreamStore()
			r.errs[op] = boom
			if err := s.Put("k", onlyReader{bytes.NewReader(patterned(common.MinPartSize + 1))}); !errors.Is(err, boom) {
				t.Errorf("err = %v, want %v", err, boom)
			}
			if r.aborts != aborts {
				t.Errorf("aborts = %d, want %d", r.aborts, aborts)
			}
			nothingStored(t, r)
		})
	}
}

// A body may fill the last allowed part, and not one byte more.
func TestS3_PutStream_PartLimit(t *testing.T) {
	put := func(size int) (*classRecorder, error) {
		s, r := newStreamStore()
		in := &s3.PutObjectInput{Bucket: aws.String("bucket-one"), Key: aws.String("k")}
		schedule := s.streamSchedule()
		schedule.count = 2
		return r, s.putStream(context.Background(), in, onlyReader{bytes.NewReader(patterned(size))}, schedule, func(*s3.PutObjectInput) error {
			return errors.New("sent as a single PutObject")
		})
	}
	r, err := put(2 * common.MinPartSize)
	if err != nil || len(r.object("k")) != 2*common.MinPartSize {
		t.Errorf("at the limit: err = %v, stored %d bytes", err, len(r.object("k")))
	}
	r, err = put(2*common.MinPartSize + 1)
	if !errors.Is(err, errObjectTooLarge) || !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("over the limit: err = %v, want errObjectTooLarge", err)
	}
	if r.aborts != 1 {
		t.Errorf("aborts = %d, want 1", r.aborts)
	}
	nothingStored(t, r)
}

// A reader that has a Seek method but cannot seek is streamed as well.
// The parts of a stream grow, so that 10,000 of them hold far more than the
// first size would allow, and stop at the bound on the memory of an upload.
func TestS3_StreamSchedule(t *testing.T) {
	const mib = int64(1 << 20)
	for _, tt := range []struct {
		name           string
		partSize       int64
		first, largest int64
		total          int64
	}{
		// 1000 parts of each of 16, 32, 64, 128 and 256 MiB, then 5000 of 512.
		{"default", 0, 16 * mib, 512 * mib, 3056000 * mib},
		{"under the S3 minimum", 1, 5 * mib, 512 * mib, 2171000 * mib},
		{"over the bound", 600 * mib, 600 * mib, 600 * mib, 6000000 * mib},
		{"over the S3 maximum", common.MaxPartSize + 1, common.MaxPartSize, common.MaxPartSize, maxObjectSize},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := (&S3{partSize: tt.partSize}).streamSchedule()
			if p.count != common.MaxParts {
				t.Errorf("parts = %d, want %d", p.count, common.MaxParts)
			}
			var sum, last int64
			for n := 1; n <= p.count; n++ {
				size := p.size(n)
				if size < common.MinPartSize || size > common.MaxPartSize || size < last {
					t.Fatalf("part %d has %d bytes after a part of %d", n, size, last)
				}
				sum, last = sum+size, size
			}
			if p.size(1) != tt.first || last != tt.largest {
				t.Errorf("parts from %d to %d bytes, want %d to %d", p.size(1), last, tt.first, tt.largest)
			}
			if sum != tt.total || p.total() != tt.total {
				t.Errorf("sum = %d, total = %d, want %d", sum, p.total(), tt.total)
			}
		})
	}
}

// partSizes records the size of each part sent.
type partSizes struct {
	*classRecorder
	sizes []int64
}

func (r *partSizes) UploadPart(ctx context.Context, in *s3.UploadPartInput, o ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	r.sizes = append(r.sizes, aws.ToInt64(in.ContentLength))
	return r.classRecorder.UploadPart(ctx, in, o...)
}

// Parts of different sizes still make up the body that was read.
func TestS3_PutStream_GrowingParts(t *testing.T) {
	const part = common.MinPartSize
	s, rec := newStreamStore()
	r := &partSizes{classRecorder: rec}
	s.svc = r
	data := patterned(5*part + 1)
	in := &s3.PutObjectInput{Bucket: aws.String("bucket-one"), Key: aws.String("k")}
	schedule := partSchedule{first: part, largest: 2 * part, every: 1, count: 4}
	if err := s.putStream(context.Background(), in, onlyReader{bytes.NewReader(data)}, schedule, nil); err != nil {
		t.Fatalf("putStream: %v", err)
	}
	if want := []int64{part, 2 * part, 2 * part, 1}; !slices.Equal(r.sizes, want) {
		t.Errorf("part sizes = %v, want %v", r.sizes, want)
	}
	if !bytes.Equal(r.object("k"), data) {
		t.Errorf("stored %d bytes, want the %d written", len(r.object("k")), len(data))
	}
}

func TestS3_PutStream_BrokenSeeker(t *testing.T) {
	s, r := newStreamStore()
	pr, pw := io.Pipe()
	data := patterned(common.MinPartSize + 1)
	go func() {
		_, err := pw.Write(data)
		pw.CloseWithError(err)
	}()
	if err := s.Put("k", noSeek{pr}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !bytes.Equal(r.object("k"), data) || len(r.bodyTypes) != 2 {
		t.Errorf("stored %d bytes in %d parts", len(r.object("k")), len(r.bodyTypes))
	}
}

// noSeek fails every Seek, as os.Stdin does on a pipe.
type noSeek struct{ io.Reader }

func (noSeek) Seek(int64, int) (int64, error) { return 0, errors.New("illegal seek") }
