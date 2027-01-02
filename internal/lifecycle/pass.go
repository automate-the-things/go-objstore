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

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ErrListingStalled is returned by Apply when a storage reports a truncated
// listing page but gives no new continuation token.
var ErrListingStalled = errors.New("listing did not advance")

// actionArchive is the action of a policy that archives its objects.
const actionArchive = "archive"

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
	return a.ID == b.ID && a.Prefix == b.Prefix && a.Retention == b.Retention && a.Action == b.Action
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
// A policy that was removed or changed since the pass began acts no more, also
// when that happens during its action: a storage that can tell the revision of a
// policy (the local backend) then keeps the object, also when an equal policy
// was added again. An archive policy acts only when storage and the store that
// holds the policy give it the same destination. A policy without a positive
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
	if len(policies) > 0 {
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
		case policy.Action == "delete" && !deletes, policy.Action == actionArchive && !archives:
			p.leftOut = append(p.leftOut, policy.ID)
		case policy.Action == actionArchive && policy.Destination == nil:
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
		if err := p.act(ctx, due); err != nil {
			return err
		}
		if !page.Truncated {
			// An action can succeed, or leave its object, although ctx
			// ended meanwhile, and no later look at ctx follows the last.
			return ctx.Err()
		}
		tokens[page.NextToken] = true
		opts = &common.ListOptions{MaxResults: p.opts.PageSize, ContinueFrom: page.NextToken}
	}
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
)

// authorizationKey is the context key of an authorization.
type authorizationKey struct{}

// authorization is the policy a pass acts for, and the storage that gave it.
type authorization struct {
	policy  *Held
	storage common.Storage
}

// authorize returns a context that names the policy the conditional delete or
// archive called with it is for. The two interfaces have no parameter for it,
// and a wrapper of a storage passes a context on unchanged.
func (p *pass) authorize(ctx context.Context, policy *Held) context.Context {
	return context.WithValue(ctx, authorizationKey{}, &authorization{policy: policy, storage: p.storage})
}

// AuthorizedBy returns the policy, at the revision the pass read, that a
// conditional delete or archive called with ctx is for. It is nil for a call
// that no pass made.
func AuthorizedBy(ctx context.Context) *Held {
	authorized, ok := ctx.Value(authorizationKey{}).(*authorization)
	if !ok {
		return nil
	}
	return authorized.policy
}

// StillGiven asks the storage of the pass that made ctx for its policies again,
// and returns ErrPolicyChanged when the one the pass acts for is not among them,
// or an error that wraps ErrPolicyUnread when there is no answer. That storage
// may be a wrapper of store that keeps policies of its own, or gives only some
// of those store holds, so what store holds does not tell it. store calls this
// right before it removes an object, and must hold no lock that GetPolicies
// takes. The answer is nil for a pass over store itself and for a call that no
// pass made.
func StillGiven(ctx context.Context, store common.Storage) error {
	authorized, ok := ctx.Value(authorizationKey{}).(*authorization)
	if !ok || authorized.storage == store {
		return nil
	}
	ctx, cancel := context.WithTimeoutCause(ctx, policyReadWait, errPolicyReadBusy)
	defer cancel()
	policies, _, err := readUntilDone(ctx, authorized.storage, func() ([]common.LifecyclePolicy, []string, error) {
		policies, err := authorized.storage.GetPolicies()
		return policies, nil, err
	})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPolicyUnread, err)
	}
	for i := range policies {
		if SameRule(&policies[i], &authorized.policy.Policy) && !providerrule.Marked(&policies[i]) {
			return nil
		}
	}
	return ErrPolicyChanged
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

// errOtherDestination is why an archive policy is not applied that the storage
// gives with one destination and the holder of the policy with another.
var errOtherDestination = fmt.Errorf("%w: the destination of the archive policy is not known to be the one its store holds", common.ErrNotSupported)

// agreed returns errOtherDestination when current, the holder's copy of policy,
// is not known to archive to the destination policy names. A wrapper of the
// holder may have given policy another one.
func agreed(policy, current *common.LifecyclePolicy) error {
	if policy.Action != actionArchive || sameValue(reflect.ValueOf(policy.Destination), reflect.ValueOf(current.Destination)) {
		return nil
	}
	return errOtherDestination
}

// sameValue reports whether a and b are known to be one value. Where Go has no
// comparison, two slices or maps are the same when they share their memory, and
// two functions never are. What a pointer leads to is not looked at.
func sameValue(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Type() != b.Type() {
		return false
	}
	if a.Comparable() && b.Comparable() {
		return a.Equal(b)
	}
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameValue(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Array:
		for i := range a.Len() {
			if !sameValue(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Interface:
		return sameValue(a.Elem(), b.Elem())
	case reflect.Slice:
		return a.UnsafePointer() == b.UnsafePointer() && a.Len() == b.Len()
	case reflect.Map:
		return a.UnsafePointer() == b.UnsafePointer()
	default:
		return false
	}
}

// current looks the policy of a pass up again, and returns the context to act
// for it in. A policy removed or changed since the pass began is not held. For
// one still held, the error is errOtherDestination when the copy found does not
// agree with policy on the destination.
func (p *pass) current(ctx context.Context, policy *common.LifecyclePolicy) (_ context.Context, _ common.LifecyclePolicy, held bool, err error) {
	if p.revisions.holder != nil {
		current, held, err := p.revisions.current(ctx, policy)
		if err == nil && held {
			err = agreed(policy, &current.Policy)
		}
		return p.authorize(ctx, &current), current.Policy, held, err
	}
	// A wrapper that hides the store from policyrev.Of comes here. An equal
	// policy added again before this lookup counts as the same one then.
	if reader, ok := p.storage.(currentPolicyReader); ok {
		current, held, err := reader.CurrentPolicy(policy)
		if err != nil || !held {
			return ctx, current, false, err
		}
		if err := agreed(policy, &current); err != nil {
			return ctx, current, true, err
		}
		acting, err := lookedUp(ctx, &current)
		return p.authorize(ctx, &acting), current, err == nil, err
	}
	// Nothing here can look the policy up. The store that removes the object
	// may be able to, so the call names the policy all the same.
	acting, err := lookedUp(ctx, policy)
	return p.authorize(ctx, &acting), *policy, err == nil, err
}

// act carries out actions. The error it returns stops the pass.
func (p *pass) act(ctx context.Context, actions []action) error {
	for i := range actions {
		a := &actions[i]
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.ended[a.policy.ID] {
			continue
		}
		actCtx, policy, held, err := p.current(ctx, a.policy)
		if errors.Is(err, errOtherDestination) {
			warnNotApplied(ctx, a.policy.ID, err)
			p.ended[a.policy.ID] = true
			p.unverified = append(p.unverified, a.policy.ID)
			continue
		}
		if err != nil {
			return fmt.Errorf("lifecycle pass stopped, policy %q cannot be read again: %w", a.policy.ID, err)
		}
		if !held {
			p.ended[a.policy.ID] = true
			continue
		}
		err = p.actOn(actCtx, a, &policy)
		switch {
		case err == nil:
			p.processed++
		case errors.Is(err, ErrPolicyChanged):
			slog.WarnContext(ctx, "Lifecycle policy ended, its object stays",
				slog.String("policy_id", a.policy.ID), slog.String("error", err.Error()))
			p.ended[a.policy.ID] = true
			if policy.Action == actionArchive && p.revisions.holder == nil && AuthorizedBy(actCtx).Revision == "" {
				p.unverified = append(p.unverified, a.policy.ID)
			}
		case errors.Is(err, ErrPolicyUnread):
			return fmt.Errorf("lifecycle pass stopped, policy %q cannot be read again: %w", a.policy.ID, err)
		case errors.Is(err, errNoAction), errors.Is(err, common.ErrObjectChanged), errors.Is(err, common.ErrKeyNotFound):
			// An object replaced or removed since the listing is not acted
			// on and is not a failure.
		case errors.Is(err, common.ErrUnavailable):
			return fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, a.key, err)
		case errors.Is(err, common.ErrNotSupported):
			warnNotApplied(ctx, a.policy.ID, err)
			p.ended[a.policy.ID] = true
			p.leftOut = append(p.leftOut, a.policy.ID)
		case ctx.Err() != nil:
			// The action was cut short, which is no failure of its object.
			return fmt.Errorf("lifecycle pass stopped at %s of %q: %w", policy.Action, a.key, ctx.Err())
		case p.opts.OnError != nil:
			p.opts.OnError(a.key, policy.Action, err)
		}
	}
	return nil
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
	case actionArchive:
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
