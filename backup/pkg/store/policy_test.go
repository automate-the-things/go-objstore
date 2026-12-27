package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// policyMemory is a Memory that plays a server with lifecycle policies.
type policyMemory struct {
	*Memory
	policies []Policy
	err      error
}

func (m policyMemory) Policies(ctx context.Context) ([]Policy, error) {
	if err := errors.Join(ctx.Err(), m.err); err != nil {
		return nil, newError("list", "lifecycle policies", ErrBackend, err)
	}
	return m.policies, nil
}

func TestCheckPoliciesPrefix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		repo   string
		prefix string
		action string
		want   bool // in conflict
	}{
		{name: "the repository's directory", repo: "backup", prefix: "backup/", action: ActionDelete, want: true},
		{name: "the repository without a slash", repo: "backup", prefix: "backup", action: ActionDelete, want: true},
		{name: "archive", repo: "backup", prefix: "backup/", action: ActionArchive, want: true},
		{name: "everything", repo: "backup", prefix: "", action: ActionDelete, want: true},
		{name: "a start of the name", repo: "backup", prefix: "back", action: ActionDelete, want: true},
		{name: "a parent directory", repo: "hosts/a", prefix: "hosts/", action: ActionDelete, want: true},
		{name: "the packs only", repo: "backup", prefix: "backup/packs/", action: ActionDelete, want: true},
		{name: "part of a pack name", repo: "backup", prefix: "backup/packs/0", action: ActionArchive, want: true},
		{name: "repository given with a slash", repo: "backup/", prefix: "backup", action: ActionDelete, want: true},
		{name: "repository at the root", repo: "", prefix: "logs/", action: ActionDelete, want: true},
		{name: "repository at the root, everything", repo: "", prefix: "", action: ActionDelete, want: true},
		{name: "a longer name", repo: "backup", prefix: "backup2", action: ActionDelete},
		{name: "a longer name with a dash", repo: "backup", prefix: "backup-old", action: ActionDelete},
		{name: "a sibling", repo: "hosts/a", prefix: "hosts/b/", action: ActionDelete},
		{name: "elsewhere", repo: "backup", prefix: "logs/", action: ActionArchive},
		{name: "another action", repo: "backup", prefix: "backup/", action: "report"},
	}
	for _, tt := range tests {
		m := policyMemory{Memory: NewMemory(), policies: []Policy{{ID: "p1", Prefix: tt.prefix, Action: tt.action}}}
		err := CheckPolicies(context.Background(), m, tt.repo)
		if !tt.want {
			if err != nil {
				t.Errorf("%s: %v, want no conflict", tt.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrPolicyConflict) {
			t.Errorf("%s: %v, want ErrPolicyConflict", tt.name, err)
		}
	}
}

// localPolicies lists the policies of a local backend.
type localPolicies struct{ common.LifecycleManager }

func (l localPolicies) Policies(context.Context) ([]Policy, error) {
	listed, err := l.GetPolicies()
	if err != nil {
		return nil, err
	}
	out := make([]Policy, 0, len(listed))
	for _, p := range listed {
		out = append(out, Policy{ID: p.ID, Prefix: p.Prefix, Action: p.Action})
	}
	return out, nil
}

// localWithPolicy returns a local backend with one delete policy on prefix.
func localWithPolicy(t *testing.T, prefix string) common.Storage {
	t.Helper()
	b := local.New()
	if err := b.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if err := b.AddPolicy(common.LifecyclePolicy{ID: "p1", Prefix: prefix, Retention: time.Hour, Action: ActionDelete}); err != nil {
		t.Fatal(err)
	}
	return b
}

// The local backend cleans a name, so a repository at "./hosts/a" is stored
// below "hosts/a/", where the policy deletes it.
func TestCheckPoliciesRefusesUncleanRepository(t *testing.T) {
	t.Parallel()
	b := localWithPolicy(t, "hosts/a/")
	if err := b.Put("./hosts/a/config", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	keys, err := b.List("hosts/a/")
	if err != nil || !slices.Equal(keys, []string{"hosts/a/config"}) {
		t.Fatalf("listed %q, %v, want the cleaned name", keys, err)
	}
	tests := []struct{ repo, clean string }{
		{"./hosts/a", "hosts/a"},
		{"hosts/./a", "hosts/a"},
		{"hosts//a", "hosts/a"},
		{"hosts/b/../a", "hosts/a"},
		{"/hosts/a", "hosts/a"},
		{"hosts/a//", "hosts/a/"},
		{".", ""},
		{"/", ""},
	}
	for _, tt := range tests {
		err := CheckPolicies(context.Background(), localPolicies{b}, tt.repo)
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("%q: %v, want ErrInvalidName", tt.repo, err)
			continue
		}
		if !errors.Is(err, errPrefixNotClean) {
			t.Errorf("%q: %v, want errPrefixNotClean", tt.repo, err)
		}
		if want := fmt.Sprintf("the repository prefix is not in its clean form, use %q", tt.clean); !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want it to name the clean form: %s", tt.repo, err, want)
		}
	}
	for _, repo := range []string{"hosts/a", "hosts/a/", ""} {
		if err := CheckPolicies(context.Background(), localPolicies{b}, repo); !errors.Is(err, ErrPolicyConflict) {
			t.Errorf("%q: %v, want ErrPolicyConflict", repo, err)
		}
	}
}

// A policy prefix is compared as written and in its clean form.
func TestCheckPoliciesUncleanPolicy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		prefix string
		want   bool // in conflict
	}{
		{"./hosts/a/", true},
		{"hosts//a", true},
		{"/hosts/", true},
		{"hosts/b/../a/", true},
		{"hosts/.", true},
		{"./hosts/b/", false},
		{"/logs//", false},
	}
	for _, tt := range tests {
		err := CheckPolicies(context.Background(), localPolicies{localWithPolicy(t, tt.prefix)}, "hosts/a")
		if tt.want && !errors.Is(err, ErrPolicyConflict) {
			t.Errorf("%q: %v, want ErrPolicyConflict", tt.prefix, err)
		}
		if !tt.want && err != nil {
			t.Errorf("%q: %v, want no conflict", tt.prefix, err)
		}
	}
}

func TestCheckPoliciesNamesEach(t *testing.T) {
	t.Parallel()
	m := policyMemory{Memory: NewMemory()}
	if err := CheckPolicies(context.Background(), m, "backup"); err != nil {
		t.Fatalf("no policies: %v", err)
	}
	m.policies = []Policy{
		{ID: "expire", Prefix: "backup/", Action: ActionDelete},
		{ID: "logs", Prefix: "logs/", Action: ActionDelete},
		{ID: "cold", Prefix: "", Action: ActionArchive},
	}
	err := CheckPolicies(context.Background(), m, "backup")
	assertStoreError(t, err, ErrPolicyConflict)
	for _, want := range []string{
		`policy "expire" (action delete, prefix "backup/")`,
		`policy "cold" (action archive, prefix "")`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not name %s", err, want)
		}
	}
	if strings.Contains(err.Error(), `"logs"`) {
		t.Errorf("%q names a policy that is not in conflict", err)
	}
}

func TestCheckPoliciesListingFails(t *testing.T) {
	t.Parallel()
	denied := errors.New("permission denied")
	m := policyMemory{Memory: NewMemory(), err: denied}
	err := CheckPolicies(context.Background(), m, "backup")
	if !errors.Is(err, denied) || !errors.Is(err, ErrBackend) || errors.Is(err, ErrPolicyConflict) ||
		!strings.Contains(err.Error(), "lifecycle policies of the server could not be read") {
		t.Fatalf("a failed listing = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, _ := NewSDK(&policyClient{})
	for _, l := range []PolicyLister{policyMemory{Memory: NewMemory()}, s} {
		if err := CheckPolicies(ctx, l, "backup"); !errors.Is(err, context.Canceled) {
			t.Errorf("%T with a done context = %v", l, err)
		}
	}
}

// policyClient answers GetPolicies and records the prefix it was asked for.
type policyClient struct {
	objstore.Client
	policies []*objstore.LifecyclePolicy
	err      error
	asked    []string
}

func (c *policyClient) GetPolicies(_ context.Context, prefix string) ([]*objstore.LifecyclePolicy, error) {
	c.asked = append(c.asked, prefix)
	return c.policies, c.err
}

func TestSDKPolicies(t *testing.T) {
	t.Parallel()
	c := &policyClient{policies: []*objstore.LifecyclePolicy{
		{ID: "expire", Prefix: "hosts/", Action: ActionDelete, RetentionSeconds: 60},
		nil,
		{ID: "cold", Action: ActionArchive},
	}}
	s, err := NewSDK(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Policies(context.Background())
	want := []Policy{{ID: "expire", Prefix: "hosts/", Action: ActionDelete}, {ID: "cold", Action: ActionArchive}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Policies = %v, %v, want %v", got, err, want)
	}
	// The server's filter takes an exact prefix, so every policy is asked for.
	if !slices.Equal(c.asked, []string{""}) {
		t.Errorf("asked the server for prefixes %q", c.asked)
	}
	c.err = errors.New("permission denied")
	_, err = s.Policies(context.Background())
	assertStoreError(t, err, ErrBackend)
	assertStoreError(t, err, c.err)
}
