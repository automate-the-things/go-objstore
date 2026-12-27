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
}

// equal reports whether both give the same protection.
func (l objectLock) equal(o objectLock) bool {
	return l.mode == o.mode && l.hold == o.hold && aws.ToTime(l.until).Equal(aws.ToTime(o.until))
}

// objectLock returns the Object Lock settings of the version that head
// describes. A retention that ended before at is left out: it protects nothing,
// and S3 does not take a date in the past.
//
// HEAD leaves the settings out for a caller that may not read them, so a setting
// it does not name is queried, and a query that fails is an error: the setting
// may be there. Only a bucket with versions can have Object Lock, so an object
// without a version ID is not queried.
func (s *S3) objectLock(ctx context.Context, bucket, key *string, head *s3.HeadObjectOutput, at time.Time) (objectLock, error) {
	lock := objectLock{mode: head.ObjectLockMode, until: head.ObjectLockRetainUntilDate, hold: head.ObjectLockLegalHoldStatus}
	if aws.ToString(head.VersionId) != "" {
		if lock.mode == "" {
			out, err := s.svc.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: bucket, Key: key, VersionId: head.VersionId}, knownXML("Retention"))
			switch {
			case noObjectLock(err):
			case err != nil:
				return objectLock{}, fmt.Errorf("s3: read the retention of the object, which a copy must keep: %w", objectError(err, aws.ToString(key)))
			case out != nil && out.Retention != nil:
				lock.mode, lock.until = types.ObjectLockMode(out.Retention.Mode), out.Retention.RetainUntilDate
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
	if lock.until != nil && !lock.until.After(at) {
		lock.mode, lock.until = "", nil
	}
	if lock.hold != types.ObjectLockLegalHoldStatusOn {
		lock.hold = ""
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
