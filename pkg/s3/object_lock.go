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
	"slices"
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

// aclAPI reads the ACL of an object; *s3.Client implements it.
type aclAPI interface {
	GetObjectAcl(ctx context.Context, in *s3.GetObjectAclInput, optFns ...func(*s3.Options)) (*s3.GetObjectAclOutput, error)
}

var _ aclAPI = (*s3.Client)(nil)

// objectGrants is the ACL of an object as the grant headers of a write name it:
// a list of grantees for each permission. The zero value is the ACL that S3 gives
// an object by default, full control for the owner only.
type objectGrants struct {
	fullControl, read, readACP, writeACP string
}

// objectGrants returns the grants of the object. A copy gets the default ACL
// unless its request names others. Grants that cannot be read, or that a header
// cannot name, are an error: the copy would revoke them.
//
// The default ACL gives the zero value, so that nothing is sent for it: a bucket
// with ACLs disabled reports that ACL and refuses a request that names grants.
// The owner is not kept: the copy belongs to the account that makes it, or to the
// owner of the bucket, as the bucket is set.
func (s *S3) objectGrants(ctx context.Context, bucket, key *string) (objectGrants, error) {
	api, ok := s.svc.(aclAPI)
	if !ok {
		return objectGrants{}, fmt.Errorf("%w: the client cannot read the ACL of %s", common.ErrNotSupported, aws.ToString(key))
	}
	out, err := api.GetObjectAcl(ctx, &s3.GetObjectAclInput{Bucket: bucket, Key: key}, knownXML("AccessControlPolicy"))
	if err != nil {
		return objectGrants{}, fmt.Errorf("s3: read the ACL of the object, which a copy must keep: %w", objectError(err, aws.ToString(key)))
	}
	if out == nil || len(out.Grants) == 0 {
		return objectGrants{}, fmt.Errorf("%w: the endpoint names no grant in the ACL of %s", common.ErrNotSupported, aws.ToString(key))
	}
	var owner string
	if out.Owner != nil {
		owner = aws.ToString(out.Owner.ID)
	}
	if len(out.Grants) == 1 && isOwnerGrant(out.Grants[0], owner) {
		return objectGrants{}, nil
	}
	lists := make(map[types.Permission][]string)
	for _, g := range out.Grants {
		who, ok := granteeHeader(g.Grantee)
		if !ok {
			return objectGrants{}, fmt.Errorf("%w: the ACL of %s has a grantee that a copy cannot name", common.ErrNotSupported, aws.ToString(key))
		}
		switch g.Permission {
		case types.PermissionFullControl, types.PermissionRead, types.PermissionReadAcp, types.PermissionWriteAcp:
			lists[g.Permission] = append(lists[g.Permission], who)
		default:
			return objectGrants{}, fmt.Errorf("%w: the ACL of %s grants %q, which a copy cannot name", common.ErrNotSupported, aws.ToString(key), g.Permission)
		}
	}
	// Sorted, so that the same grants in another order are equal.
	header := func(p types.Permission) string {
		slices.Sort(lists[p])
		return strings.Join(lists[p], ", ")
	}
	return objectGrants{
		fullControl: header(types.PermissionFullControl),
		read:        header(types.PermissionRead),
		readACP:     header(types.PermissionReadAcp),
		writeACP:    header(types.PermissionWriteAcp),
	}, nil
}

// isOwnerGrant reports whether g is full control for the account owner. MinIO
// has no ACLs and answers with one grant that names neither.
func isOwnerGrant(g types.Grant, owner string) bool {
	to := g.Grantee
	return g.Permission == types.PermissionFullControl && to != nil &&
		aws.ToString(to.ID) == owner && aws.ToString(to.URI) == "" && aws.ToString(to.EmailAddress) == ""
}

// granteeHeader returns g as a grant header names it, and false when a header
// cannot name it.
func granteeHeader(g *types.Grantee) (string, bool) {
	if g == nil {
		return "", false
	}
	kind, name := "id", aws.ToString(g.ID)
	if name == "" {
		kind, name = "uri", aws.ToString(g.URI)
	}
	if name == "" || strings.ContainsAny(name, "\",\r\n") {
		return "", false
	}
	return kind + `="` + name + `"`, true
}

// grantHeader returns the value of a grant header, nil for an empty list.
func grantHeader(list string) *string {
	if list == "" {
		return nil
	}
	return &list
}
