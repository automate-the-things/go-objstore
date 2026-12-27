package store

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

// silentServer takes a policy listing and never answers it.
type silentServer struct {
	objstorepb.UnimplementedObjectStoreServer
}

func (silentServer) GetPolicies(ctx context.Context, _ *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSDKPoliciesTimeout(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	objstorepb.RegisterObjectStoreServer(gs, silentServer{})
	go func() { _ = gs.Serve(l) }()
	t.Cleanup(gs.Stop)
	c, err := objstore.NewClient(&objstore.ClientConfig{Protocol: objstore.ProtocolGRPC, Address: l.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	const short, limit = 100 * time.Millisecond, 10 * time.Second
	list := func(what string, ctx context.Context, own time.Duration) {
		t.Helper()
		s, err := NewSDK(c)
		if err != nil {
			t.Fatal(err)
		}
		if s.policyTimeout != defaultPolicyTimeout {
			t.Errorf("a new SDK lists policies with timeout %v", s.policyTimeout)
		}
		s.policyTimeout = own
		began := time.Now()
		err = CheckPolicies(ctx, s, "backup")
		assertStoreError(t, err, ErrBackend)
		if took := time.Since(began); took > limit {
			t.Errorf("%s: the listing ended after %v", what, took)
		}
	}

	// The cancel only ends the test if the listing sets no deadline.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer time.AfterFunc(limit+time.Second, cancel).Stop()
	list("no deadline", ctx, short)

	ctx, cancel = context.WithTimeout(context.Background(), short)
	defer cancel()
	list("the caller's deadline", ctx, time.Hour)
}

// pagedClient answers each List with the next of its pages.
type pagedClient struct {
	objstore.Client
	pages []*objstore.ListResult
}

func (c *pagedClient) List(context.Context, *objstore.ListOptions) (*objstore.ListResult, error) {
	if len(c.pages) == 0 {
		return nil, errors.New("asked for a page after the last")
	}
	page := c.pages[0]
	c.pages = c.pages[1:]
	return page, nil
}

func TestSDKListStuck(t *testing.T) {
	t.Parallel()
	page := func(key, token string) *objstore.ListResult {
		return &objstore.ListResult{Objects: []*objstore.ObjectInfo{{Key: key}}, Truncated: true, NextToken: token}
	}
	for name, pages := range map[string][]*objstore.ListResult{
		"an empty token":             {page("p/a", "")},
		"an empty token on page two": {page("p/a", "1"), page("p/b", "")},
		"a repeated token":           {page("p/a", "1"), page("p/b", "1")},
		"a token from earlier":       {page("p/a", "1"), page("p/b", "2"), page("p/c", "1")},
	} {
		s, err := NewSDK(&pagedClient{pages: pages})
		if err != nil {
			t.Fatal(err)
		}
		names, err := s.List(context.Background(), "p/")
		if names != nil || !errors.Is(err, ErrBackend) || !errors.Is(err, errListStuck) {
			t.Errorf("%s: List = %q, %v, want errListStuck", name, names, err)
		}
	}
}
