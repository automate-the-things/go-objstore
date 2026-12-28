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

package memory

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

// LifecycleManager is an in-memory lifecycle manager for the memory storage backend.
type LifecycleManager struct {
	policies map[string]common.LifecyclePolicy
	// revisions holds the number of the AddPolicy call that added a policy,
	// and adds counts those calls.
	revisions map[string]uint64
	adds      uint64
	mutex     sync.RWMutex
	interval  time.Duration
}

// NewLifecycleManager creates a new in-memory lifecycle manager.
func NewLifecycleManager() *LifecycleManager {
	return &LifecycleManager{
		policies:  make(map[string]common.LifecyclePolicy),
		revisions: make(map[string]uint64),
		interval:  time.Hour,
	}
}

// AddPolicy adds a new lifecycle policy.
func (lm *LifecycleManager) AddPolicy(policy common.LifecyclePolicy) error {
	if err := policy.ValidateWritable(); err != nil {
		return err
	}
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	lm.policies[policy.ID] = policy
	lm.adds++
	lm.revisions[policy.ID] = lm.adds
	return nil
}

// RemovePolicy removes a lifecycle policy.
func (lm *LifecycleManager) RemovePolicy(id string) error {
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	delete(lm.policies, id)
	delete(lm.revisions, id)
	return nil
}

// GetPolicies returns all the lifecycle policies.
func (lm *LifecycleManager) GetPolicies() ([]common.LifecyclePolicy, error) {
	lm.mutex.RLock()
	defer lm.mutex.RUnlock()
	policies := make([]common.LifecyclePolicy, 0, len(lm.policies))
	for _, policy := range lm.policies {
		policies = append(policies, policy)
	}
	return policies, nil
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[common.LifecyclePolicy] {
		// An unexported method is found on a type that embeds *Memory too.
		if source, ok := v.(interface {
			revisionHolder() policyrev.Holder[common.LifecyclePolicy]
		}); ok {
			return source.revisionHolder()
		}
		return nil
	})
}

func (lm *LifecycleManager) revisionHolder() policyrev.Holder[common.LifecyclePolicy] {
	return policyHolder{lm}
}

// revisionHolder is that of the store's lifecycle manager.
func (m *Memory) revisionHolder() policyrev.Holder[common.LifecyclePolicy] {
	if m.lifecycleManager == nil {
		return nil
	}
	return policyrev.Of[common.LifecyclePolicy](m.lifecycleManager)
}

// policyHolder gives a pass the revisions of a LifecycleManager.
type policyHolder struct{ lm *LifecycleManager }

// Held returns all the lifecycle policies with their revisions.
func (h policyHolder) Held(ctx context.Context) ([]lifecycle.Held, error) {
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return nil, err
	}
	defer h.lm.mutex.RUnlock()
	return h.held(), nil
}

// held is Held. The caller holds the mutex.
func (h policyHolder) held() []lifecycle.Held {
	policies := make([]lifecycle.Held, 0, len(h.lm.policies))
	for id, policy := range h.lm.policies {
		policies = append(policies, lifecycle.Held{Policy: policy, Revision: strconv.FormatUint(h.lm.revisions[id], 10)})
	}
	return policies
}

// WhileHeld implements policyrev.Holder. AddPolicy and RemovePolicy wait until
// act has returned.
func (h policyHolder) WhileHeld(ctx context.Context, want []lifecycle.Held, act func()) (bool, error) {
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return false, err
	}
	defer h.lm.mutex.RUnlock()
	held := h.held()
	for i := range want {
		if _, ok := policyrev.Match(held, &want[i], lifecycle.SameRule); !ok {
			return false, nil
		}
	}
	act()
	return true, nil
}

// whileAuthorized calls remove, which removes an object. When ctx names the
// policy a lifecycle pass acts for, it does so only if the store still holds
// that policy, and a policy change waits until remove is done. Otherwise it
// returns lifecycle.ErrPolicyChanged, or an error that wraps
// lifecycle.ErrPolicyUnread when ctx ended in the wait for the policies.
func (m *Memory) whileAuthorized(ctx context.Context, remove func() error) error {
	policy := lifecycle.AuthorizedBy(ctx)
	if policy == nil {
		return remove()
	}
	holder := m.revisionHolder()
	if holder == nil {
		return lifecycle.ErrPolicyChanged
	}
	want := *policy
	if want.Revision == "" {
		// A pass over a wrapper that hides the revisions names a policy
		// without one. It stands for the equal policy held now.
		policies, err := holder.Held(ctx)
		if err != nil {
			return fmt.Errorf("%w: %w", lifecycle.ErrPolicyUnread, err)
		}
		for i := range policies {
			if lifecycle.SameRule(&policies[i].Policy, &want.Policy) {
				want = policies[i]
			}
		}
	}
	var removed error
	held, err := holder.WhileHeld(ctx, []lifecycle.Held{want}, func() { removed = remove() })
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", lifecycle.ErrPolicyUnread, err)
	case !held:
		return lifecycle.ErrPolicyChanged
	}
	return removed
}

// Run runs the lifecycle manager in a background loop.
func (lm *LifecycleManager) Run(storage *Memory) {
	for {
		lm.Process(storage)
		time.Sleep(lm.interval)
	}
}

// Process runs a single pass applying lifecycle policies to the storage.
func (lm *LifecycleManager) Process(storage *Memory) {
	lm.mutex.RLock()
	policies := make([]common.LifecyclePolicy, 0, len(lm.policies))
	for _, policy := range lm.policies {
		policies = append(policies, policy)
	}
	lm.mutex.RUnlock()

	for _, policy := range common.EnforceablePolicies(context.Background(), policies) {
		// Get all keys matching the prefix
		storage.mu.RLock()
		var keysToProcess []string
		for key, obj := range storage.objects {
			if strings.HasPrefix(key, policy.Prefix) {
				if time.Since(obj.metadata.LastModified) > policy.Retention {
					keysToProcess = append(keysToProcess, key)
				}
			}
		}
		storage.mu.RUnlock()

		// Process each key outside of the read lock
		for _, key := range keysToProcess {
			switch policy.Action {
			case actionDelete:
				_ = storage.Delete(key)
			case actionArchive:
				if policy.Destination != nil {
					_ = storage.Archive(key, policy.Destination)
				}
			}
		}
	}
}
