package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
)

// The policy actions that take an object away from where it was written.
const (
	// ActionDelete removes an object once it is old enough.
	ActionDelete = "delete"
	// ActionArchive moves an object to another store once it is old enough.
	ActionArchive = "archive"
)

// ErrPolicyConflict means a lifecycle policy of the server deletes or
// archives a repository's objects.
var ErrPolicyConflict = errors.New("store: lifecycle policy conflict")

// errPrefixNotClean is the cause of an ErrInvalidName for a repository prefix
// that a server could store under another name.
var errPrefixNotClean = errors.New("the repository prefix is not in its clean form")

// Policy is a lifecycle policy of the server a store writes to.
type Policy struct {
	// ID names the policy on the server.
	ID string
	// Prefix selects the objects the policy applies to by the start of their
	// name. The empty prefix selects every object.
	Prefix string
	// Action is what the policy does to them, such as ActionDelete.
	Action string
}

// PolicyLister is the optional capability of a store whose server can apply
// lifecycle policies.
type PolicyLister interface {
	// Policies returns every lifecycle policy of the server.
	Policies(ctx context.Context) ([]Policy, error)
}

// conflicts is the cause of an ErrPolicyConflict: every policy in conflict.
type conflicts []string

// Error names the policies.
func (c conflicts) Error() string { return strings.Join(c, ", ") }

// CheckPolicies fails with ErrPolicyConflict, naming each policy, if a policy
// l lists deletes or archives objects of the repository under repoPrefix. New
// backups use packs older ones wrote, so removing objects by age destroys
// backups that are still kept. If the policies cannot be listed it fails too.
//
// A repoPrefix with a leading slash or with an empty, "." or ".." element
// fails with ErrInvalidName: a server may store its objects under the clean
// form, where a policy on them would not be seen.
func CheckPolicies(ctx context.Context, l PolicyLister, repoPrefix string) error {
	const op = "check policies"
	if clean := cleanPrefix(repoPrefix); clean != repoPrefix {
		return newError(op, repoPrefix, ErrInvalidName,
			fmt.Errorf("%w, use %q", errPrefixNotClean, clean))
	}
	policies, err := l.Policies(ctx)
	if err != nil {
		return fmt.Errorf("the lifecycle policies of the server could not be read: %w", err)
	}
	root := repoPrefix
	if root != "" && !strings.HasSuffix(root, "/") {
		root += "/"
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
	return newError(op, cmp.Or(root, "/"), ErrPolicyConflict, found)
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
