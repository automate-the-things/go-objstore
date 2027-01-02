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
	"time"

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

// policyError is the error of a lifecycle policy that fails ValidateWritable. It
// reads as err, which wraps ErrInvalidArgument, and matches ErrInvalidPolicy too.
type policyError struct{ err error }

func (e *policyError) Error() string   { return e.err.Error() }
func (e *policyError) Unwrap() []error { return []error{ErrInvalidPolicy, e.err} }

// ValidateWritable returns the error AddPolicy gives for a policy no backend
// may store: ErrProviderOnlyPolicy for one that does not state its rule in full,
// since the stored policy would match more objects than the rule does. Else the
// ID must not be empty, the action must be "delete" or "archive" and the
// retention greater than zero. The error for these names the field and wraps
// ErrInvalidPolicy and ErrInvalidArgument, and for the retention also
// ErrInvalidRetention.
func (p *LifecyclePolicy) ValidateWritable() error {
	if p.providerOnly {
		return fmt.Errorf("%w: %q", ErrProviderOnlyPolicy, p.ID)
	}
	if p.ID == "" {
		return &policyError{fmt.Errorf("%w: lifecycle policy id must not be empty", ErrInvalidArgument)}
	}
	if p.Action != "delete" && p.Action != "archive" {
		return &policyError{fmt.Errorf("%w: lifecycle policy action must be 'delete' or 'archive', got %q", ErrInvalidArgument, p.Action)}
	}
	if err := p.ValidateRetention(); err != nil {
		return &policyError{err}
	}
	return nil
}

// ValidateDestination returns an error that wraps ErrInvalidPolicy and
// ErrInvalidArgument for a policy that archives without a Destination. The
// managers that keep the Destination with the policy refuse such a policy; the
// others have none to keep.
func (p *LifecyclePolicy) ValidateDestination() error {
	if p.Action == "archive" && p.Destination == nil {
		return &policyError{fmt.Errorf("%w: lifecycle policy destination must be set for the action 'archive'", ErrInvalidArgument)}
	}
	return nil
}

// sameRule reports whether p and o act on the same objects at the same age in
// the same way. The Destination is not compared. A rule that only the provider
// can apply is not the same as a plain one.
func (p *LifecyclePolicy) sameRule(o *LifecyclePolicy) bool {
	return p.ID == o.ID && p.Prefix == o.Prefix && p.Retention == o.Retention && p.Action == o.Action &&
		p.providerOnly == o.providerOnly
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
// written earlier or by hand can still hold one that fails the check, and a
// store returns the policies only its provider can apply. Those are left out,
// and an error with the ID is logged.
func EnforceablePolicies(ctx context.Context, policies []LifecyclePolicy) []LifecyclePolicy {
	valid := make([]LifecyclePolicy, 0, len(policies))
	for i := range policies {
		if err := policies[i].ValidateWritable(); err != nil {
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
	// AddPolicy adds a new lifecycle policy. It stores nothing and returns the
	// error of ValidateWritable for a policy that fails that check: one without
	// an ID, with an unknown action or with a retention that is not greater
	// than zero, and one that GetPolicies returned for a rule it does not state
	// in full.
	AddPolicy(policy LifecyclePolicy) error
	// RemovePolicy removes a lifecycle policy.
	RemovePolicy(id string) error
	// GetPolicies returns all the lifecycle policies.
	GetPolicies() ([]LifecyclePolicy, error)
}
