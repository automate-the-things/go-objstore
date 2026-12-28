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
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Codes of a lock query on an object or a bucket without Object Lock.
const (
	codeNoSuchObjectLock = "NoSuchObjectLockConfiguration"
	codeInvalidRequest   = "InvalidRequest"
)

// objectLock is the protection that Object Lock gives one version of an object.
// The zero value is no protection.
type objectLock struct {
	mode  types.ObjectLockMode
	until *time.Time // end of the retention, nil without one
	hold  types.ObjectLockLegalHoldStatus
	event types.ObjectLockEventHold
	// How long the object stays protected after the event hold is released.
	days, years *int32
}

// equal reports whether both give the same protection.
func (l objectLock) equal(o objectLock) bool {
	return l.mode == o.mode && l.hold == o.hold && aws.ToTime(l.until).Equal(aws.ToTime(o.until)) &&
		l.event == o.event && aws.ToInt32(l.days) == aws.ToInt32(o.days) && aws.ToInt32(l.years) == aws.ToInt32(o.years)
}

// objectLock returns the Object Lock settings of the version that head
// describes. A retention that ended before at is left out: it protects nothing,
// and S3 does not take a date in the past. Under an event hold it stays, because
// its mode counts again after the release; S3 then refuses the copy.
//
// HEAD leaves the settings out for a caller that may not read them, so a setting
// it does not name is queried, and a query that fails is an error: the setting
// may be there. Only a bucket with versions can have Object Lock, so an object
// without a version ID is not queried. A legal hold or an event hold that is
// neither ON nor OFF may protect the object, so it is an error that wraps
// common.ErrNotSupported.
func (s *S3) objectLock(ctx context.Context, bucket, key *string, head *s3.HeadObjectOutput, at time.Time) (objectLock, error) {
	lock := objectLock{mode: head.ObjectLockMode, until: head.ObjectLockRetainUntilDate, hold: head.ObjectLockLegalHoldStatus,
		event: head.ObjectLockEventHold, days: head.ObjectLockEventHoldDurationDays, years: head.ObjectLockEventHoldDurationYears}
	if aws.ToString(head.VersionId) != "" {
		if lock.mode == "" {
			out, err := s.svc.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: bucket, Key: key, VersionId: head.VersionId}, knownXML("Retention"))
			switch {
			case noObjectLock(err):
			case err != nil:
				return objectLock{}, fmt.Errorf("s3: read the retention of the object, which a copy must keep: %w", objectError(err, aws.ToString(key)))
			case out != nil && out.Retention != nil:
				lock.mode, lock.until = types.ObjectLockMode(out.Retention.Mode), out.Retention.RetainUntilDate
				if lock.event == "" {
					lock.event = out.Retention.EventHold
					if d := out.Retention.EventHoldDuration; d != nil {
						lock.days, lock.years = d.Days, d.Years
					}
				}
			}
		}
		if lock.hold == "" {
			out, err := s.svc.GetObjectLegalHold(ctx, &s3.GetObjectLegalHoldInput{Bucket: bucket, Key: key, VersionId: head.VersionId}, knownXML("LegalHold"))
			switch {
			case noObjectLock(err):
			case err != nil:
				return objectLock{}, fmt.Errorf("s3: read the legal hold of the object, which a copy must keep: %w", objectError(err, aws.ToString(key)))
			case out != nil && out.LegalHold != nil:
				lock.hold = out.LegalHold.Status
			}
		}
	}
	if (lock.mode == "") != (lock.until == nil) {
		return objectLock{}, fmt.Errorf("%w: %s has a retention of which the endpoint names only the mode or the date", common.ErrNotSupported, aws.ToString(key))
	}
	switch lock.event {
	case types.ObjectLockEventHoldOn:
	case types.ObjectLockEventHoldOff, "":
		lock.event, lock.days, lock.years = "", nil, nil
	default:
		return objectLock{}, fmt.Errorf("%w: %s has the unknown event hold %q", common.ErrNotSupported, aws.ToString(key), lock.event)
	}
	if lock.until != nil && !lock.until.After(at) && lock.event == "" {
		lock.mode, lock.until = "", nil
	}
	switch lock.hold {
	case types.ObjectLockLegalHoldStatusOn:
	case types.ObjectLockLegalHoldStatusOff, "":
		lock.hold = ""
	default:
		return objectLock{}, fmt.Errorf("%w: %s has the unknown legal hold %q", common.ErrNotSupported, aws.ToString(key), lock.hold)
	}
	return lock, nil
}

// noObjectLock reports whether err says that the object or its bucket has no
// Object Lock. S3 gives a bucket without it the general code InvalidRequest, so
// the message decides there. An endpoint that does not implement or allow the
// query does not say so: the bucket behind it may hold protected versions.
func noObjectLock(err error) bool {
	switch awsCode(err) {
	case codeNoSuchObjectLock:
		return true
	case codeInvalidRequest:
		var api smithy.APIError
		if !errors.As(err, &api) {
			return false
		}
		message := strings.ToLower(strings.ReplaceAll(api.ErrorMessage(), " ", ""))
		return strings.Contains(message, "missingobjectlockconfiguration")
	}
	return false
}

// aclAPI reads the ACL of an object; *s3.Client implements it.
type aclAPI interface {
	GetObjectAcl(ctx context.Context, in *s3.GetObjectAclInput, optFns ...func(*s3.Options)) (*s3.GetObjectAclOutput, error)
}

var _ aclAPI = (*s3.Client)(nil)

// codeACLNotSupported is the refusal of a request that names a grant for a
// bucket with ACLs disabled.
const codeACLNotSupported = "AccessControlListNotSupported"

// directoryBucketName matches the name of a directory bucket, such as
// base--use1-az4--x-s3, or of an access point of one. The middle part is the ID of
// an Availability Zone or a Local Zone.
var directoryBucketName = regexp.MustCompile(`.--[a-z0-9]+(-[a-z0-9]+)*-az[0-9]+--xa?-s3$`)

// hasNoACLs reports whether bucket names a directory bucket or an access point of
// one. A name with only the ending is not enough: the ACL of an object in any other
// bucket must be read.
func hasNoACLs(bucket string) bool {
	return directoryBucketName.MatchString(bucket)
}

// ownerGrant returns the grant header that keeps the access of the owner of the
// object: a copy belongs to the account that makes it, which may be another one,
// and has the ACL that its request names. It is nil when the endpoint names no
// owner.
//
// An object that grants anything else is refused with an error that wraps
// common.ErrNotSupported. A copy could only repeat the grants that were read
// before it, and so give back access that was taken away in the meantime: a
// change of the ACL keeps the ETag, so no condition of S3 detects it.
//
// The objects of a directory bucket have no ACL and always belong to the owner of
// the bucket. S3 takes neither the query nor a grant there, so the grant is nil.
func (s *S3) ownerGrant(ctx context.Context, bucket, key *string) (*string, error) {
	if hasNoACLs(aws.ToString(bucket)) {
		return nil, nil
	}
	api, ok := s.svc.(aclAPI)
	if !ok {
		return nil, fmt.Errorf("%w: the client cannot read the ACL of %s", common.ErrNotSupported, aws.ToString(key))
	}
	out, err := api.GetObjectAcl(ctx, &s3.GetObjectAclInput{Bucket: bucket, Key: key}, knownXML("AccessControlPolicy"))
	if err != nil {
		return nil, fmt.Errorf("s3: read the ACL of the object, which a copy replaces: %w", objectError(err, aws.ToString(key)))
	}
	if out == nil || len(out.Grants) == 0 {
		return nil, fmt.Errorf("%w: the endpoint names no grant in the ACL of %s", common.ErrNotSupported, aws.ToString(key))
	}
	var owner string
	if out.Owner != nil {
		owner = aws.ToString(out.Owner.ID)
	}
	if len(out.Grants) != 1 || !isOwnerGrant(out.Grants[0], owner) {
		return nil, fmt.Errorf("%w: the ACL of %s has grants beside the full control of its owner, and a metadata update could give back one that is revoked meanwhile",
			common.ErrNotSupported, aws.ToString(key))
	}
	if owner == "" {
		return nil, nil
	}
	if strings.ContainsAny(owner, "\",\r\n") {
		return nil, fmt.Errorf("%w: a grant cannot name the owner of %s", common.ErrNotSupported, aws.ToString(key))
	}
	return aws.String(`id="` + owner + `"`), nil
}

// isOwnerGrant reports whether g is full control for the account owner. MinIO
// has no ACLs and answers with one grant that names neither.
func isOwnerGrant(g types.Grant, owner string) bool {
	to := g.Grantee
	return g.Permission == types.PermissionFullControl && to != nil &&
		aws.ToString(to.ID) == owner && aws.ToString(to.URI) == "" && aws.ToString(to.EmailAddress) == ""
}

// withOwnerGrant sends a request with grant. A bucket with ACLs disabled may
// refuse any grant; its objects always belong to the owner of the bucket, so the
// request is then sent once more without one. No other failure is repeated.
func withOwnerGrant(grant *string, send func(grant *string) error) error {
	err := send(grant)
	if grant != nil && awsCode(err) == codeACLNotSupported {
		return send(nil)
	}
	return err
}
