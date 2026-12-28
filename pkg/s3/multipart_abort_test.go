//go:build awss3

package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// A failed auto-multipart put whose abort also fails keeps the class of the
// first error and names the abort error in its text.
func TestS3_Put_AutoMultipart_AbortFails(t *testing.T) {
	data := patterned(2*common.MinPartSize + 1)
	boom := errors.New("boom")
	r := newClassRecorder()
	r.errs["UploadPart"] = boom
	r.errs["AbortMultipartUpload"] = awsErr(codeNoSuchUpload)
	s := &S3{svc: r, bucket: "bucket-one", multipartThreshold: 1, partSize: common.MinPartSize}
	err := s.PutWithMetadata(context.Background(), "big", bytes.NewReader(data), nil)
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the part error", err)
	}
	checkCleanupText(t, err)
	if r.aborts != 1 {
		t.Errorf("aborts = %d, want 1", r.aborts)
	}
}

// checkCleanupText checks that err names a failed abort in its text only.
func checkCleanupText(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, common.ErrUploadNotFound) {
		t.Errorf("err = %v, want the abort error as text only", err)
	}
	if err == nil || !strings.Contains(err.Error(), "cleanup: ") || !strings.Contains(err.Error(), common.ErrUploadNotFound.Error()) {
		t.Errorf("err = %v, want a text that names the cleanup", err)
	}
}

// A copy that lost its condition stays a conflict when the abort finds no upload.
func TestS3_CopyMultipart_ConflictWithFailedAbort(t *testing.T) {
	for _, code := range []string{codePreconditionFailed, codeConditionalConflict} {
		t.Run(code, func(t *testing.T) {
			f := &selfCopyFake{etag: aws.String(`"read"`), completeErr: awsErr(code), abortErr: awsErr(codeNoSuchUpload)}
			err := f.update()
			if !errors.Is(err, ErrObjectChanged) || !errors.Is(err, common.ErrFailedPrecondition) {
				t.Errorf("err = %v, want ErrObjectChanged", err)
			}
			if got := common.Classify(err); got != common.CodeFailedPrecondition {
				t.Errorf("Classify = %v, want %v", got, common.CodeFailedPrecondition)
			}
			checkCleanupText(t, err)
			if len(f.aborted) != 1 {
				t.Errorf("aborted = %v, want one abort", f.aborted)
			}
		})
	}
}

// An error without a class stays without one when the abort runs into its timeout:
// the request itself did not time out.
func TestS3_Multipart_AbortTimeoutGivesNoClass(t *testing.T) {
	boom := errors.New("boom")
	for name, run := range map[string]func() error{
		"put": func() error {
			r := newClassRecorder()
			r.errs["UploadPart"] = boom
			r.onAbort = func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}
			s := &S3{svc: r, bucket: "bucket-one", multipartThreshold: 1, partSize: common.MinPartSize, abortTimeout: time.Millisecond}
			return s.PutWithMetadata(context.Background(), "big", bytes.NewReader(patterned(common.MinPartSize+1)), nil)
		},
		"copy": func() error {
			f := &selfCopyFake{etag: aws.String(`"read"`), completeErr: boom, abortErr: context.DeadlineExceeded}
			return f.update()
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := run()
			if !errors.Is(err, boom) || !strings.Contains(err.Error(), "cleanup: abort of the upload timed out") {
				t.Fatalf("err = %v, want the first error and the text of the abort timeout", err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v wraps context.DeadlineExceeded", err)
			}
			if got, want := common.Classify(err), common.Classify(boom); got != want {
				t.Errorf("Classify = %v, want %v", got, want)
			}
		})
	}
}

// restoreFailingSeeker seeks normally until it has been sent to its end, then
// fails to seek back: the reader is left at EOF.
type restoreFailingSeeker struct {
	*bytes.Reader
	err   error
	atEnd bool
}

func (r *restoreFailingSeeker) Seek(offset int64, whence int) (int64, error) {
	if r.atEnd && whence == io.SeekStart {
		return 0, r.err
	}
	n, err := r.Reader.Seek(offset, whence)
	if whence == io.SeekEnd {
		r.atEnd = true
	}
	return n, err
}

func TestS3_Put_SeekRestoreFails(t *testing.T) {
	boom := errors.New("cannot seek back")
	for _, threshold := range []int64{1, 1 << 30} {
		r := newClassRecorder()
		s := &S3{svc: r, bucket: "bucket-one", multipartThreshold: threshold, partSize: common.MinPartSize}
		body := &restoreFailingSeeker{Reader: bytes.NewReader([]byte("payload")), err: boom}
		err := s.PutWithMetadata(context.Background(), "k", body, nil)
		var restoreErr *seekRestoreError
		if !errors.As(err, &restoreErr) || !errors.Is(err, boom) {
			t.Errorf("threshold %d: err = %v, want a *seekRestoreError wrapping the seek error", threshold, err)
		}
		if r.puts != 0 || len(r.createClasses) != 0 {
			t.Errorf("threshold %d: puts = %d, creates = %d, want nothing sent", threshold, r.puts, len(r.createClasses))
		}
	}
}

func TestPartBody_SeekRestoreFails(t *testing.T) {
	boom := errors.New("cannot seek back")
	body := &restoreFailingSeeker{Reader: bytes.NewReader([]byte("part")), err: boom}
	if _, _, _, err := partBody(body, 4); !errors.Is(err, boom) {
		t.Errorf("err = %v, want the restore error", err)
	}
}

func TestSeekExtent_SeekEndFails(t *testing.T) {
	// SeekEnd fails but the reader can be put back: stream it.
	r := readSeeker{Reader: bytes.NewReader(nil), Seeker: &endFailingSeeker{}}
	if _, _, ok, err := seekExtent(r); ok || err != nil {
		t.Errorf("ok = %v, err = %v, want false, nil", ok, err)
	}
	// SeekEnd fails and so does the restore: report it.
	r = readSeeker{Reader: bytes.NewReader(nil), Seeker: &endFailingSeeker{failRestore: true}}
	if _, _, _, err := seekExtent(r); err == nil {
		t.Error("err = nil, want a restore error")
	}
}

type endFailingSeeker struct{ failRestore bool }

func (s *endFailingSeeker) Seek(_ int64, whence int) (int64, error) {
	switch {
	case whence == io.SeekEnd:
		return 0, errors.New("no end")
	case whence == io.SeekStart && s.failRestore:
		return 0, errors.New("no restore")
	}
	return 0, nil
}
