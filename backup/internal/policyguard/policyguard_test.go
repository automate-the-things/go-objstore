package policyguard

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// fixed is a Lister with a fixed answer.
type fixed struct {
	policies []Policy
	err      error
}

func (f fixed) Policies(ctx context.Context) ([]Policy, error) {
	if err := errors.Join(ctx.Err(), f.err); err != nil {
		return nil, &store.Error{Op: "list", Name: "lifecycle policies", Err: store.ErrBackend, Cause: err}
	}
	return f.policies, nil
}

func assertStoreError(t *testing.T, err, want error) {
	t.Helper()
	var e *store.Error
	if !errors.Is(err, want) || !errors.As(err, &e) || e.Op == "" {
		t.Fatalf("error %v is not a *store.Error matching %v", err, want)
	}
}

func TestCheckPrefix(t *testing.T) {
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
		{name: "repository given with two slashes", repo: "backup//", prefix: "backup/packs/", action: ActionDelete, want: true},
		{name: "repository given with two slashes, a longer name", repo: "backup//", prefix: "backup2", action: ActionDelete},
		{name: "repository at the root", repo: "", prefix: "logs/", action: ActionDelete, want: true},
		{name: "repository at the root, everything", repo: "", prefix: "", action: ActionDelete, want: true},
		{name: "repository at the root given as a slash", repo: "/", prefix: "logs/", action: ActionDelete, want: true},
		{name: "a longer name", repo: "backup", prefix: "backup2", action: ActionDelete},
		{name: "a longer name with a dash", repo: "backup", prefix: "backup-old", action: ActionDelete},
		{name: "a sibling", repo: "hosts/a", prefix: "hosts/b/", action: ActionDelete},
		{name: "elsewhere", repo: "backup", prefix: "logs/", action: ActionArchive},
		{name: "another action", repo: "backup", prefix: "backup/", action: "report"},
	}
	for _, tt := range tests {
		l := fixed{policies: []Policy{{ID: "p1", Prefix: tt.prefix, Action: tt.action}}}
		err := Check(context.Background(), l, tt.repo)
		if !tt.want {
			if err != nil {
				t.Errorf("%s: %v, want no conflict", tt.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v, want ErrConflict", tt.name, err)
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
func TestCheckUncleanRepository(t *testing.T) {
	t.Parallel()
	b := localWithPolicy(t, "hosts/a/")
	if err := b.Put("./hosts/a/config", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	keys, err := b.List("hosts/a/")
	if err != nil || !slices.Equal(keys, []string{"hosts/a/config"}) {
		t.Fatalf("listed %q, %v, want the cleaned name", keys, err)
	}
	unclean := []string{"./hosts/a", "hosts/./a", "hosts//a", "hosts//a//", "hosts/b/../a", "hosts/a/.", "/hosts/a", "."}
	for _, repo := range append([]string{"hosts/a", "hosts/a/", "hosts/a//", "", "/"}, unclean...) {
		if err := Check(context.Background(), localPolicies{b}, repo); !errors.Is(err, ErrConflict) {
			t.Errorf("%q: %v, want ErrConflict", repo, err)
		}
	}
	for _, repo := range unclean {
		if err := Check(context.Background(), fixed{}, repo); err != nil {
			t.Errorf("%q on a server with no policy: %v", repo, err)
		}
	}
}

// Other backends keep a name as it is written, so a policy can cover the
// written form of a repository and not its clean form.
func TestCheckLiteralRepository(t *testing.T) {
	t.Parallel()
	tests := []struct {
		repo, prefix string
		want         bool // in conflict
	}{
		{"hosts/./a", "hosts/./a/packs/", true},
		{"hosts/b/../a", "hosts/b/", true},
		{"/hosts/a", "/", true},
		{"hosts/./a", "hosts/b/", false},
		{"hosts/b/../a", "hosts/c/", false},
	}
	for _, tt := range tests {
		l := fixed{policies: []Policy{{ID: "p1", Prefix: tt.prefix, Action: ActionDelete}}}
		err := Check(context.Background(), l, tt.repo)
		if tt.want != errors.Is(err, ErrConflict) || !tt.want && err != nil {
			t.Errorf("repository %q, policy %q: %v, want a conflict: %t", tt.repo, tt.prefix, err, tt.want)
		}
	}
}

// A policy prefix is compared as written and in its clean form.
func TestCheckUncleanPolicy(t *testing.T) {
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
		err := Check(context.Background(), localPolicies{localWithPolicy(t, tt.prefix)}, "hosts/a")
		if tt.want && !errors.Is(err, ErrConflict) {
			t.Errorf("%q: %v, want ErrConflict", tt.prefix, err)
		}
		if !tt.want && err != nil {
			t.Errorf("%q: %v, want no conflict", tt.prefix, err)
		}
	}
}

func TestCheckNamesEach(t *testing.T) {
	t.Parallel()
	if err := Check(context.Background(), fixed{}, "backup"); err != nil {
		t.Fatalf("no policies: %v", err)
	}
	err := Check(context.Background(), fixed{policies: []Policy{
		{ID: "expire", Prefix: "backup/", Action: ActionDelete},
		{ID: "logs", Prefix: "logs/", Action: ActionDelete},
		{ID: "cold", Prefix: "", Action: ActionArchive},
	}}, "backup")
	assertStoreError(t, err, ErrConflict)
	const want = `store check policies backup/: store: lifecycle policy conflict: ` +
		`policy "expire" (action delete, prefix "backup/"), policy "cold" (action archive, prefix "")`
	if err.Error() != want {
		t.Errorf("message %q, want %q", err, want)
	}
}

func TestCheckListingFails(t *testing.T) {
	t.Parallel()
	denied := errors.New("permission denied")
	err := Check(context.Background(), fixed{err: denied}, "backup")
	if !errors.Is(err, denied) || !errors.Is(err, store.ErrBackend) || errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "lifecycle policies of the server could not be read") {
		t.Fatalf("a failed listing = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, l := range []Lister{fixed{}, NewSDKLister(&policyClient{})} {
		if err := Check(ctx, l, "backup"); !errors.Is(err, context.Canceled) {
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

func TestSDKLister(t *testing.T) {
	t.Parallel()
	c := &policyClient{policies: []*objstore.LifecyclePolicy{
		{ID: "expire", Prefix: "hosts/", Action: ActionDelete, RetentionSeconds: 60},
		nil,
		{ID: "cold", Action: ActionArchive},
	}}
	l := NewSDKLister(c)
	got, err := l.Policies(context.Background())
	want := []Policy{{ID: "expire", Prefix: "hosts/", Action: ActionDelete}, {ID: "cold", Action: ActionArchive}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("Policies = %v, %v, want %v", got, err, want)
	}
	// The server's filter takes an exact prefix, so every policy is asked for.
	if !slices.Equal(c.asked, []string{""}) {
		t.Errorf("asked the server for prefixes %q", c.asked)
	}
	c.err = errors.New("permission denied")
	_, err = l.Policies(context.Background())
	assertStoreError(t, err, store.ErrBackend)
	assertStoreError(t, err, c.err)
	c.err = objstore.ErrObjectNotFound
	_, err = l.Policies(context.Background())
	assertStoreError(t, err, store.ErrNotFound)
}

// slowServer answers a policy listing after a delay.
type slowServer struct {
	objstorepb.UnimplementedObjectStoreServer
	delay time.Duration
}

func (s slowServer) GetPolicies(ctx context.Context, _ *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(s.delay):
		return &objstorepb.GetPoliciesResponse{Success: true}, nil
	}
}

// slowLister returns a lister over gRPC, with its own timeout, on a server
// that answers after delay.
func slowLister(t *testing.T, delay, timeout time.Duration) *SDKLister {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	objstorepb.RegisterObjectStoreServer(gs, slowServer{delay: delay})
	go func() { _ = gs.Serve(l) }()
	t.Cleanup(gs.Stop)
	c, err := objstore.NewClient(&objstore.ClientConfig{Protocol: objstore.ProtocolGRPC, Address: l.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	s := NewSDKLister(c)
	if s.timeout != defaultTimeout {
		t.Errorf("a new lister has timeout %v", s.timeout)
	}
	s.timeout = timeout
	return s
}

func TestSDKListerTimeout(t *testing.T) {
	t.Parallel()
	const short, long = 100 * time.Millisecond, time.Minute

	// Without a deadline of the caller, the lister's own limit applies.
	assertStoreError(t, Check(context.Background(), slowLister(t, long, short), "backup"), store.ErrBackend)

	// A shorter limit of the caller wins.
	ctx, cancel := context.WithTimeout(context.Background(), short)
	defer cancel()
	assertStoreError(t, Check(ctx, slowLister(t, long, time.Hour), "backup"), store.ErrBackend)

	// So does a longer one.
	ctx, cancel = context.WithTimeout(context.Background(), long)
	defer cancel()
	if err := Check(ctx, slowLister(t, 5*short, short), "backup"); err != nil {
		t.Errorf("a longer limit of the caller = %v", err)
	}
}
