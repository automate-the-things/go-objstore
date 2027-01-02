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
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
)

const rangeObject = "0123456789"

// newRangeStore returns a store whose bucket holds data under "k".
func newRangeStore(t *testing.T, data string) (*S3, *fakeS3) {
	t.Helper()
	f := newFakeS3("bucket")
	s := &S3{svc: f, bucket: "bucket"}
	if err := s.PutWithContext(context.Background(), "k", strings.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return s, f
}

// assertNoOpenBody checks that every body the fake handed out is closed.
func assertNoOpenBody(t *testing.T, f *fakeS3) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openBodies != 0 {
		t.Errorf("%d response bodies left open", f.openBodies)
	}
}

// wholeObject answers with the whole object, as an endpoint that ignores the
// Range header does.
func wholeObject(data string) func(*s3.GetObjectOutput) {
	return func(out *s3.GetObjectOutput) {
		out.ContentRange = nil
		out.ContentLength = aws.Int64(int64(len(data)))
		out.Body.(*fakeBody).Reader = bytes.NewReader([]byte(data))
	}
}

func TestRangeRead(t *testing.T) {
	storagetest.RunRangeRead(t, func(*testing.T) common.Storage {
		return &S3{svc: newFakeS3("bucket"), bucket: "bucket"}
	})
}

func TestGetRange_SendsRangeHeader(t *testing.T) {
	tests := []struct {
		name string
		r    common.ByteRange
		want string
	}{
		{"offset and length", common.ByteRange{Offset: 2, Length: 3}, "bytes=2-4"},
		{"open end", common.ByteRange{Offset: 2}, "bytes=2-"},
		{"suffix", common.ByteRange{Length: 3, Suffix: true}, "bytes=-3"},
		{"zero value", common.ByteRange{}, "bytes=0-"},
		{"end past the largest int64", common.ByteRange{Offset: 2, Length: math.MaxInt64}, "bytes=2-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newRangeStore(t, rangeObject)
			res, err := s.GetRange(context.Background(), "k", tt.r)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if got := aws.StringValue(f.getInput.Range); got != tt.want {
				t.Errorf("Range = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetRange_MapsContentRange(t *testing.T) {
	s, f := newRangeStore(t, rangeObject)
	// A HeadObject would fail: every value is from the GetObject answer.
	f.errs["HeadObject"] = errors.New("unexpected HeadObject")
	res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 7, Length: 100})
	if err != nil {
		t.Fatal(err)
	}
	if res.Offset != 7 || res.Length != 3 || res.Size != 10 {
		t.Errorf("offset %d length %d size %d, want 7, 3 and 10", res.Offset, res.Length, res.Size)
	}
	if want := etagOf([]byte(rangeObject)); res.ETag != want {
		t.Errorf("ETag = %q, want %q", res.ETag, want)
	}
	got, err := io.ReadAll(res.Body)
	if err != nil || string(got) != "789" {
		t.Errorf("body = %q, %v, want 789", got, err)
	}
	if err := res.Body.Close(); err != nil {
		t.Error(err)
	}
	assertNoOpenBody(t, f)
}

func TestGetRange_ContentRangeUnitInAnyCase(t *testing.T) {
	for _, unit := range []string{"bytes", "Bytes", "BYTES"} {
		s, f := newRangeStore(t, rangeObject)
		f.answerRange = func(out *s3.GetObjectOutput) { out.ContentRange = aws.String(unit + " 2-4/10") }
		res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
		if err != nil {
			t.Errorf("%s: %v", unit, err)
			continue
		}
		got, err := io.ReadAll(res.Body)
		if err != nil || string(got) != "234" {
			t.Errorf("%s: body = %q, %v, want 234", unit, got, err)
		}
		_ = res.Body.Close()
	}
}

// TestGetRange_NoContentLength checks the body of an answer whose length only
// the Content-Range names, as a chunked answer is.
func TestGetRange_NoContentLength(t *testing.T) {
	tests := []struct {
		name, sent, want string
		wantErr          error
	}{
		{"all bytes", "234", "234", nil},
		{"too many bytes", "2345", "234", common.ErrNotSupported},
		{"too few bytes", "23", "23", io.ErrUnexpectedEOF},
		{"no bytes", "", "", io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newRangeStore(t, rangeObject)
			f.answerRange = func(out *s3.GetObjectOutput) {
				out.ContentLength = nil
				out.Body.(*fakeBody).Reader = strings.NewReader(tt.sent)
			}
			res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
			if err != nil {
				t.Fatal(err)
			}
			if res.Length != 3 {
				t.Errorf("Length = %d, want 3", res.Length)
			}
			got, err := io.ReadAll(res.Body)
			if string(got) != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("body = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
			if err := res.Body.Close(); err != nil {
				t.Error(err)
			}
			assertNoOpenBody(t, f)
		})
	}
}

// servedS3 is an S3 over the client of the SDK, whose requests handler answers.
func servedS3(t *testing.T, handler http.HandlerFunc) *S3 {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return signingS3(t, &partServer{Server: srv})
}

// rangeAnswer answers a GetObject with status, contentRange and body, chunked
// when contentLength is negative, and a HeadObject with size.
func rangeAnswer(status int, contentRange string, contentLength int, body string, size int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"tag"`)
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			return
		}
		if contentRange != "" {
			w.Header().Set("Content-Range", contentRange)
		}
		if contentLength >= 0 {
			w.Header().Set("Content-Length", strconv.Itoa(contentLength))
		}
		w.WriteHeader(status)
		// A flush before the end makes the answer a chunked one.
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, body)
	}
}

// TestGetRange_AnswerRefused checks answers that contradict the request or
// themselves, as the SDK hands them on.
func TestGetRange_AnswerRefused(t *testing.T) {
	tests := []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"whole object with the range asked for, chunked", rangeAnswer(http.StatusOK, "bytes 2-4/10", -1, rangeObject, 10)},
		{"200 with the range", rangeAnswer(http.StatusOK, "bytes 2-4/10", 3, "234", 10)},
		{"range of a non-empty object without a body", rangeAnswer(http.StatusPartialContent, "bytes 2-4/10", 0, "", 10)},
		{"other range of a non-empty object without a body", rangeAnswer(http.StatusPartialContent, "bytes 0-2/10", 0, "", 10)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := servedS3(t, tt.answer)
			res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
			if !errors.Is(err, common.ErrNotSupported) || errors.Is(err, common.ErrUnavailable) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if res != nil {
				_ = res.Body.Close()
				t.Errorf("result %+v, want none", res)
			}
		})
	}
}

// TestGetRange_EmptyObjectAnswer checks the answers an endpoint gives for a
// range of an empty object in place of a 416.
func TestGetRange_EmptyObjectAnswer(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"200": rangeAnswer(http.StatusOK, "", 0, "", 0),
		"206": rangeAnswer(http.StatusPartialContent, "bytes 0--1/0", 0, "", 0),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := servedS3(t, answer).GetRange(context.Background(), "k", common.ByteRange{})
			var unsatisfiable *common.RangeNotSatisfiableError
			if !errors.As(err, &unsatisfiable) || unsatisfiable.Size != 0 {
				t.Errorf("err = %v, want *RangeNotSatisfiableError with size 0", err)
			}
		})
	}
}

// TestGetRange_ChunkedBody checks the end of a chunked answer as the SDK hands
// it on.
func TestGetRange_ChunkedBody(t *testing.T) {
	tests := []struct {
		name, sent, want string
		wantErr          error
	}{
		{"the range", "234", "234", nil},
		{"longer", "23456789", "234", common.ErrNotSupported},
		{"shorter", "23", "23", io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := servedS3(t, rangeAnswer(http.StatusPartialContent, "bytes 2-4/10", -1, tt.sent, 10))
			res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			got, err := io.ReadAll(res.Body)
			if string(got) != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("body = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
			if _, again := res.Body.Read(make([]byte, 1)); tt.wantErr == common.ErrNotSupported && !errors.Is(again, tt.wantErr) {
				t.Errorf("the next Read = %v, want %v", again, tt.wantErr)
			}
		})
	}
}

// TestGetRange_ExactReadDoesNotWait reads the bytes of the range and closes the
// body while the endpoint holds the answer open.
func TestGetRange_ExactReadDoesNotWait(t *testing.T) {
	s := servedS3(t, func(w http.ResponseWriter, r *http.Request) {
		rangeAnswer(http.StatusPartialContent, "bytes 2-4/10", -1, "234", 10)(w, r)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})
	res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	got := make([]byte, res.Length)
	go func() {
		_, err := io.ReadFull(res.Body, got)
		done <- errors.Join(err, res.Body.Close())
	}()
	select {
	case err := <-done:
		if err != nil || string(got) != "234" {
			t.Errorf("body = %q, %v, want 234", got, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read of the range waits for the end of the answer")
	}
}

func TestGetRange_NotConfigured(t *testing.T) {
	manager, err := NewManager(map[string]string{"region": "us-east-1", "endpoint": "http://localhost:9000"}, noCreds)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		store common.Storage
		want  error
	}{
		{"New", New(), common.ErrNotConfigured},
		{"NewManager", manager, common.ErrBucketNotSet},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := common.ReadRange(context.Background(), tt.store, "k", common.ByteRange{}); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestGetRange_416(t *testing.T) {
	past := common.ByteRange{Offset: 10}

	t.Run("size is returned", func(t *testing.T) {
		s, _ := newRangeStore(t, rangeObject)
		_, err := s.GetRange(context.Background(), "k", past)
		var unsatisfiable *common.RangeNotSatisfiableError
		if !errors.As(err, &unsatisfiable) || unsatisfiable.Size != 10 {
			t.Errorf("err = %v, want *RangeNotSatisfiableError with size 10", err)
		}
	})
	t.Run("size cannot be read", func(t *testing.T) {
		s, f := newRangeStore(t, rangeObject)
		f.errs["HeadObject"] = sdkFailure("NotFound", 404)
		_, err := s.GetRange(context.Background(), "k", past)
		assertKeyNotFound(t, err)
	})
	for name, length := range map[string]*int64{"no size named": nil, "negative size": aws.Int64(-1)} {
		t.Run(name, func(t *testing.T) {
			s, f := newRangeStore(t, rangeObject)
			f.answerHead = func(out *s3.HeadObjectOutput) { out.ContentLength = length }
			_, err := s.GetRange(context.Background(), "k", past)
			if !errors.Is(err, common.ErrNotSupported) || errors.Is(err, common.ErrRangeNotSatisfiable) {
				t.Errorf("err = %v, want ErrNotSupported and no size", err)
			}
		})
	}
	t.Run("object replaced before the size is read", func(t *testing.T) {
		s, f := newRangeStore(t, rangeObject)
		f.errs["GetObject"] = sdkFailure("InvalidRange", 416)
		_, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 9})
		if !errors.Is(err, common.ErrUnavailable) {
			t.Errorf("err = %v, want ErrUnavailable", err)
		}
	})
	t.Run("replacement is too short as well", func(t *testing.T) {
		s, f := newRangeStore(t, strings.Repeat("x", 20))
		f.errs["GetObject"] = sdkFailure("InvalidRange", 416)
		// The size is the one the HeadObject finds, not that of the revision
		// the GetObject refused.
		_, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 100})
		var unsatisfiable *common.RangeNotSatisfiableError
		if !errors.As(err, &unsatisfiable) || unsatisfiable.Size != 20 {
			t.Errorf("err = %v, want *RangeNotSatisfiableError with size 20", err)
		}
	})
	for name, contentRange := range map[string]*string{
		"empty object with a 200": nil,
		"empty object with a 206": aws.String("bytes 0--1/0"),
	} {
		t.Run(name, func(t *testing.T) {
			s, f := newRangeStore(t, rangeObject)
			f.answerRange = func(out *s3.GetObjectOutput) {
				wholeObject("")(out)
				out.ContentRange = contentRange
				f.buckets["bucket"].objects["k"].data = nil
			}
			_, err := s.GetRange(context.Background(), "k", common.ByteRange{Length: 1, Suffix: true})
			var unsatisfiable *common.RangeNotSatisfiableError
			if !errors.As(err, &unsatisfiable) || unsatisfiable.Size != 0 {
				t.Errorf("err = %v, want *RangeNotSatisfiableError with size 0", err)
			}
			assertNoOpenBody(t, f)
		})
	}
}

func TestGetRange_RangeIgnoredByEndpoint(t *testing.T) {
	contentRange := func(v string) func(*s3.GetObjectOutput) {
		return func(out *s3.GetObjectOutput) { out.ContentRange = aws.String(v) }
	}
	tests := []struct {
		name   string
		answer func(*s3.GetObjectOutput)
	}{
		{"whole object", wholeObject(rangeObject)},
		{"empty Content-Range", contentRange("")},
		{"other bytes", contentRange("bytes 0-2/10")},
		{"fewer bytes", contentRange("bytes 2-3/10")},
		{"size not named", contentRange("bytes 2-4/*")},
		{"other unit", contentRange("items 2-4/10")},
		{"no unit", contentRange("2-4/10")},
		{"no last byte", contentRange("bytes 2/10")},
		{"range past the size named", contentRange("bytes 2-4/2")},
		{"length of other bytes", func(out *s3.GetObjectOutput) { out.ContentLength = aws.Int64(10) }},
		{"no ETag", func(out *s3.GetObjectOutput) { out.ETag = nil }},
		{"empty ETag", func(out *s3.GetObjectOutput) { out.ETag = aws.String("") }},
		{"empty quoted ETag", func(out *s3.GetObjectOutput) { out.ETag = aws.String(`""`) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newRangeStore(t, rangeObject)
			f.answerRange = tt.answer
			res, err := s.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 3})
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if res != nil {
				t.Errorf("result %+v with an error", res)
			}
			assertNoOpenBody(t, f)
		})
	}
}
