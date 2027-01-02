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

// Package lifecycle holds the manual lifecycle pass that the servers and the
// CLI share.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/keepnewest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ErrListingStalled is returned by Apply when a storage reports a truncated
// listing page but gives no new continuation token.
var ErrListingStalled = errors.New("listing did not advance")

// Rules are the lifecycle policies a storage holds, as a pass needs them.
type Rules struct {
	// Policies are all policies, also those ProviderOnly names.
	Policies []common.LifecyclePolicy
	// ProviderOnly holds the IDs of the rules in force that no policy states
	// in full. A policy with such an ID matches more objects than the rule
	// does, and a rule that no policy can stand for has none in Policies. A
	// pass applies none of them and names them in its error.
	ProviderOnly []string

	// revisions is nil for rules that ReadRules did not read.
	revisions *revisions
}

// Held is a policy with its revision.
type Held = policyrev.Held[common.LifecyclePolicy]

// SameRule reports whether a and b act on the same objects at the same age in
// the same way. The destinations are not compared.
func SameRule(a, b *common.LifecyclePolicy) bool {
	return a.ID == b.ID && a.Prefix == b.Prefix && a.Retention == b.Retention && a.Action == b.Action &&
		a.KeepNewest == b.KeepNewest
}

// KeepNewestRules returns the rules of those policies that set a keep-newest
// count.
func KeepNewestRules(policies []common.LifecyclePolicy) []keepnewest.Rule {
	var rules []keepnewest.Rule
	for i := range policies {
		if p := &policies[i]; p.KeepNewest > 0 {
			rules = append(rules, keepnewest.Rule{ID: p.ID, Prefix: p.Prefix, N: p.KeepNewest, Retention: p.Retention})
		}
	}
	return rules
}

// ExpiredSets returns the backup sets that rules remove at now. It logs each rule
// that has too few complete sets, for which nothing expires.
func ExpiredSets(ctx context.Context, entries []keepnewest.Entry, rules []keepnewest.Rule, now time.Time) []keepnewest.Set {
	kept, expire := keepnewest.Plan(entries, rules, now)
	complete := make(map[string]int) // by rule ID
	for i := range kept {
		complete[kept[i].RuleID]++
	}
	for _, rule := range rules {
		if n := complete[rule.ID]; n < rule.N {
			slog.WarnContext(ctx, "Nothing expires for the keep-newest policy, it has too few complete backup sets",
				slog.String("policy_id", rule.ID), slog.Int("complete_sets", n), slog.Int("keep_newest", rule.N))
		}
	}
	return expire
}

// revisions are those of the policies when the pass began.
type revisions struct {
	holder policyrev.Holder[common.LifecyclePolicy] // nil when storage has none
	held   []Held
	err    error // of the read
}

// readRevisions reads the revisions of the policies storage holds now.
func readRevisions(ctx context.Context, storage common.Storage) *revisions {
	r := &revisions{holder: policyrev.Of[common.LifecyclePolicy](storage)}
	if r.holder != nil {
		r.held, r.err = r.holder.Held(ctx)
	}
	return r
}

// current looks policy up again at the revision the pass began with. Another
// revision, also of an equal policy, is not held.
func (r *revisions) current(ctx context.Context, policy *common.LifecyclePolicy) (Held, bool, error) {
	if r.err != nil {
		return Held{}, false, r.err
	}
	for i := range r.held {
		if !SameRule(&r.held[i].Policy, policy) {
			continue
		}
		now, err := r.holder.Held(ctx)
		if err != nil {
			return Held{}, false, err
		}
		current, ok := policyrev.Match(now, &r.held[i], SameRule)
		return current, ok, nil
	}
	return Held{}, false, nil
}

// ReadRules is ReadRulesContext without an end of the wait.
func ReadRules(storage common.Storage) (Rules, error) {
	return ReadRulesContext(context.Background(), storage)
}

// policyReadWait bounds one read of the rules, with every call it makes.
var policyReadWait = 10 * time.Second

// errPolicyReadBusy is the answer when that read took too long.
var errPolicyReadBusy = fmt.Errorf("%w: the lifecycle policies are still being read", common.ErrUnavailable)

// ReadRulesContext returns the rules of storage. They are always those its own
// GetPolicies gives, so a wrapper that leaves a rule out, or refuses the call,
// is heard also when the store in it can tell more. What that store tells only
// narrows the rules down:
//
// A storage that can tell the revisions of its policies (the local backend) is
// asked for them first. A pass acts by a rule only at the revision read here.
//
// The read ends with ctx, and after policyReadWait with an error that wraps
// common.ErrUnavailable. A cloud store with a providerrule.Source gets the
// context in its calls, also behind the client-side encryption. A call that takes
// no context runs on after the answer, and its result is dropped. The next read
// of that storage waits for it to end, so a storage that gives no answer has one
// such call at a time.
//
// The registered providerrule.Reader of a storage names the rules in force, and
// those only the provider can apply. Without one, such as for a wrapper that
// hides a cloud store, the marks of the policies tell the latter, and a rule
// that has no policy is not named then.
func ReadRulesContext(ctx context.Context, storage common.Storage) (Rules, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, policyReadWait, errPolicyReadBusy)
	defer cancel()
	rules, err := readRules(ctx, storage)
	switch {
	case err == nil:
		return rules, nil
	case ctx.Err() != nil:
		// A store words the end of its context in its own way.
		return Rules{}, context.Cause(ctx)
	default:
		return Rules{}, err
	}
}

// readRules is ReadRulesContext without a deadline of its own.
func readRules(ctx context.Context, storage common.Storage) (Rules, error) {
	rules := Rules{revisions: readRevisions(ctx, storage)}
	if err := rules.revisions.err; err != nil {
		return Rules{}, err
	}
	source := providerrule.SourceOf[common.LifecyclePolicy](storage)
	var err error
	if source != nil && source.Store == any(storage) {
		// Nothing in between can give other rules, so one read tells all.
		rules.Policies, rules.ProviderOnly, err = source.Read(ctx)
		return rules, err
	}
	rules.Policies, _, err = readUntilDone(ctx, storage, func() ([]common.LifecyclePolicy, []string, error) {
		policies, err := storage.GetPolicies()
		return policies, nil, err
	})
	if err != nil {
		return Rules{}, err
	}
	var inForce []common.LifecyclePolicy
	var providerOnly []string
	if source != nil {
		inForce, providerOnly, err = source.Read(ctx)
	} else if read := providerrule.Of[common.LifecyclePolicy](storage); read != nil {
		inForce, providerOnly, err = readUntilDone(ctx, storage, read)
	} else {
		rules.ProviderOnly = markedIDs(rules.Policies)
		return rules, nil
	}
	if err != nil {
		return Rules{}, err
	}
	rules.Policies, rules.ProviderOnly = narrow(rules.Policies, inForce, providerOnly)
	return rules, nil
}

// pendingReads has the pendingKey of each storage with a call of readUntilDone
// under way, also when nobody waits for its answer any more.
var pendingReads sync.Map

// pendingKey is what stands for storage in pendingReads. A value Go cannot
// compare cannot be told from others of its type, so they share the type.
func pendingKey(storage common.Storage) any {
	if reflect.ValueOf(storage).Comparable() {
		return storage
	}
	return reflect.TypeOf(storage)
}

// readUntilDone calls read, which takes no context, and returns at the end of
// ctx also when read has not. It first waits until no earlier call for storage
// is under way. It does not take the answer of that one, which may be older than
// a change of the policies. No call is made when ctx has ended before, and an
// answer that comes after the end of ctx is dropped. A panic of read goes on in
// the caller, where a server recovers it.
func readUntilDone(ctx context.Context, storage common.Storage, read providerrule.Reader[common.LifecyclePolicy]) ([]common.LifecyclePolicy, []string, error) {
	key := pendingKey(storage)
	if err := policyrev.Poll(ctx, func() bool {
		_, pending := pendingReads.LoadOrStore(key, struct{}{})
		return !pending
	}); err != nil {
		return nil, nil, err
	}
	type answer struct {
		policies     []common.LifecyclePolicy
		providerOnly []string
		err          error
		panicked     any
	}
	answers := make(chan answer, 1)
	go func() {
		var got answer
		defer func() {
			got.panicked = recover()
			pendingReads.Delete(key)
			answers <- got
		}()
		got.policies, got.providerOnly, got.err = read()
	}()
	select {
	case got := <-answers:
		if got.panicked != nil {
			panic(got.panicked)
		}
		if ctx.Err() != nil {
			return nil, nil, context.Cause(ctx)
		}
		return got.policies, got.providerOnly, got.err
	case <-ctx.Done():
		return nil, nil, context.Cause(ctx)
	}
}

// narrow returns the given policies whose rule is in force, and the IDs of
// providerOnly without those of rules that were not given. A policy changed
// between the two reads is left out, and the next pass acts by the new rule.
func narrow(given, inForce []common.LifecyclePolicy, providerOnly []string) (policies []common.LifecyclePolicy, named []string) {
	has := func(policies []common.LifecyclePolicy, id string) bool {
		return slices.ContainsFunc(policies, func(p common.LifecyclePolicy) bool { return p.ID == id })
	}
	for i := range given {
		if slices.ContainsFunc(inForce, func(p common.LifecyclePolicy) bool { return SameRule(&p, &given[i]) }) {
			policies = append(policies, given[i])
		}
	}
	for _, id := range providerOnly {
		// An ID that no policy in force has is that of a rule without a
		// policy, which GetPolicies cannot give.
		if has(given, id) || !has(inForce, id) {
			named = append(named, id)
		}
	}
	return policies, named
}

// markedIDs returns the IDs of the policies marked as not stating their rule in
// full.
func markedIDs(policies []common.LifecyclePolicy) []string {
	var ids []string
	for i := range policies {
		if providerrule.Marked(&policies[i]) {
			ids = append(ids, policies[i].ID)
		}
	}
	return ids
}

// Options are the settings of a pass.
type Options struct {
	// Backend is the name the errors give the storage.
	Backend string
	// PageSize is the number of objects listed at a time.
	PageSize int
	// OnError, when not nil, gets each object a policy could not act on.
	OnError func(key, action string, err error)
}

// Result reports what a pass did. It is valid beside an error too.
type Result struct {
	// ObjectsProcessed counts the objects deleted or archived.
	ObjectsProcessed int
	// NotApplied is nil, or an error that wraps common.ErrNotSupported and
	// names the policies the pass left out or ended.
	NotApplied error
}

// Apply applies rules to the objects of storage once. It pages through the
// whole listing, and deletes or archives the objects of a page that are older
// than a matching policy's retention before it lists the next page. Only the
// object a continuation token names waits until the next page is read, since a
// backend may look that key up to resume. Every age is judged against the time
// the pass began, and an action applies only to the revision listed.
//
// When a policy sets KeepNewest, the pass reads the whole listing before it acts,
// and a listing that fails leaves every object in place. Such a policy removes
// whole backup sets only, the marker first, and ends a set at the first object it
// cannot remove. The other policies leave every object of a set alone. An object
// without a modification time under the prefix of such a policy keeps all sets
// of that policy, and Apply returns an error once the rest is done.
//
// A policy that was removed or changed since the pass began acts no more, also
// when that happens during its action: a storage that can tell the revision of a
// policy (the local backend) then keeps the object, also when an equal policy
// was added again. A policy without a positive
// retention is skipped and logged, and so is an object the listing gives no
// modification time for.
//
// A policy is left out when only the provider can apply its rule, when storage
// lacks the capability its action needs (common.ConditionalDeleter or
// common.ConditionalArchiver), and when it archives without a destination. One
// whose action answers common.ErrNotSupported ends there. The other policies
// are applied, and Apply returns Result.NotApplied as its error.
//
// Any other error stops the pass: that of a listing or of a policy lookup, a
// listing that does not advance (ErrListingStalled), an action that answers
// common.ErrUnavailable, and the end of ctx, also during the last action.
func Apply(ctx context.Context, storage common.Storage, rules Rules, opts Options) (Result, error) {
	now := time.Now()
	if rules.revisions == nil {
		rules.revisions = readRevisions(ctx, storage)
	}
	p := &pass{storage: storage, opts: opts, revisions: rules.revisions, ended: make(map[string]bool)}
	policies := p.applicable(ctx, rules)
	var err error
	switch held := KeepNewestRules(rules.Policies); {
	case len(policies) == 0:
	case len(held) > 0:
		err = p.runWithSets(ctx, policies, held, now)
	default:
		err = p.run(ctx, policies, now)
	}
	result := Result{ObjectsProcessed: p.processed, NotApplied: p.notApplied()}
	if err != nil {
		return result, err
	}
	return result, result.NotApplied
}

// pass is what one Apply call keeps from page to page.
type pass struct {
	storage      common.Storage
	opts         Options
	revisions    *revisions
	processed    int
	ended        map[string]bool // IDs of the policies that act no more
	leftOut      []string
	unverified   []string // archive policies the storage did not find again
	providerOnly []string
}

// applicable returns the policies the pass can apply and keeps the IDs of those
// it cannot. An action needs a condition that names the revision:
// common.ConditionalDeleter for a delete and common.ConditionalArchiver for an
// archive. An ETag is no such condition, since on some backends it names the
// content only.
func (p *pass) applicable(ctx context.Context, rules Rules) []common.LifecyclePolicy {
	p.providerOnly = rules.ProviderOnly
	for _, id := range rules.ProviderOnly {
		slog.WarnContext(ctx, "Lifecycle policy left to the storage provider",
			slog.String("policy_id", id),
			slog.String("reason", "the rule holds what a lifecycle policy cannot"))
	}
	var stated []common.LifecyclePolicy
	for i := range rules.Policies {
		if !slices.Contains(rules.ProviderOnly, rules.Policies[i].ID) && !providerrule.Marked(&rules.Policies[i]) {
			stated = append(stated, rules.Policies[i])
		}
	}

	_, deletes := p.storage.(common.ConditionalDeleter)
	_, archives := p.storage.(common.ConditionalArchiver)
	var policies []common.LifecyclePolicy
	for _, policy := range common.EnforceablePolicies(ctx, stated) {
		switch {
		case policy.Action == "delete" && !deletes, policy.Action == "archive" && !archives:
			p.leftOut = append(p.leftOut, policy.ID)
		case policy.Action == "archive" && policy.Destination == nil:
			warnNotApplied(ctx, policy.ID, errNoArchiveDestination)
			p.leftOut = append(p.leftOut, policy.ID)
		default:
			policies = append(policies, policy)
		}
	}
	return policies
}

// run goes through the listing. now is the time every age is judged against.
func (p *pass) run(ctx context.Context, policies []common.LifecyclePolicy, now time.Time) error {
	var held []action // of the object the last continuation token names
	err := p.eachPage(ctx, func(page *common.ListResult) error {
		due := slices.Concat(held, dueActions(ctx, page.Objects, policies, now))
		held = nil
		if page.Truncated {
			// A backend that resumes by looking up the token's key would
			// start again from the first object if that key were gone.
			cut := len(due)
			for cut > 0 && due[cut-1].key == page.NextToken {
				cut--
			}
			due, held = due[:cut], slices.Clone(due[cut:])
		}
		return p.act(ctx, due)
	})
	if err != nil {
		return err
	}
	// An action can succeed, or leave its object, although ctx ended meanwhile,
	// and no later look at ctx follows the last.
	return ctx.Err()
}

// eachPage calls visit with each page of the listing, before it reads the next.
func (p *pass) eachPage(ctx context.Context, visit func(page *common.ListResult) error) error {
	opts := &common.ListOptions{MaxResults: p.opts.PageSize}
	tokens := make(map[string]bool)
	for {
		page, err := p.storage.ListWithOptions(ctx, opts)
		if err != nil {
			return err
		}
		// A truncated page that does not advance would loop forever or,
		// if the pass stopped there, leave the rest of the store unseen.
		if page.Truncated && (page.NextToken == "" || tokens[page.NextToken]) {
			return fmt.Errorf("%w: listing backend %q reported a truncated page without a new continuation token",
				ErrListingStalled, p.opts.Backend)
		}
		if err := visit(page); err != nil {
			return err
		}
		if !page.Truncated {
			return nil
		}
		tokens[page.NextToken] = true
		opts = &common.ListOptions{MaxResults: p.opts.PageSize, ContinueFrom: page.NextToken}
	}
}

// runWithSets is run for policies of which some set KeepNewest. It acts only
// after the whole listing was read. held are the rules of all policies of the
// storage that set it, also of those the pass does not apply.
func (p *pass) runWithSets(ctx context.Context, policies []common.LifecyclePolicy, held []keepnewest.Rule, now time.Time) error {
	rules := KeepNewestRules(policies)
	byAge := slices.DeleteFunc(slices.Clone(policies), func(policy common.LifecyclePolicy) bool { return policy.KeepNewest > 0 })
	var due []action
	var entries []keepnewest.Entry
	var unknown error
	blocked := make(map[string]bool) // by rule ID
	err := p.eachPage(forListing(ctx, held), func(page *common.ListResult) error {
		var outside []*common.ObjectInfo // of every set
		for _, obj := range page.Objects {
			if obj == nil {
				continue
			}
			at := slices.IndexFunc(rules, func(rule keepnewest.Rule) bool { return strings.HasPrefix(obj.Key, rule.Prefix) })
			switch {
			case at >= 0 && (obj.Metadata == nil || obj.Metadata.LastModified.IsZero()):
				if !blocked[rules[at].ID] {
					unknown = errors.Join(unknown, fmt.Errorf("policy %q removed nothing: %w for %q",
						rules[at].ID, errNoModified, obj.Key))
				}
				blocked[rules[at].ID] = true
				continue
			case at >= 0:
				entries = append(entries, keepnewest.Entry{Key: obj.Key, Modified: obj.Metadata.LastModified})
			}
			if !keepnewest.Holds(held, obj.Key) {
				outside = append(outside, obj)
			}
		}
		due = append(due, dueActions(ctx, outside, byAge, now)...)
		return nil
	})
	if err != nil {
		return err
	}
	if err := p.act(ctx, due); err != nil {
		return err
	}
	rules = slices.DeleteFunc(rules, func(rule keepnewest.Rule) bool { return blocked[rule.ID] })
	for _, set := range ExpiredSets(ctx, entries, rules, now) {
		at := slices.IndexFunc(policies, func(policy common.LifecyclePolicy) bool { return policy.ID == set.RuleID })
		if err := p.removeSet(ctx, &policies[at], &set); err != nil {
			return err
		}
	}
	return errors.Join(ctx.Err(), unknown)
}

// removeSet removes the objects of an expired set as RemoveSet describes. The
// error it returns stops the pass.
func (p *pass) removeSet(ctx context.Context, policy *common.LifecyclePolicy, set *keepnewest.Set) error {
	stays := func(key, reason string) {
		if !p.ended[policy.ID] {
			slog.WarnContext(ctx, "The rest of an expired backup set stays, "+reason,
				slog.String("policy_id", policy.ID), slog.String("key", key))
		}
	}
	err := RemoveSet(set, func(object keepnewest.Entry, guard SetGuard) (bool, error) {
		gone, err := p.step(WithSetGuard(ctx, guard),
			&action{key: object.Key, policy: policy, seen: common.Metadata{LastModified: object.Modified}})
		if err == nil && !gone {
			stays(object.Key, "an object of it was not removed")
		}
		return gone, err
	}, func(key string) (time.Time, error) {
		metadata, err := p.storage.GetMetadata(ctx, key)
		if err != nil {
			return time.Time{}, err
		}
		return metadata.LastModified, nil
	})
	if errors.Is(err, ErrSetMarked) {
		stays(set.Marker, "its marker was written")
		return nil
	}
	return err
}

// action is an object a policy is due to act on. It keeps the revision the
// listing showed, so the action applies only to that revision: an object
// replaced since then is left alone.
type action struct {
	key    string
	policy *common.LifecyclePolicy
	seen   common.Metadata
}

// dueActions returns what policies are due to do to objects at now, in the
// order of the listing.
func dueActions(ctx context.Context, objects []*common.ObjectInfo, policies []common.LifecyclePolicy, now time.Time) []action {
	var due []action
	for _, obj := range objects {
		if obj == nil || obj.Metadata == nil {
			continue
		}
		for i := range policies {
			policy := &policies[i]
			if !strings.HasPrefix(obj.Key, policy.Prefix) {
				continue
			}
			if obj.Metadata.LastModified.IsZero() {
				slog.WarnContext(ctx, "Object skipped by the lifecycle policies",
					slog.String("key", obj.Key),
					slog.String("reason", "the listing gave no modification time, so its age is unknown"))
				break
			}
			if now.Sub(obj.Metadata.LastModified) <= policy.Retention {
				continue
			}
			due = append(due, action{key: obj.Key, policy: policy, seen: *obj.Metadata})
		}
	}
	return due
}

// currentPolicyReader is a storage that can look a policy up again without a
// provider call. On any other storage a pass uses the policies it was given.
type currentPolicyReader interface {
	CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error)
}

var (
	// ErrPolicyChanged is the answer of a storage that did not remove an
	// object, because the policy that authorized it was removed or changed.
	ErrPolicyChanged = errors.New("lifecycle policy removed or changed")
	// ErrPolicyUnread is its answer when it cannot tell, because its policies
	// cannot be read.
	ErrPolicyUnread = errors.New("the lifecycle policies cannot be read")
	// errNoModified keeps the sets of a keep-newest policy, because the time
	// of one of them is unknown.
	errNoModified = errors.New("the listing gave no modification time")
)

// authorizationKey is the context key of the policy a pass acts for.
type authorizationKey struct{}

// withAuthorization returns a context that names the policy the conditional
// delete or archive called with it is for. The two interfaces have no parameter
// for it, and a wrapper of a storage passes a context on unchanged.
func withAuthorization(ctx context.Context, policy *Held) context.Context {
	return context.WithValue(ctx, authorizationKey{}, policy)
}

// AuthorizedBy returns the policy, at the revision the pass read, that a
// conditional delete or archive called with ctx is for. It is nil for a call
// that no pass made.
func AuthorizedBy(ctx context.Context) *Held {
	policy, ok := ctx.Value(authorizationKey{}).(*Held)
	if !ok {
		return nil
	}
	return policy
}

// lookedUp returns policy with the revision a CurrentPolicy call found it at.
// Without one the revision is empty. The local backend then acts only while it
// holds an equal policy, for an archive with the same destination.
func lookedUp(ctx context.Context, policy *common.LifecyclePolicy) (Held, error) {
	acting := Held{Policy: *policy}
	holder := policyrev.Of[common.LifecyclePolicy](policy)
	if holder == nil {
		return acting, nil
	}
	found, err := holder.Held(ctx)
	if err != nil {
		return Held{}, err
	}
	for i := range found {
		if SameRule(&found[i].Policy, policy) {
			acting.Revision = found[i].Revision
		}
	}
	return acting, nil
}

// current looks the policy of a pass up again, and returns the context to act
// for it in. A policy removed or changed since the pass began is not held. One
// still held acts with its current destination.
func (p *pass) current(ctx context.Context, policy *common.LifecyclePolicy) (_ context.Context, _ common.LifecyclePolicy, held bool, err error) {
	if p.revisions.holder != nil {
		current, held, err := p.revisions.current(ctx, policy)
		return withAuthorization(ctx, &current), current.Policy, held, err
	}
	// A wrapper that hides the store from policyrev.Of comes here. An equal
	// policy added again before this lookup counts as the same one then.
	if reader, ok := p.storage.(currentPolicyReader); ok {
		current, held, err := reader.CurrentPolicy(policy)
		if err != nil || !held {
			return ctx, current, false, err
		}
		acting, err := lookedUp(ctx, &current)
		return withAuthorization(ctx, &acting), current, err == nil, err
	}
	// Nothing here can look the policy up. The store that removes the object
	// may be able to, so the call names the policy all the same.
	acting, err := lookedUp(ctx, policy)
	return withAuthorization(ctx, &acting), *policy, err == nil, err
}

// act carries out actions. The error it returns stops the pass.
func (p *pass) act(ctx context.Context, actions []action) error {
	for i := range actions {
		if _, err := p.step(ctx, &actions[i]); err != nil {
			return err
		}
	}
	return nil
}

// step carries out one action. gone reports that the object listed is no longer
// in the storage. The error it returns stops the pass.
func (p *pass) step(ctx context.Context, a *action) (gone bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if p.ended[a.policy.ID] {
		return false, nil
	}
	actCtx, policy, held, err := p.current(ctx, a.policy)
	if err != nil {
		return false, fmt.Errorf("lifecycle pass stopped, policy %q cannot be read again: %w", a.policy.ID, err)
	}
	if !held {
		p.ended[a.policy.ID] = true
		return false, nil
	}
	err = p.actOn(actCtx, a, &policy)
	switch {
	case err == nil:
		p.processed++
		return true, nil
	case errors.Is(err, ErrPolicyChanged):
		slog.WarnContext(ctx, "Lifecycle policy ended, its object stays",
			slog.String("policy_id", a.policy.ID), slog.String("error", err.Error()))
		p.ended[a.policy.ID] = true
		if policy.Action == "archive" && p.revisions.holder == nil && AuthorizedBy(actCtx).Revision == "" {
			p.unverified = append(p.unverified, a.policy.ID)
		}
	case errors.Is(err, ErrSetMarked):
		return false, err
	case errors.Is(err, ErrProtected):
		slog.WarnContext(ctx, "Object not removed, a keep-newest policy added since the pass began holds it",
			slog.String("policy_id", a.policy.ID), slog.String("key", a.key))
	case errors.Is(err, ErrPolicyUnread):
		return false, fmt.Errorf("lifecycle pass stopped, policy %q cannot be read again: %w", a.policy.ID, err)
	case errors.Is(err, errNoAction), errors.Is(err, common.ErrObjectChanged):
		// An object replaced since the listing is not acted on and is not
		// a failure.
	case errors.Is(err, common.ErrKeyNotFound):
		return true, nil
	case errors.Is(err, common.ErrUnavailable):
		return false, fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, a.key, err)
	case errors.Is(err, common.ErrNotSupported):
		warnNotApplied(ctx, a.policy.ID, err)
		p.ended[a.policy.ID] = true
		p.leftOut = append(p.leftOut, a.policy.ID)
	case ctx.Err() != nil:
		// The action was cut short, which is no failure of its object.
		return false, fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, a.key, ctx.Err())
	case p.opts.OnError != nil:
		p.opts.OnError(a.key, policy.Action, err)
	}
	return false, nil
}

// errNoAction is the answer for a policy whose action is neither a delete nor
// an archive. Nothing is done for it.
var errNoAction = errors.New("the lifecycle policy has no known action")

// actOn deletes or archives the object of a only if it is still the revision
// listed. On a storage without the conditional call it does nothing, since a
// replacement written between a check and a plain delete would be lost; the
// error wraps common.ErrNotSupported.
func (p *pass) actOn(ctx context.Context, a *action, policy *common.LifecyclePolicy) error {
	if err := common.ValidateKey(a.key); err != nil {
		return fmt.Errorf("invalid key: %w", err)
	}
	switch policy.Action {
	case "delete":
		deleter, ok := p.storage.(common.ConditionalDeleter)
		if !ok {
			return fmt.Errorf("%w: not deleted, the backend has no conditional delete", common.ErrNotSupported)
		}
		return deleter.DeleteIfUnmodified(ctx, a.key, a.seen.LastModified)
	case "archive":
		if policy.Destination == nil {
			return errNoArchiveDestination
		}
		archiver, ok := p.storage.(common.ConditionalArchiver)
		if !ok {
			return fmt.Errorf("%w: not archived, the backend has no conditional archive", common.ErrNotSupported)
		}
		return archiver.ArchiveIfUnmodified(ctx, a.key, a.seen.LastModified, policy.Destination)
	}
	return errNoAction
}

// errNoArchiveDestination is why an archive policy without a destination is not
// applied. A policy file does not keep the destination, so a policy read from
// one has none until it is added again.
var errNoArchiveDestination = fmt.Errorf("%w: the archive policy has no destination", common.ErrNotSupported)

// warnNotApplied logs that a pass does not apply the policy, or ends it.
func warnNotApplied(ctx context.Context, policyID string, reason error) {
	slog.WarnContext(ctx, "Lifecycle policy not applied, its objects stay",
		slog.String("policy_id", policyID),
		slog.String("error", reason.Error()))
}

// notApplied returns the error that names the policies the pass did not apply,
// and nil when there are none.
func (p *pass) notApplied() error {
	var reasons []string
	if len(p.leftOut) > 0 {
		reasons = append(reasons, fmt.Sprintf("backend %q cannot delete, or archive with a verified copy, only the revision listed, or an archive has no destination, so these lifecycle policies were not applied: %q",
			p.opts.Backend, p.leftOut))
	}
	if len(p.unverified) > 0 {
		reasons = append(reasons, fmt.Sprintf("backend %q no longer holds these archive policies with their destination, or cannot tell that it does, so it kept their objects: %q",
			p.opts.Backend, p.unverified))
	}
	if len(p.providerOnly) > 0 {
		reasons = append(reasons, fmt.Sprintf("only the storage provider of backend %q can apply these lifecycle rules, so the pass did not: %q",
			p.opts.Backend, p.providerOnly))
	}
	if len(reasons) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", common.ErrNotSupported, strings.Join(reasons, "; "))
}
