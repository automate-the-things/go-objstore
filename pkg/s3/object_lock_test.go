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
	"slices"
	"strings"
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

// The new version has the event hold of the old one and the time that it stays
// protected after the release, from HEAD or from the retention query.
func TestS3_UpdateMetadata_KeepsEventHold(t *testing.T) {
	const on = types.ObjectLockEventHoldOn
	later, past := time.Now().Add(48*time.Hour), time.Now().Add(-time.Hour)
	for _, tt := range []struct {
		name        string
		setup       func(*lockedFake)
		until       *time.Time
		event       types.ObjectLockEventHold
		days, years int32
	}{
		{"days, from the query", func(f *lockedFake) {
			f.retention = &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance, RetainUntilDate: &later,
				EventHold: on, EventHoldDuration: &types.EventHoldDuration{Days: aws.Int32(30)}}
		}, &later, on, 30, 0},
		{"years, from HEAD", func(f *lockedFake) {
			h := f.headObjectOutput
			h.ObjectLockMode, h.ObjectLockRetainUntilDate = types.ObjectLockModeCompliance, &later
			h.ObjectLockEventHold, h.ObjectLockEventHoldDurationYears = on, aws.Int32(2)
		}, &later, on, 0, 2},
		{"date in the past", func(f *lockedFake) {
			f.retention = &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance, RetainUntilDate: &past, EventHold: on}
		}, &past, on, 0, 0},
		{"off", func(f *lockedFake) {
			f.retention = &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance, RetainUntilDate: &later,
				EventHold: types.ObjectLockEventHoldOff}
		}, &later, "", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, f *lockedFake) {
				tt.setup(f)
				if err := f.update(); err != nil {
					t.Fatalf("UpdateMetadata: %v", err)
				}
				ok, _, until, _ := f.published()
				if !ok || !until.Equal(*tt.until) {
					t.Fatalf("published = %v until %v, want %v", ok, until, *tt.until)
				}
				var event types.ObjectLockEventHold
				var days, years *int32
				if c := f.copied; c != nil {
					event, days, years = c.ObjectLockEventHold, c.ObjectLockEventHoldDurationDays, c.ObjectLockEventHoldDurationYears
				} else {
					c := f.create
					event, days, years = c.ObjectLockEventHold, c.ObjectLockEventHoldDurationDays, c.ObjectLockEventHoldDurationYears
				}
				if event != tt.event || aws.ToInt32(days) != tt.days || aws.ToInt32(years) != tt.years {
					t.Errorf("event hold = %q, %d days, %d years, want %q, %d, %d", event, aws.ToInt32(days), aws.ToInt32(years), tt.event, tt.days, tt.years)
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
// A hold with a value that is neither ON nor OFF may protect the object, and a
// copy cannot repeat it, so nothing is written.
func TestS3_UpdateMetadata_UnknownHold(t *testing.T) {
	later := time.Now().Add(48 * time.Hour)
	for name, setup := range map[string]func(*lockedFake){
		"legal hold, from the query": func(f *lockedFake) { f.hold = "PENDING" },
		"legal hold, from HEAD":      func(f *lockedFake) { f.headObjectOutput.ObjectLockLegalHoldStatus = "PENDING" },
		"event hold, from the query": func(f *lockedFake) {
			f.retention = &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance, RetainUntilDate: &later, EventHold: "PENDING"}
		},
		"event hold, from HEAD": func(f *lockedFake) { f.headObjectOutput.ObjectLockEventHold = "PENDING" },
	} {
		t.Run(name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, f *lockedFake) {
				setup(f)
				if err := f.update(); !errors.Is(err, common.ErrNotSupported) {
					t.Errorf("err = %v, want ErrNotSupported", err)
				}
				if ok, _, _, _ := f.published(); ok || f.create != nil {
					t.Errorf("published = %v, created = %v, want nothing sent", ok, f.create != nil)
				}
			})
		})
	}
}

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

// GetObjectAcl of the fakes answers with the ACL that S3 gives an object by
// default: the owner has full control.
func (m *mockS3Client) GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	return aclOf(), nil
}

func (f *selfCopyFake) GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	return aclOf(), nil
}

func (f *replacedFake) GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	return aclOf(), nil
}

// aclOf is the ACL with full control for the owner and the grants in more.
func aclOf(more ...types.Grant) *s3.GetObjectAclOutput {
	return &s3.GetObjectAclOutput{
		Owner:  &types.Owner{ID: aws.String("owner")},
		Grants: append([]types.Grant{grantTo("owner", types.PermissionFullControl)}, more...),
	}
}

// grantTo gives p to the account id, or to a group when id is a URI.
func grantTo(id string, p types.Permission) types.Grant {
	if strings.HasPrefix(id, "http") {
		return types.Grant{Grantee: &types.Grantee{Type: types.TypeGroup, URI: &id}, Permission: p}
	}
	return types.Grant{Grantee: &types.Grantee{Type: types.TypeCanonicalUser, ID: &id}, Permission: p}
}

// grantedFake is an object with an ACL. refusals are the answers to its first
// writes that name the settings of the new version, and grants what each of them
// names for full control.
type grantedFake struct {
	*lockedFake
	acl      *s3.GetObjectAclOutput
	aclErr   error
	refusals []error
	grants   []string
}

func (f *grantedFake) GetObjectAcl(_ context.Context, in *s3.GetObjectAclInput, _ ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	if aws.ToString(in.Bucket) != "test-bucket" || aws.ToString(in.Key) != "key" {
		return nil, awsErr(codeNoSuchKey)
	}
	return f.acl, f.aclErr
}

// write records the grants of a write and returns the refusal for it, if any.
func (f *grantedFake) write(full *string, others ...*string) error {
	grant := aws.ToString(full)
	for _, o := range others {
		if o != nil {
			grant += " and " + *o
		}
	}
	f.grants = append(f.grants, grant)
	if len(f.refusals) == 0 {
		return nil
	}
	err := f.refusals[0]
	f.refusals = f.refusals[1:]
	return err
}

func (f *grantedFake) CopyObject(ctx context.Context, in *s3.CopyObjectInput, opts ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	if err := f.write(in.GrantFullControl, in.GrantRead, in.GrantReadACP, in.GrantWriteACP); err != nil {
		return nil, err
	}
	return f.lockedFake.CopyObject(ctx, in, opts...)
}

func (f *grantedFake) CreateMultipartUpload(ctx context.Context, in *s3.CreateMultipartUploadInput, opts ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	if err := f.write(in.GrantFullControl, in.GrantRead, in.GrantReadACP, in.GrantWriteACP); err != nil {
		return nil, err
	}
	return f.lockedFake.CreateMultipartUpload(ctx, in, opts...)
}

func (f *grantedFake) update() error {
	st := &S3{svc: f, bucket: "test-bucket"}
	return st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
}

// The copy may belong to another account than the object, so it names full
// control for the owner of the object. Only a bucket with ACLs disabled, where
// every object belongs to the owner of the bucket, gets a copy without it.
func TestS3_UpdateMetadata_OwnerKeepsFullControl(t *testing.T) {
	const owner = `id="owner"`
	disabled, denied := awsErr("AccessControlListNotSupported"), awsErr("AccessDenied")
	// MinIO names neither the owner nor the grantee.
	nobody := &s3.GetObjectAclOutput{Owner: &types.Owner{}, Grants: []types.Grant{grantTo("", types.PermissionFullControl)}}
	for _, tt := range []struct {
		name     string
		acl      *s3.GetObjectAclOutput
		refusals []error
		want     []string // the grant of each write
		err      error
	}{
		{"owner", aclOf(), nil, []string{owner}, nil},
		{"no owner named", nobody, nil, []string{""}, nil},
		{"ACLs disabled", aclOf(), []error{disabled}, []string{owner, ""}, nil},
		{"write denied", aclOf(), []error{denied}, []string{owner}, denied},
		{"denied without the grant", aclOf(), []error{disabled, denied}, []string{owner, ""}, denied},
		{"refused without a grant", nobody, []error{disabled}, []string{""}, disabled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, l *lockedFake) {
				f := &grantedFake{lockedFake: l, acl: tt.acl, refusals: slices.Clone(tt.refusals)}
				if err := f.update(); !errors.Is(err, tt.err) {
					t.Errorf("err = %v, want %v", err, tt.err)
				}
				if ok, _, _, _ := f.published(); ok != (tt.err == nil) {
					t.Errorf("published = %v", ok)
				}
				if !slices.Equal(f.grants, tt.want) {
					t.Errorf("grants of the writes = %q, want %q", f.grants, tt.want)
				}
			})
		})
	}
}

// bucketACLFake counts the ACL queries and answers them with err, if any.
type bucketACLFake struct {
	*grantedFake
	queries int
	err     error
}

func (f *bucketACLFake) GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	f.queries++
	return aclOf(), f.err
}

// A directory bucket has no ACLs, so the update asks for none and names no grant.
// In every other bucket it does both.
func TestS3_UpdateMetadata_DirectoryBucket(t *testing.T) {
	const owner = `id="owner"`
	noACL := awsErr(codeNotImplemented)
	for _, tt := range []struct {
		name, bucket string
		acl          error
		grant        string
	}{
		{name: "availability zone", bucket: "base--use1-az4--x-s3", acl: noACL},
		{name: "local zone", bucket: "my-base--usw2-lax1-az1--x-s3", acl: noACL},
		{name: "access point", bucket: "point--use1-az4--xa-s3", acl: noACL},
		{name: "general purpose bucket", bucket: "test-bucket", grant: owner},
		{name: "no zone", bucket: "base--x-s3", grant: owner},
		{name: "no zone ID", bucket: "base--backup--x-s3", grant: owner},
		{name: "no base name", bucket: "--use1-az4--x-s3", grant: owner},
		{name: "ending inside the name", bucket: "base--use1-az4--x-s3-logs", grant: owner},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &bucketACLFake{grantedFake: &grantedFake{lockedFake: newLockedFake(1)}, err: tt.acl}
			st := &S3{svc: f, bucket: tt.bucket}
			if err := st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"}); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			if !slices.Equal(f.grants, []string{tt.grant}) {
				t.Errorf("grants of the writes = %q, want one write with %q", f.grants, tt.grant)
			}
			if asked := f.queries > 0; asked != (tt.grant != "") {
				t.Errorf("ACL queries = %d", f.queries)
			}
		})
	}
}

// The objects of a directory bucket have no tags and no annotations either, and S3
// does not implement the queries for them there. A large object is copied without
// asking.
func TestS3_CopyMultipart_DirectoryBucket(t *testing.T) {
	for _, bucket := range []string{"base--use1-az4--x-s3", "my-base--usw2-lax1-az1--x-s3", "point--use1-az4--xa-s3"} {
		t.Run(bucket, func(t *testing.T) {
			f := newLockedFake(maxCopyObjectSize + 1)
			f.headObjectOutput.VersionId = nil // a directory bucket has no versions
			f.tagErr, f.annotationErr = awsErr(codeNotImplemented), awsErr(codeNotImplemented)
			st := &S3{svc: &bucketACLFake{grantedFake: &grantedFake{lockedFake: f}, err: awsErr(codeNotImplemented)}, bucket: bucket}
			if err := st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"}); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			if f.complete == nil {
				t.Fatal("the upload was not completed")
			}
			if f.create.Tagging != nil {
				t.Errorf("tags of the upload = %q, want none", *f.create.Tagging)
			}
		})
	}
}

// A copy could give back a grant that is revoked after the ACL was read, so an
// object that grants anything beside the full control of its owner is refused.
func TestS3_UpdateMetadata_SharedObjectCopiesNothing(t *testing.T) {
	const everyone = "http://acs.amazonaws.com/groups/global/AllUsers"
	ownerOnly := func(owner string, g types.Grant) *s3.GetObjectAclOutput {
		return &s3.GetObjectAclOutput{Owner: &types.Owner{ID: &owner}, Grants: []types.Grant{g}}
	}
	for name, acl := range map[string]*s3.GetObjectAclOutput{
		"reader":            aclOf(grantTo("reader", types.PermissionRead)),
		"everyone":          aclOf(grantTo(everyone, types.PermissionRead)),
		"ACL reader":        aclOf(grantTo("auditor", types.PermissionReadAcp)),
		"ACL writer":        aclOf(grantTo("admin", types.PermissionWriteAcp)),
		"second account":    aclOf(grantTo("second", types.PermissionFullControl)),
		"only another":      ownerOnly("owner", grantTo("second", types.PermissionFullControl)),
		"owner reads only":  ownerOnly("owner", grantTo("owner", types.PermissionRead)),
		"owner not named":   {Grants: []types.Grant{grantTo("second", types.PermissionFullControl)}},
		"owner has a quote": ownerOnly(`a", id="b`, grantTo(`a", id="b`, types.PermissionFullControl)),
	} {
		t.Run(name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, l *lockedFake) {
				f := &grantedFake{lockedFake: l, acl: acl}
				if err := f.update(); !errors.Is(err, common.ErrNotSupported) {
					t.Errorf("err = %v, want ErrNotSupported", err)
				}
				if len(f.grants) != 0 {
					t.Errorf("writes = %q, want none", f.grants)
				}
			})
		})
	}
}

// An ACL that cannot be read may grant something, so nothing is written.
func TestS3_UpdateMetadata_UnknownGrantsCopyNothing(t *testing.T) {
	denied, noQuery := awsErr("AccessDenied"), awsErr(codeNotImplemented)
	for name, tt := range map[string]struct {
		acl  *s3.GetObjectAclOutput
		err  error
		want error
	}{
		"denied":             {nil, denied, denied},
		"not implemented":    {nil, noQuery, noQuery},
		"no grantee":         {aclOf(types.Grant{Permission: types.PermissionRead}), nil, common.ErrNotSupported},
		"answer of no grant": {&s3.GetObjectAclOutput{}, nil, common.ErrNotSupported},
	} {
		t.Run(name, func(t *testing.T) {
			bothCopies(t, func(t *testing.T, l *lockedFake) {
				f := &grantedFake{lockedFake: l, acl: tt.acl, aclErr: tt.err}
				if err := f.update(); !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
				if len(f.grants) != 0 {
					t.Errorf("writes = %q, want none", f.grants)
				}
			})
		})
	}
}

// The ACL is no part of the ETag, so it is read again before the completion. A
// grant or an owner that is new since the first read would be lost.
func TestS3_CopyMultipart_GrantsChangedMeanwhile(t *testing.T) {
	other := &s3.GetObjectAclOutput{
		Owner: &types.Owner{ID: aws.String("other")}, Grants: []types.Grant{grantTo("other", types.PermissionFullControl)},
	}
	for name, now := range map[string]*s3.GetObjectAclOutput{
		"new grant": aclOf(grantTo("reader", types.PermissionRead)), "new owner": other,
	} {
		t.Run(name, func(t *testing.T) {
			f := &grantedFake{lockedFake: newLockedFake(maxCopyObjectSize + 1), acl: aclOf()}
			f.afterRead = func(*lockedFake) { f.acl = now }
			if err := f.update(); !errors.Is(err, ErrObjectChanged) {
				t.Errorf("err = %v, want ErrObjectChanged", err)
			}
			if f.complete != nil || len(f.aborts) != 1 {
				t.Errorf("completed = %v, aborts = %d, want one abort", f.complete != nil, len(f.aborts))
			}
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

// aclRaceFake changes the object with race when its ACL is read, and with retry
// when a write is refused.
type aclRaceFake struct {
	*grantedFake
	race, retry func(*lockedFake)
}

func (f *aclRaceFake) GetObjectAcl(ctx context.Context, in *s3.GetObjectAclInput, opts ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	f.change(f.race)
	return f.grantedFake.GetObjectAcl(ctx, in, opts...)
}

func (f *aclRaceFake) CopyObject(ctx context.Context, in *s3.CopyObjectInput, opts ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	out, err := f.grantedFake.CopyObject(ctx, in, opts...)
	if err != nil {
		f.change(f.retry)
	}
	return out, err
}

// change runs with, if any. The HEAD answers given before stay as they are.
func (f *aclRaceFake) change(with func(*lockedFake)) {
	if with == nil {
		return
	}
	head := *f.headObjectOutput
	f.headObjectOutput = &head
	with(f.lockedFake)
}

// A small object is copied by one request, whose conditions name only the ETag.
// The object is read again before each attempt, and a change stops the update.
func TestS3_UpdateMetadata_SmallObjectChangedMeanwhile(t *testing.T) {
	retention := func(d time.Duration) *types.ObjectLockRetention {
		return &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeGovernance, RetainUntilDate: aws.Time(time.Now().Add(d))}
	}
	for name, change := range map[string]func(*lockedFake){
		"legal hold":       func(f *lockedFake) { f.hold = types.ObjectLockLegalHoldStatusOn },
		"longer retention": func(f *lockedFake) { f.retention = retention(48 * time.Hour) },
		"hold in HEAD":     func(f *lockedFake) { f.headObjectOutput.ObjectLockLegalHoldStatus = types.ObjectLockLegalHoldStatusOn },
		"version":          func(f *lockedFake) { f.headObjectOutput.VersionId = aws.String("v2") },
	} {
		for _, tt := range []struct {
			when   string
			fake   aclRaceFake
			writes int
		}{
			{"during the ACL read", aclRaceFake{race: change}, 0},
			{"before the second attempt", aclRaceFake{retry: change}, 1},
		} {
			t.Run(name+" "+tt.when, func(t *testing.T) {
				f := tt.fake
				f.grantedFake = &grantedFake{lockedFake: newLockedFake(1), acl: aclOf(), refusals: []error{awsErr(codeACLNotSupported)}}
				f.retention = retention(24 * time.Hour)
				st := &S3{svc: &f, bucket: "test-bucket"}
				err := st.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
				if !errors.Is(err, ErrObjectChanged) {
					t.Errorf("err = %v, want ErrObjectChanged", err)
				}
				if f.copied != nil || len(f.grants) != tt.writes {
					t.Errorf("copied = %v after %d writes, want no copy after %d", f.copied != nil, len(f.grants), tt.writes)
				}
			})
		}
	}
}

// Settings that cannot be read again may have changed, so nothing is written.
func TestS3_UpdateMetadata_SmallObjectUnreadableAgain(t *testing.T) {
	denied := awsErr("AccessDenied")
	f := &aclRaceFake{
		grantedFake: &grantedFake{lockedFake: newLockedFake(1), acl: aclOf()},
		race:        func(f *lockedFake) { f.holdErr = denied },
	}
	st := &S3{svc: f, bucket: "test-bucket"}
	if err := st.UpdateMetadata(context.Background(), "key", nil); !errors.Is(err, denied) {
		t.Errorf("err = %v, want %v", err, denied)
	}
	if len(f.grants) != 0 {
		t.Errorf("writes = %q, want none", f.grants)
	}
}
