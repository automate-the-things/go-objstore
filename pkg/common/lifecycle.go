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
)

var (
	ErrInvalidPolicy         = ErrPolicyNil // Alias for backward compatibility
	ErrLifecycleNotSupported = ErrInvalidLifecycleManagerType
	// ErrProviderOnlyPolicy is returned by AddPolicy for the ID of a rule that
	// a policy does not state in full: the new rule would lose the rest of it
	// and match more objects.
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
// may store, which is that of ValidateRetention.
func (p *LifecyclePolicy) ValidateWritable() error {
	return p.ValidateRetention()
}

// sameRule reports whether p and o act on the same objects at the same age in
// the same way. The Destination is not compared.
func (p *LifecyclePolicy) sameRule(o *LifecyclePolicy) bool {
	return p.ID == o.ID && p.Prefix == o.Prefix && p.Retention == o.Retention && p.Action == o.Action
}

// CurrentPolicy looks policy up in what the manager holds now. It returns the
// manager's own copy, and false when the policy was removed or changed. A pass
// calls it before each action, so a policy removed while it runs stops acting.
func CurrentPolicy(manager LifecycleManager, policy *LifecyclePolicy) (LifecyclePolicy, bool, error) {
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
// refuses a policy without a positive retention, but a policy file written
// earlier or by hand can still hold one: it is left out, and an error with its
// ID is logged.
func EnforceablePolicies(ctx context.Context, policies []LifecyclePolicy) []LifecyclePolicy {
	valid := make([]LifecyclePolicy, 0, len(policies))
	for i := range policies {
		if err := policies[i].ValidateRetention(); err != nil {
			slog.ErrorContext(ctx, "Lifecycle policy skipped",
				slog.String("policy_id", policies[i].ID), slog.Any("error", err))
			continue
		}
		valid = append(valid, policies[i])
	}
	return valid
}

// LifecycleRules returns the rules of the wrapped storage, and those of them
// only its provider can apply. Encryption changes no rule, so a pass over the
// wrapper leaves the same rules out.
func (e *encryptedStorage) LifecycleRules() (policies []LifecyclePolicy, providerOnly []string, err error) {
	if holder, ok := e.underlying.(interface {
		LifecycleRules() ([]LifecyclePolicy, []string, error)
	}); ok {
		return holder.LifecycleRules()
	}
	policies, err = e.underlying.GetPolicies()
	return policies, nil, err
}

// LifecycleManager is the interface for managing lifecycle policies.
type LifecycleManager interface {
	// AddPolicy adds a new lifecycle policy. A policy whose retention is not
	// greater than zero is refused with ErrInvalidRetention.
	AddPolicy(policy LifecyclePolicy) error
	// RemovePolicy removes a lifecycle policy.
	RemovePolicy(id string) error
	// GetPolicies returns all the lifecycle policies.
	GetPolicies() ([]LifecyclePolicy, error)
}
