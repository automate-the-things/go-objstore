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

package common

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/keepnewest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
)

var (
	ErrInvalidPolicy         = ErrPolicyNil // Alias for backward compatibility
	ErrLifecycleNotSupported = ErrInvalidLifecycleManagerType
	// ErrProviderOnlyPolicy is returned by AddPolicy for a policy, or the ID of
	// a rule, that a policy does not state in full: the new rule would lose the
	// rest of it and match more objects.
	ErrProviderOnlyPolicy = fmt.Errorf("%w: only the storage provider can apply this lifecycle policy", ErrInvalidArgument)
)

// LifecyclePolicy defines a lifecycle policy for an object.
type LifecyclePolicy struct {
	// ID is the unique identifier for the policy.
	ID string
	// Prefix is the prefix of the objects to which the policy applies.
	Prefix string
	// Retention is the duration for which the object is retained. It must be
	// greater than zero.
	Retention time.Duration
	// Action is the action to be taken after the retention period.
	// It can be "delete" or "archive".
	Action string
	// Destination specifies where to archive to when Action=="archive".
	// For non-archive actions, this is ignored.
	Destination Archiver
	// KeepNewest, when above zero, makes a "delete" policy act on backup sets:
	// the directories directly under Prefix. The policy keeps this number of the
	// newest complete sets, whatever their age, and removes only whole sets.
	// Zero means not set. ValidateKeepNewest tells which policies can have it.
	KeepNewest int `json:",omitempty"`

	// providerOnly marks the policy of a rule that the policy does not state in
	// full. A pass does not apply it, since it matches more than the rule does.
	providerOnly bool

	// found is how CurrentPolicy found the policy, and nil for any other.
	found *foundPolicy
}

// foundPolicy is a policy as CurrentPolicy found it, with its revision. The
// Holder is that of the manager it was found in.
type foundPolicy struct {
	policyrev.Holder[LifecyclePolicy]
	policy heldPolicy
}

// Held returns the policy that was found.
func (f *foundPolicy) Held(context.Context) ([]heldPolicy, error) {
	return []heldPolicy{f.policy}, nil
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[LifecyclePolicy] {
		if policy, ok := v.(*LifecyclePolicy); ok && policy.found != nil {
			return policy.found
		}
		return nil
	})
	providerrule.RegisterMark(
		func(policy *LifecyclePolicy) { policy.providerOnly = true },
		func(policy *LifecyclePolicy) bool { return policy.providerOnly },
	)
	providerrule.Register(func(v any) providerrule.Reader[LifecyclePolicy] {
		if source, ok := v.(interface {
			ruleReader() providerrule.Reader[LifecyclePolicy]
		}); ok {
			return source.ruleReader()
		}
		return nil
	})
}

// ValidateRetention returns ErrInvalidRetention when the policy's retention is
// not greater than zero, whatever its action.
func (p *LifecyclePolicy) ValidateRetention() error {
	if p.Retention <= 0 {
		return fmt.Errorf("%w: got %v", ErrInvalidRetention, p.Retention)
	}
	return nil
}

// ValidateWritable returns the error AddPolicy gives for a policy no backend
// may store: ErrProviderOnlyPolicy for one that does not state its rule in full,
// since the stored policy would match more objects than the rule does, and else
// that of ValidateRetention.
func (p *LifecyclePolicy) ValidateWritable() error {
	if p.providerOnly {
		return fmt.Errorf("%w: %q", ErrProviderOnlyPolicy, p.ID)
	}
	return p.ValidateRetention()
}

// sameRule reports whether p and o act on the same objects at the same age in
// the same way. The Destination is not compared. A rule that only the provider
// can apply is not the same as a plain one.
func (p *LifecyclePolicy) sameRule(o *LifecyclePolicy) bool {
	return p.ID == o.ID && p.Prefix == o.Prefix && p.Retention == o.Retention && p.Action == o.Action &&
		p.KeepNewest == o.KeepNewest && p.providerOnly == o.providerOnly
}

// keepNewestError refuses a policy for its KeepNewest setting. It wraps
// ErrInvalidPolicy, whose text speaks of a nil policy, without that text.
type keepNewestError struct {
	msg   string
	kinds []error
}

func (e *keepNewestError) Error() string   { return e.msg }
func (e *keepNewestError) Unwrap() []error { return e.kinds }

// ValidateKeepNewest returns the error AddPolicy gives for a policy whose
// KeepNewest setting cannot be applied. held are the policies the manager holds.
// One with the ID of policy does not count, since policy takes its place.
//
// KeepNewest must not be negative. A policy that sets it must have the action
// "delete", a retention above zero, and a prefix that is empty or ends in "/"
// and that neither contains nor lies inside that of another such policy. The
// error wraps ErrInvalidPolicy and ErrInvalidArgument.
func ValidateKeepNewest(policy LifecyclePolicy, held []LifecyclePolicy) error {
	refuse := func(format string, args ...any) error {
		return &keepNewestError{
			msg:   fmt.Sprintf("lifecycle policy %q: ", policy.ID) + fmt.Sprintf(format, args...),
			kinds: []error{ErrInvalidPolicy, ErrInvalidArgument},
		}
	}
	switch {
	case policy.KeepNewest == 0:
		return nil
	case policy.KeepNewest < 0:
		return refuse("the keep-newest count must not be negative: got %d", policy.KeepNewest)
	case policy.Action != "delete":
		return refuse("a keep-newest count needs the action \"delete\": got %q", policy.Action)
	case policy.Retention <= 0:
		return refuse("a keep-newest count needs a retention greater than zero: got %v", policy.Retention)
	case policy.Prefix != "" && !strings.HasSuffix(policy.Prefix, "/"):
		return refuse("a keep-newest count needs a prefix that is empty or ends in \"/\": got %q", policy.Prefix)
	}
	for i := range held {
		other := &held[i]
		if other.KeepNewest > 0 && other.ID != policy.ID && keepnewest.Overlap(other.Prefix, policy.Prefix) {
			return refuse("its prefix %q overlaps the prefix %q of the keep-newest policy %q",
				policy.Prefix, other.Prefix, other.ID)
		}
	}
	return nil
}

// RefuseKeepNewest returns the error AddPolicy gives on a backend that hands
// expiry to the rules of its provider, which expire single objects by age and
// cannot keep the newest sets. It is nil for a policy without KeepNewest. For
// any other the error names the backend and wraps ErrInvalidPolicy and
// ErrNotSupported.
func RefuseKeepNewest(policy LifecyclePolicy, backend string) error {
	if policy.KeepNewest <= 0 {
		return ValidateKeepNewest(policy, nil)
	}
	return &keepNewestError{
		msg: fmt.Sprintf("lifecycle policy %q: the %s backend does not support a keep-newest count, its provider expires single objects by age",
			policy.ID, backend),
		kinds: []error{ErrInvalidPolicy, ErrNotSupported},
	}
}

// CurrentPolicy looks policy up in what the manager holds now. It returns the
// manager's own copy, and false when the policy was removed or changed. A pass
// calls it before each action, so a policy removed while it runs stops acting.
//
// The copy keeps the revision the manager gave the policy, when it can tell.
// policyrev.Of finds it there, so a pass over a wrapper that hides the manager
// can still name the revision it acts for.
func CurrentPolicy(manager LifecycleManager, policy *LifecyclePolicy) (LifecyclePolicy, bool, error) {
	if holder := policyrev.Of[LifecyclePolicy](manager); holder != nil {
		policies, err := holder.Held(context.Background())
		if err != nil {
			return LifecyclePolicy{}, false, err
		}
		for i := range policies {
			if policies[i].Policy.sameRule(policy) {
				current := policies[i].Policy
				current.found = &foundPolicy{Holder: holder, policy: policies[i]}
				return current, true, nil
			}
		}
		return LifecyclePolicy{}, false, nil
	}
	policies, err := PoliciesToEnforce(manager)
	if err != nil {
		return LifecyclePolicy{}, false, err
	}
	for i := range policies {
		if policies[i].sameRule(policy) {
			return policies[i], true, nil
		}
	}
	return LifecyclePolicy{}, false, nil
}

// PoliciesToEnforce returns the policies a pass may delete or archive by. A
// manager whose GetPolicies may answer with a policy that is not settled yet
// has EnforcedPolicies for this; every other manager answers with GetPolicies.
func PoliciesToEnforce(manager LifecycleManager) ([]LifecyclePolicy, error) {
	if enforced, ok := manager.(interface {
		EnforcedPolicies() ([]LifecyclePolicy, error)
	}); ok {
		return enforced.EnforcedPolicies()
	}
	return manager.GetPolicies()
}

// EnforceablePolicies returns the policies an expiry pass may apply. AddPolicy
// refuses a policy that ValidateWritable gives an error for, but a policy file
// written earlier or by hand can still hold one without a positive retention,
// and a store returns the policies only its provider can apply. Those are left
// out, and an error with the ID is logged. So is a policy whose KeepNewest
// setting cannot be applied, since it must not expire objects by age alone.
func EnforceablePolicies(ctx context.Context, policies []LifecyclePolicy) []LifecyclePolicy {
	valid := make([]LifecyclePolicy, 0, len(policies))
	for i := range policies {
		err := policies[i].ValidateWritable()
		if err == nil {
			err = ValidateKeepNewest(policies[i], nil)
		}
		if err != nil {
			slog.ErrorContext(ctx, "Lifecycle policy skipped",
				slog.String("policy_id", policies[i].ID), slog.Any("error", err))
			continue
		}
		valid = append(valid, policies[i])
	}
	return valid
}

// ruleReader returns what reads the rules of the wrapped storage for a
// lifecycle pass, and nil when nothing does. Encryption changes no rule, so a
// pass over the wrapper leaves the same rules out. Without a reader the marks
// of the policies GetPolicies forwards still tell those rules.
func (e *encryptedStorage) ruleReader() providerrule.Reader[LifecyclePolicy] {
	return providerrule.Of[LifecyclePolicy](e.underlying)
}

// LifecycleManager is the interface for managing lifecycle policies.
type LifecycleManager interface {
	// AddPolicy adds a new lifecycle policy. A policy whose retention is not
	// greater than zero is refused with ErrInvalidRetention, and one that
	// GetPolicies returned for a rule it does not state in full with
	// ErrProviderOnlyPolicy. One whose KeepNewest setting cannot be applied is
	// refused with the error of ValidateKeepNewest, or of RefuseKeepNewest.
	AddPolicy(policy LifecyclePolicy) error
	// RemovePolicy removes a lifecycle policy.
	RemovePolicy(id string) error
	// GetPolicies returns all the lifecycle policies.
	GetPolicies() ([]LifecyclePolicy, error)
}
