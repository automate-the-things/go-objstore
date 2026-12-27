// Package policyguard checks that no lifecycle policy of an objstore server
// takes a backup repository's objects away.
package policyguard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// The policy actions that take an object away from where it was written.
const (
	// ActionDelete removes an object once it is old enough.
	ActionDelete = "delete"
	// ActionArchive moves an object to another store once it is old enough.
	ActionArchive = "archive"
)

// ErrConflict means a lifecycle policy of the server deletes or archives a
// repository's objects.
var ErrConflict = errors.New("store: lifecycle policy conflict")

// errPrefixNotClean is the cause of a store.ErrInvalidName for a repository
// prefix that a server could store under another name.
var errPrefixNotClean = errors.New("the repository prefix is not in its clean form")

// Policy is a lifecycle policy of a server.
type Policy struct {
	// ID names the policy on the server.
	ID string
	// Prefix selects the objects the policy applies to by the start of their
	// name. The empty prefix selects every object.
	Prefix string
	// Action is what the policy does to them, such as ActionDelete.
	Action string
}

// Lister lists the lifecycle policies of a server.
type Lister interface {
	// Policies returns every lifecycle policy of the server.
	Policies(ctx context.Context) ([]Policy, error)
}

// defaultTimeout is the request timeout the SDK's REST client defaults to. The
// SDK's gRPC client applies no request timeout of its own.
const defaultTimeout = 30 * time.Second

// SDKLister is a Lister over a client of the Go client SDK.
type SDKLister struct {
	c objstore.Client
	// timeout bounds a listing whose context has no deadline.
	timeout time.Duration
}

// NewSDKLister returns a Lister over c. The caller still owns and closes c.
func NewSDKLister(c objstore.Client) *SDKLister {
	return &SDKLister{c: c, timeout: defaultTimeout}
}

// Policies returns every lifecycle policy of the server. It asks for all of
// them, because the server's own filter matches a policy's prefix exactly and
// would leave out a policy on a parent of the repository. A deadline of ctx,
// shorter or longer, bounds the listing; a ctx without one gets one, so that a
// server that never answers fails the listing.
func (l *SDKLister) Policies(ctx context.Context) ([]Policy, error) {
	fail := func(sentinel, cause error) error {
		return &store.Error{Op: "list", Name: "lifecycle policies", Err: sentinel, Cause: cause}
	}
	if err := ctx.Err(); err != nil {
		return nil, fail(store.ErrBackend, err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, l.timeout)
		defer cancel()
	}
	listed, err := l.c.GetPolicies(ctx, "")
	switch {
	case errors.Is(err, objstore.ErrObjectNotFound):
		return nil, fail(store.ErrNotFound, err)
	case err != nil:
		return nil, fail(store.ErrBackend, err)
	}
	policies := make([]Policy, 0, len(listed))
	for _, p := range listed {
		if p != nil {
			policies = append(policies, Policy{ID: p.ID, Prefix: p.Prefix, Action: p.Action})
		}
	}
	return policies, nil
}

// conflicts is the cause of an ErrConflict: every policy in conflict.
type conflicts []string

// Error names the policies.
func (c conflicts) Error() string { return strings.Join(c, ", ") }

// Check fails with ErrConflict, naming each policy, if a policy l lists
// deletes or archives objects of the repository under repoPrefix. New backups
// use packs older ones wrote, so removing objects by age destroys backups that
// are still kept. If the policies cannot be listed it fails too.
//
// The policies are checked against the prefix the repository's layout uses,
// which has no more than one slash at its end. A repoPrefix with a leading
// slash or with an empty, "." or ".." element inside fails with
// store.ErrInvalidName: a server may store its objects under the clean form,
// where a policy on them would not be seen.
func Check(ctx context.Context, l Lister, repoPrefix string) error {
	const op = "check policies"
	root := repo.NewLayout(repoPrefix).Prefix()
	if cleanPrefix(root) != root {
		return &store.Error{Op: op, Name: repoPrefix, Err: store.ErrInvalidName,
			Cause: fmt.Errorf("%w, use %q", errPrefixNotClean, cleanPrefix(repoPrefix))}
	}
	policies, err := l.Policies(ctx)
	if err != nil {
		return fmt.Errorf("the lifecycle policies of the server could not be read: %w", err)
	}
	var found conflicts
	for _, p := range policies {
		if p.Action != ActionDelete && p.Action != ActionArchive {
			continue
		}
		if overlap(root, p.Prefix) || overlap(root, cleanPrefix(p.Prefix)) {
			found = append(found, fmt.Sprintf("policy %q (action %s, prefix %q)", p.ID, p.Action, p.Prefix))
		}
	}
	if len(found) == 0 {
		return nil
	}
	return &store.Error{Op: op, Name: cmp.Or(root, "/"), Err: ErrConflict, Cause: found}
}

// overlap reports whether one of two prefixes selects names the other selects.
func overlap(a, b string) bool {
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// cleanPrefix returns the form of an object name prefix a file system gives
// it: no leading slash and no empty, "." or ".." elements. One slash at the
// end stays, because it is part of what a prefix selects.
func cleanPrefix(prefix string) string {
	clean := strings.TrimPrefix(path.Clean("/"+prefix), "/")
	if clean != "" && strings.HasSuffix(prefix, "/") {
		clean += "/"
	}
	return clean
}
