package main

import (
	"bytes"
	"context"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

// grpcStore is an in-memory objstore gRPC server. Get sends an object whole,
// in one message, as a server is free to.
type grpcStore struct {
	objstorepb.UnimplementedObjectStoreServer

	mu      sync.Mutex
	objs    map[string][]byte
	largest int

	policies  []*objstorepb.LifecyclePolicy
	policyErr error
}

func (s *grpcStore) GetPolicies(context.Context, *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policyErr != nil {
		return nil, s.policyErr
	}
	return &objstorepb.GetPoliciesResponse{Success: true, Policies: s.policies}, nil
}

// count returns how many objects the server holds.
func (s *grpcStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objs)
}

// setPolicies sets what GetPolicies answers.
func (s *grpcStore) setPolicies(err error, policies ...*objstorepb.LifecyclePolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policies, s.policyErr = policies, err
}

func (s *grpcStore) Put(_ context.Context, req *objstorepb.PutRequest) (*objstorepb.PutResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objs[req.GetKey()] = slices.Clone(req.GetData())
	s.largest = max(s.largest, len(req.GetData()))
	return &objstorepb.PutResponse{Success: true}, nil
}

func (s *grpcStore) Get(req *objstorepb.GetRequest, stream objstorepb.ObjectStore_GetServer) error {
	s.mu.Lock()
	data, ok := s.objs[req.GetKey()]
	s.mu.Unlock()
	if !ok {
		return status.Error(codes.NotFound, "object not found")
	}
	return stream.Send(&objstorepb.GetResponse{Data: data, IsLast: true})
}

func (s *grpcStore) Delete(_ context.Context, req *objstorepb.DeleteRequest) (*objstorepb.DeleteResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objs[req.GetKey()]; !ok {
		return nil, status.Error(codes.NotFound, "object not found")
	}
	delete(s.objs, req.GetKey())
	return &objstorepb.DeleteResponse{Success: true}, nil
}

func (s *grpcStore) List(_ context.Context, req *objstorepb.ListRequest) (*objstorepb.ListResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	resp := &objstorepb.ListResponse{}
	for key := range s.objs {
		if strings.HasPrefix(key, req.GetPrefix()) {
			resp.Objects = append(resp.Objects, &objstorepb.ObjectInfo{Key: key})
		}
	}
	return resp, nil
}

func (s *grpcStore) Exists(_ context.Context, req *objstorepb.ExistsRequest) (*objstorepb.ExistsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.objs[req.GetKey()]
	return &objstorepb.ExistsResponse{Exists: ok}, nil
}

// newGRPCStore starts an empty grpcStore and returns it and its address.
func newGRPCStore(t *testing.T) (*grpcStore, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &grpcStore{objs: map[string][]byte{}}
	gs := grpc.NewServer(grpc.MaxRecvMsgSize(64<<20), grpc.MaxSendMsgSize(64<<20))
	objstorepb.RegisterObjectStoreServer(gs, srv)
	go func() { _ = gs.Serve(l) }()
	t.Cleanup(gs.Stop)
	return srv, l.Addr().String()
}

// runSDK runs the command through the SDK, fails unless it exits with want, and
// returns its output and its error output.
func runSDK(t *testing.T, want int, args ...string) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
	if code := runWith(context.Background(), e, args); code != want {
		t.Fatalf("%s = %d, want %d\nstdout: %s\nstderr: %s", args[0], code, want, stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String()
}

// TestPruneServerPolicy prunes through the SDK against a server whose lifecycle
// policy covers the repository, and one whose policies cannot be read.
func TestPruneServerPolicy(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	repo := []string{"--repo", "hosts/a", "--passphrase-file", h.pass}
	runSDK(t, exitOK, append([]string{"init", "--address", addr}, repo...)...)
	runSDK(t, exitOK, append([]string{"backup", "--address", addr, h.source(map[string]string{"a.txt": "alpha"})}, repo...)...)
	before := srv.count()
	prune := append([]string{"prune", "--prune-address", addr, "--keep-last", "1"}, repo...)

	srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-hosts", Prefix: "hosts/", Action: "delete"})
	for _, args := range [][]string{prune, append(slices.Clone(prune), "--dry-run")} {
		if _, errOut := runSDK(t, exitFailure, args...); !strings.Contains(errOut, `"expire-hosts"`) {
			t.Errorf("prune does not name the policy: %s", errOut)
		}
	}
	srv.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
	if _, errOut := runSDK(t, exitFailure, prune...); !strings.Contains(errOut, "check server policies") {
		t.Errorf("prune with unreadable policies: %s", errOut)
	}
	if n := srv.count(); n != before {
		t.Errorf("%d objects after the refused runs, want %d", n, before)
	}
	srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "logs", Prefix: "logs/", Action: "delete"})
	runSDK(t, exitOK, prune...)
}

// TestGRPCLargePacks backs up, restores and verifies through a gRPC server a
// repository whose pack is larger than gRPC's default 4 MiB message limit.
func TestGRPCLargePacks(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	run := func(want int, args ...string) string {
		t.Helper()
		out, _ := runSDK(t, want, append(args, "--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass)...)
		return out
	}

	data := make([]byte, 12<<20)
	rng := rand.NewChaCha8([32]byte{1})
	_, _ = rng.Read(data)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "big"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	run(exitOK, "init")
	run(exitOK, "backup", src)
	if srv.largest <= 4<<20 {
		t.Fatalf("largest object %d bytes, not above gRPC's default limit", srv.largest)
	}
	id := strings.Fields(run(exitOK, "snapshots"))[6]
	target := filepath.Join(t.TempDir(), "out")
	run(exitOK, "restore", id, target)
	if got, err := os.ReadFile(filepath.Join(target, "big")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("restored %d bytes, %v", len(got), err)
	}
	if out := run(exitOK, "verify"); !strings.Contains(out, "no problems found") {
		t.Errorf("verify: %q", out)
	}
}
