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
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/keepnewest"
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

// AddPolicy adds a new lifecycle policy. It refuses a KeepNewest that
// common.ValidateKeepNewest refuses beside the policies held.
func (lm *LifecycleManager) AddPolicy(policy common.LifecyclePolicy) error {
	if err := policy.ValidateWritable(); err != nil {
		return err
	}
	lm.mutex.Lock()
	defer lm.mutex.Unlock()
	if err := common.ValidateKeepNewest(policy, slices.Collect(maps.Values(lm.policies))); err != nil {
		return err
	}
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
func (h policyHolder) WhileHeld(ctx context.Context, want []lifecycle.Held, act func(now []lifecycle.Held)) (bool, error) {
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
	act(held)
	return true, nil
}

// equalPolicy returns the policy held now that is equal to policy, and an empty
// one when there is none. never is true when no policy was ever added here.
func (h policyHolder) equalPolicy(ctx context.Context, policy *common.LifecyclePolicy) (equal lifecycle.Held, never bool, err error) {
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return lifecycle.Held{}, false, err
	}
	defer h.lm.mutex.RUnlock()
	for _, held := range h.held() {
		if lifecycle.SameRule(&held.Policy, policy) {
			return held, false, nil
		}
	}
	return lifecycle.Held{}, h.lm.adds == 0, nil
}

// whileAuthorized calls remove, which removes an object. When ctx names the
// policy a lifecycle pass acts for, it does so only if the store still holds
// that policy, and a policy change waits until remove is done. Otherwise it
// returns lifecycle.ErrPolicyChanged, or an error that wraps
// lifecycle.ErrPolicyUnread when ctx ended in the wait for the policies.
//
// A pass over a wrapper that hides the revisions names a policy without one. It
// stands for the equal policy held now. A store no policy was ever added to had
// none to withdraw: the policy is one the wrapper keeps itself.
//
// The answer is lifecycle.ErrProtected, and key stays, while another policy held
// then is a keep-newest one with key in a set.
func (m *Memory) whileAuthorized(ctx context.Context, key string, remove func() error) error {
	policy := lifecycle.AuthorizedBy(ctx)
	if policy == nil {
		return remove()
	}
	manager, ok := m.lifecycleManager.(*LifecycleManager)
	if !ok {
		return lifecycle.ErrPolicyChanged
	}
	holder := policyHolder{manager}
	want := *policy
	if want.Revision == "" {
		equal, never, err := holder.equalPolicy(ctx, &want.Policy)
		switch {
		case err != nil:
			return fmt.Errorf("%w: %w", lifecycle.ErrPolicyUnread, err)
		case never:
			return remove()
		}
		want = equal
	}
	var removed error
	held, err := holder.WhileHeld(ctx, []lifecycle.Held{want}, func(now []lifecycle.Held) {
		if removed = lifecycle.CheckProtected(lifecycle.OtherRules(now, []lifecycle.Held{want}), key); removed == nil {
			removed = remove()
		}
	})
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

// Process runs a single pass applying lifecycle policies to the storage. A policy
// that sets KeepNewest removes whole backup sets only, and the other policies
// leave the objects of those sets alone.
//
// AddPolicy and RemovePolicy wait until the pass has selected and removed its
// objects, so a changed count never meets a selection made by the old one. The
// policies are locked before the objects, as in whileAuthorized. An archive leaves
// its source in place, and is made without the lock.
func (lm *LifecycleManager) Process(storage *Memory) {
	for _, archive := range lm.expire(storage) {
		_ = storage.Archive(archive.key, archive.destination)
	}
}

// dueArchive is an object that an archive policy is due to copy.
type dueArchive struct {
	key         string
	destination common.Archiver
}

// expire removes what the policies expire, and returns what they archive.
func (lm *LifecycleManager) expire(storage *Memory) []dueArchive {
	lm.mutex.RLock()
	defer lm.mutex.RUnlock()
	policies := slices.Collect(maps.Values(lm.policies))
	held := lifecycle.KeepNewestRules(policies)
	enforced := common.EnforceablePolicies(context.Background(), policies)
	now := time.Now()

	storage.mu.Lock()
	defer storage.mu.Unlock()
	storage.removeExpiredSets(lifecycle.KeepNewestRules(enforced), now)
	var archives []dueArchive
	for i := range enforced {
		policy := &enforced[i]
		if policy.KeepNewest > 0 {
			continue
		}
		for key, obj := range storage.objects {
			if !strings.HasPrefix(key, policy.Prefix) || keepnewest.Holds(held, key) ||
				now.Sub(obj.metadata.LastModified) <= policy.Retention {
				continue
			}
			switch policy.Action {
			case actionDelete:
				delete(storage.objects, key)
			case actionArchive:
				if policy.Destination != nil {
					archives = append(archives, dueArchive{key: key, destination: policy.Destination})
				}
			}
		}
	}
	return archives
}

// removeExpiredSets removes the backup sets that rules expire at now. The caller
// holds the lock of the objects, so no write comes between the selection and the
// removal.
func (m *Memory) removeExpiredSets(rules []keepnewest.Rule, now time.Time) {
	if len(rules) == 0 {
		return
	}
	entries := make([]keepnewest.Entry, 0, len(m.objects))
	for key, obj := range m.objects {
		entries = append(entries, keepnewest.Entry{Key: key, Modified: obj.metadata.LastModified})
	}
	for _, set := range lifecycle.ExpiredSets(context.Background(), entries, rules, now) {
		for _, object := range set.Objects {
			delete(m.objects, object.Key)
		}
	}
}
