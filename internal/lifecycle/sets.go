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

package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/keepnewest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var (
	// ErrProtected is the answer of a storage that did not remove an object,
	// because a keep-newest policy it holds now has the object in a backup set.
	ErrProtected = errors.New("a keep-newest policy holds the object")
	// ErrSetMarked is its answer to a removal with a SetGuard while the marker
	// of the set is there.
	ErrSetMarked = errors.New("the backup set has its marker")
	// ErrCoverage is the error of a listing or a policy that meets a symbolic
	// link. The objects behind it have another key, so the policy would not
	// keep them from the other policies.
	ErrCoverage = fmt.Errorf("%w: a symbolic link lies on or under the prefix of a keep-newest policy", common.ErrNotSupported)
)

// OtherRules returns the keep-newest rules of now except those of the policies in
// acting. No removal for acting may touch an object in a set of these rules, also
// when the pass began before one of them was added.
func OtherRules(now, acting []Held) []keepnewest.Rule {
	var others []common.LifecyclePolicy
	for i := range now {
		id := now[i].Policy.ID
		if !slices.ContainsFunc(acting, func(held Held) bool { return held.Policy.ID == id }) {
			others = append(others, now[i].Policy)
		}
	}
	return KeepNewestRules(others)
}

// CheckProtected returns an error that wraps ErrProtected when one of rules has
// key in a backup set.
func CheckProtected(rules []keepnewest.Rule, key string) error {
	if keepnewest.Holds(rules, key) {
		return fmt.Errorf("%w: %s", ErrProtected, key)
	}
	return nil
}

// CheckLink returns an error that wraps ErrCoverage when the symbolic link name
// lies on the way to the prefix of one of rules, or under it.
func CheckLink(rules []keepnewest.Rule, name string) error {
	for _, rule := range rules {
		if rule.N > 0 && (strings.HasPrefix(name, rule.Prefix) || strings.HasPrefix(rule.Prefix, name+"/")) {
			return fmt.Errorf("%w: link %q, policy %q", ErrCoverage, name, rule.ID)
		}
	}
	return nil
}

// listingKey is the context key of the rules a pass lists a storage for.
type listingKey struct{}

// forListing returns a context that tells a storage that a pass with the
// keep-newest rules reads the listing. ListOptions has no field for it.
func forListing(ctx context.Context, rules []keepnewest.Rule) context.Context {
	return context.WithValue(ctx, listingKey{}, rules)
}

// ListingFor returns the keep-newest rules a listing is read for, and none when
// no pass reads it. A storage gives an object under such a rule no LastModified
// when it cannot tell the age, and fails the listing with the error of CheckLink.
func ListingFor(ctx context.Context) []keepnewest.Rule {
	rules, ok := ctx.Value(listingKey{}).([]keepnewest.Rule)
	if !ok {
		return nil
	}
	return rules
}

// SetGuard is the condition for the removal of an object other than the marker
// from a backup set. The storage checks it under the lock a writer of the marker
// takes. The zero value is no condition.
type SetGuard struct {
	// Marker is the key that must not exist.
	Marker string
	// Flush asks that the absence of the marker is made durable before the
	// removal, so that no power failure brings it back over a set with a gap.
	Flush bool
}

type setGuardKey struct{}

// WithSetGuard returns a context that gives guard to a conditional delete.
func WithSetGuard(ctx context.Context, guard SetGuard) context.Context {
	return context.WithValue(ctx, setGuardKey{}, guard)
}

// SetGuardOf returns the guard a conditional delete was called with.
func SetGuardOf(ctx context.Context) SetGuard {
	guard, ok := ctx.Value(setGuardKey{}).(SetGuard)
	if !ok {
		return SetGuard{}
	}
	return guard
}

// markerRetractions bounds how often RemoveSet removes a marker that was written
// during the removal of one object.
const markerRetractions = 3

// RemoveSet removes the objects of an expired set in their order, the marker of a
// complete set first, up to the first that stays.
//
// remove removes one object under guard and reports whether it is gone. Its error
// ends the set. marked returns the modification time of the marker, or an error
// that wraps common.ErrKeyNotFound.
//
// A marker written before the first removal completes the set, so the set stays
// and the error wraps ErrSetMarked. One written later stands over a set that has
// lost objects. It is removed, and the removal of the rest goes on.
func RemoveSet(set *keepnewest.Set, remove func(object keepnewest.Entry, guard SetGuard) (gone bool, err error), marked func(key string) (time.Time, error)) error {
	begun, flush := false, true
	for _, object := range set.Objects {
		if object.Key == set.Marker {
			if gone, err := remove(object, SetGuard{}); err != nil || !gone {
				return err
			}
			begun = true
			continue
		}
		for attempt := 0; ; attempt++ {
			gone, err := remove(object, SetGuard{Marker: set.Marker, Flush: flush})
			if err == nil {
				if !gone {
					return nil
				}
				break
			}
			if !errors.Is(err, ErrSetMarked) || !begun || attempt == markerRetractions {
				return err
			}
			if gone, err := retract(set.Marker, remove, marked); err != nil || !gone {
				return err
			}
			flush = true
		}
		begun, flush = true, false
	}
	return nil
}

// retract removes the marker of a set that has lost objects.
func retract(key string, remove func(keepnewest.Entry, SetGuard) (bool, error), marked func(string) (time.Time, error)) (gone bool, err error) {
	modified, err := marked(key)
	if errors.Is(err, common.ErrKeyNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the marker of a backup set in removal: %w", err)
	}
	return remove(keepnewest.Entry{Key: key, Modified: modified}, SetGuard{})
}
