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
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// lockedFake holds one version of an object in a bucket with versions. HEAD
// names the Object Lock settings only when the test puts them there, as S3 does
// for a caller that may not read them.
type lockedFake struct {
	*taggedFake
	retention    *types.ObjectLockRetention
	retentionErr error
	hold         types.ObjectLockLegalHoldStatus
	holdErr      error
	copied       *s3.CopyObjectInput
	afterRead    func(*lockedFake) // runs with the first part copy
}

func newLockedFake(size int64) *lockedFake {
	f := &lockedFake{taggedFake: &taggedFake{partCopyFake: newPartCopyFake(size)}}
	f.headObjectOutput.VersionId = aws.String("v1")
	return f
}

func (f *lockedFake) GetObjectRetention(_ context.Context, in *s3.GetObjectRetentionInput, _ ...func(*s3.Options)) (*s3.GetObjectRetentionOutput, error) {
	if aws.ToString(in.VersionId) != "v1" {
		return nil, awsErr("NoSuchVersion")
	}
	return &s3.GetObjectRetentionOutput{Retention: f.retention}, f.retentionErr
}

func (f *lockedFake) GetObjectLegalHold(_ context.Context, in *s3.GetObjectLegalHoldInput, _ ...func(*s3.Options)) (*s3.GetObjectLegalHoldOutput, error) {
	if aws.ToString(in.VersionId) != "v1" {
		return nil, awsErr("NoSuchVersion")
	}
	return &s3.GetObjectLegalHoldOutput{LegalHold: &types.ObjectLockLegalHold{Status: f.hold}}, f.holdErr
}

func (f *lockedFake) CopyObject(_ context.Context, in *s3.CopyObjectInput, _ ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	f.copied = in
	return &s3.CopyObjectOutput{}, nil
}

func (f *lockedFake) UploadPartCopy(ctx context.Context, in *s3.UploadPartCopyInput, opts ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	if len(f.parts) == 0 && f.afterRead != nil {
		f.afterRead(f)
	}
	return f.taggedFake.UploadPartCopy(ctx, in, opts...)
}

func (f *lockedFake) update() error {
	st := &S3{svc: f, bucket: "test-bucket"}
	return st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
}

// published reports whether a new version was written, and the settings that the
// request for it names.
func (f *lockedFake) published() (ok bool, mode types.ObjectLockMode, until time.Time, hold types.ObjectLockLegalHoldStatus) {
	switch {
	case f.copied != nil:
		return true, f.copied.ObjectLockMode, aws.ToTime(f.copied.ObjectLockRetainUntilDate), f.copied.ObjectLockLegalHoldStatus
	case f.complete != nil:
		return true, f.create.ObjectLockMode, aws.ToTime(f.create.ObjectLockRetainUntilDate), f.create.ObjectLockLegalHoldStatus
	}
	return false, "", time.Time{}, ""
}

// bothCopies runs test for an object that one request copies and for one that is
// copied part by part.
func bothCopies(t *testing.T, test func(t *testing.T, f *lockedFake)) {
	t.Helper()
	for name, size := range map[string]int64{"one request": 1, "parts": maxCopyObjectSize + 1} {
		t.Run(name, func(t *testing.T) { test(t, newLockedFake(size)) })
	}
}

// The new version has the legal hold and the retention of the old one. A
// retention that has ended cannot be set again and protects nothing.
func TestS3_UpdateMetadata_KeepsObjectLock(t *testing.T) {
	later, past := time.Now().Add(48*time.Hour), time.Now().Add(-time.Hour)
	const on, off = types.ObjectLockLegalHoldStatusOn, types.ObjectLockLegalHoldStatusOff
	retain := func(mode types.ObjectLockRetentionMode, until time.Time) *types.ObjectLockRetention {
		return &types.ObjectLockRetention{Mode: mode, RetainUntilDate: &until}
	}
	for _, tt := range []struct {
		name  string
		setup func(*lockedFake)
		mode  types.ObjectLockMode
		until time.Time
		hold  types.ObjectLockLegalHoldStatus
	}{
		{"compliance", func(f *lockedFake) { f.retention = retain(types.ObjectLockRetentionModeCompliance, later) }, types.ObjectLockModeCompliance, later, ""},
		{"governance and hold", func(f *lockedFake) {
			f.retention, f.hold = retain(types.ObjectLockRetentionModeGovernance, later), on
		}, types.ObjectLockModeGovernance, later, on},
		{"hold", func(f *lockedFake) { f.hold = on }, "", time.Time{}, on},
		{"named by HEAD", func(f *lockedFake) {
			h := f.headObjectOutput
			h.ObjectLockMode, h.ObjectLockRetainUntilDate, h.ObjectLockLegalHoldStatus = types.ObjectLockModeCompliance, &later, on
			f.retentionErr, f.holdErr = awsErr("AccessDenied"), awsErr("AccessDenied")
		}, types.ObjectLockModeCompliance, later, on},
		{"ended, no hold", func(f *lockedFake) {
			f.retention, f.hold = retain(types.ObjectLockRetentionModeCompliance, past), off
		}, "", time.Time{}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, f *lockedFake) {
				tt.setup(f)
				if err := f.update(); err != nil {
					t.Fatalf("UpdateMetadata: %v", err)
				}
				ok, mode, until, hold := f.published()
				if !ok || mode != tt.mode || !until.Equal(tt.until) || hold != tt.hold {
					t.Errorf("published = %v, mode %q until %v, hold %q, want mode %q until %v, hold %q", ok, mode, until, hold, tt.mode, tt.until, tt.hold)
				}
			})
		})
	}
}

// Settings that cannot be read may be there, so nothing is written.
func TestS3_UpdateMetadata_UnreadableObjectLock(t *testing.T) {
	denied := awsErr("AccessDenied")
	other := &smithy.GenericAPIError{Code: "InvalidRequest", Message: "Something else"}
	// An endpoint that does not answer the query says nothing about the lock.
	noQuery, noMethod := awsErr(codeNotImplemented), awsErr(codeMethodNotAllowed)
	for name, setup := range map[string]func(*lockedFake) error{
		"retention":                  func(f *lockedFake) error { f.retentionErr = denied; return denied },
		"legal hold":                 func(f *lockedFake) error { f.holdErr = denied; return denied },
		"another invalid request":    func(f *lockedFake) error { f.retentionErr = other; return other },
		"retention not implemented":  func(f *lockedFake) error { f.retentionErr = noQuery; return noQuery },
		"retention not allowed":      func(f *lockedFake) error { f.retentionErr = noMethod; return noMethod },
		"legal hold not implemented": func(f *lockedFake) error { f.holdErr = noQuery; return noQuery },
		"legal hold not allowed":     func(f *lockedFake) error { f.holdErr = noMethod; return noMethod },
		"mode without a date": func(f *lockedFake) error {
			f.retention = &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance}
			return common.ErrNotSupported
		},
	} {
		t.Run(name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, f *lockedFake) {
				want := setup(f)
				if err := f.update(); !errors.Is(err, want) {
					t.Errorf("err = %v, want %v", err, want)
				}
				if ok, _, _, _ := f.published(); ok || f.create != nil {
					t.Errorf("published = %v, created = %v, want nothing sent", ok, f.create != nil)
				}
			})
		})
	}
}

// Objects and buckets without Object Lock have nothing to keep.
func TestS3_UpdateMetadata_NoObjectLock(t *testing.T) {
	for name, err := range map[string]error{
		"object without a lock": awsErr("NoSuchObjectLockConfiguration"),
		"bucket without a lock": &smithy.GenericAPIError{Code: "InvalidRequest", Message: "Bucket is missing Object Lock Configuration"},
		"MinIO bucket":          &smithy.GenericAPIError{Code: "InvalidRequest", Message: "Bucket is missing ObjectLockConfiguration"},
	} {
		t.Run(name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, f *lockedFake) {
				f.retentionErr, f.holdErr = err, err
				if err := f.update(); err != nil {
					t.Fatalf("UpdateMetadata: %v", err)
				}
				if ok, mode, _, hold := f.published(); !ok || mode != "" || hold != "" {
					t.Errorf("published = %v, mode %q, hold %q, want a copy without a lock", ok, mode, hold)
				}
			})
		})
	}
}

// A lock that is set during the copy of the parts, and that HEAD does not name,
// stops the completion.
func TestS3_CopyMultipart_LockedMeanwhile(t *testing.T) {
	f := newLockedFake(maxCopyObjectSize + 1)
	f.afterRead = func(f *lockedFake) { f.hold = types.ObjectLockLegalHoldStatusOn }
	if err := f.update(); !errors.Is(err, ErrObjectChanged) {
		t.Errorf("err = %v, want ErrObjectChanged", err)
	}
	if f.complete != nil || len(f.aborts) != 1 {
		t.Errorf("completed = %v, aborts = %d, want one abort", f.complete != nil, len(f.aborts))
	}
}
