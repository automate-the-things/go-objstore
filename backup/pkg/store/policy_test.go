package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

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
		m := NewMemory()
		m.SetPolicies([]Policy{{ID: "p1", Prefix: tt.prefix, Action: tt.action}}, nil)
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

func TestCheckPoliciesNamesEach(t *testing.T) {
	t.Parallel()
	m := NewMemory()
	if err := CheckPolicies(context.Background(), m, "backup"); err != nil {
		t.Fatalf("no policies: %v", err)
	}
	m.SetPolicies([]Policy{
		{ID: "expire", Prefix: "backup/", Action: ActionDelete},
		{ID: "logs", Prefix: "logs/", Action: ActionDelete},
		{ID: "cold", Prefix: "", Action: ActionArchive},
	}, nil)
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
	m := NewMemory()
	m.SetPolicies(nil, denied)
	err := CheckPolicies(context.Background(), m, "backup")
	if !errors.Is(err, denied) || !errors.Is(err, ErrBackend) || errors.Is(err, ErrPolicyConflict) ||
		!strings.Contains(err.Error(), "lifecycle policies of the server could not be read") {
		t.Fatalf("a failed listing = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, _ := NewSDK(&policyClient{})
	for _, l := range []PolicyLister{NewMemory(), s} {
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
