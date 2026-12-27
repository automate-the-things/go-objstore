package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

	policies    []*objstorepb.LifecyclePolicy
	policiesErr error

	// stuckDir is a prefix whose listing says there is more to come, with
	// stuckToken as the token of every page.
	stuckDir, stuckToken string

	// silentDir is a prefix whose objects the server never sends.
	silentDir string
}

// GetPolicies filters by exact prefix, as the server does.
func (s *grpcStore) GetPolicies(_ context.Context, req *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policiesErr != nil {
		return nil, s.policiesErr
	}
	resp := &objstorepb.GetPoliciesResponse{Success: true}
	for _, p := range s.policies {
		if req.GetPrefix() == "" || req.GetPrefix() == p.GetPrefix() {
			resp.Policies = append(resp.Policies, p)
		}
	}
	return resp, nil
}

func (s *grpcStore) setPolicies(err error, policies ...*objstorepb.LifecyclePolicy) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policies, s.policiesErr = policies, err
}

func (s *grpcStore) names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.objs))
}

// serveGRPC starts a server over an empty store and returns its address.
func serveGRPC(t *testing.T) (*grpcStore, string) {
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

func (s *grpcStore) Put(_ context.Context, req *objstorepb.PutRequest) (*objstorepb.PutResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objs[req.GetKey()] = slices.Clone(req.GetData())
	s.largest = max(s.largest, len(req.GetData()))
	return &objstorepb.PutResponse{Success: true}, nil
}

func (s *grpcStore) Get(req *objstorepb.GetRequest, stream objstorepb.ObjectStore_GetServer) error {
	if s.silentDir != "" && strings.HasPrefix(req.GetKey(), s.silentDir) {
		<-stream.Context().Done()
		return stream.Context().Err()
	}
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
	if s.stuckDir != "" && req.GetPrefix() == s.stuckDir {
		resp.Truncated, resp.NextToken = true, s.stuckToken
	}
	return resp, nil
}

func (s *grpcStore) Exists(_ context.Context, req *objstorepb.ExistsRequest) (*objstorepb.ExistsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.objs[req.GetKey()]
	return &objstorepb.ExistsResponse{Exists: ok}, nil
}

// TestGRPCLargePacks backs up, restores and verifies through a gRPC server a
// repository whose pack is larger than gRPC's default 4 MiB message limit.
func TestGRPCLargePacks(t *testing.T) {
	t.Parallel()
	srv, addr := serveGRPC(t)
	h := newHarness(t)
	run := func(want int, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
		args = append(args, "--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass)
		if code := runWith(context.Background(), e, args); code != want {
			t.Fatalf("%s = %d, want %d\nstderr: %s", args[0], code, want, stderr.String())
		}
		return stdout.String()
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

// TestGRPCPolicies runs the guarded commands against a gRPC server with
// lifecycle policies.
func TestGRPCPolicies(t *testing.T) {
	t.Parallel()
	srv, addr := serveGRPC(t)
	h := newHarness(t)
	run := func(args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
		return runWith(context.Background(), e, args), stderr.String()
	}
	repo := []string{"--repo", "hosts/a", "--passphrase-file", h.pass}
	src := h.source(map[string]string{"a.txt": "alpha"})
	for _, args := range [][]string{{"init"}, {"backup", src}, {"backup", src}} {
		if code, errOut := run(append(append(args, "--address", addr), repo...)...); code != exitOK {
			t.Fatalf("%s = %d: %s", args[0], code, errOut)
		}
	}
	cfg := h.file("service.json", fmt.Sprintf(`{
  "connection": {"address": %[1]q}, "repo": "hosts/a", "passphrase_file": %[2]q, "sources": [%[3]q],
  "schedule": {"every": "1h"}, "prune": {"connection": {"address": %[1]q}, "keep_last": 1}
}`, addr, h.pass, src), 0o600)
	commands := [][]string{
		append([]string{"verify", "--address", addr}, repo...),
		append([]string{"prune", "--prune-address", addr, "--keep-last", "1", "--dry-run"}, repo...),
		{"service", "--config", cfg, "--check"},
		append([]string{"prune", "--prune-address", addr, "--keep-last", "1"}, repo...),
	}
	tests := []struct {
		name   string
		err    error
		policy *objstorepb.LifecyclePolicy
		want   string // in standard error; empty if the commands succeed
	}{
		{name: "delete", policy: &objstorepb.LifecyclePolicy{Id: "expire", Prefix: "hosts/a/", Action: "delete"}, want: `policy "expire" (action delete`},
		{name: "archive on a parent", policy: &objstorepb.LifecyclePolicy{Id: "cold", Prefix: "hosts/", Action: "archive"}, want: `policy "cold" (action archive`},
		{name: "denied", err: status.Error(codes.PermissionDenied, "insufficient permissions"), want: "policies of the server could not be read"},
		{name: "elsewhere", policy: &objstorepb.LifecyclePolicy{Id: "logs", Prefix: "hosts/ab", Action: "delete"}},
	}
	before := srv.names()
	for _, tt := range tests {
		var policies []*objstorepb.LifecyclePolicy
		if tt.policy != nil {
			policies = append(policies, tt.policy)
		}
		srv.setPolicies(tt.err, policies...)
		for _, args := range commands {
			code, errOut := run(args...)
			if tt.want == "" {
				if code != exitOK {
					t.Errorf("%s: %s = %d: %s", tt.name, args[0], code, errOut)
				}
				continue
			}
			if code != exitFailure || !strings.Contains(errOut, tt.want) {
				t.Errorf("%s: %s = %d, stderr %q, want %q", tt.name, args[0], code, errOut, tt.want)
			}
			if after := srv.names(); !slices.Equal(after, before) {
				t.Fatalf("%s: %s changed the objects from %v to %v", tt.name, args[0], before, after)
			}
		}
	}
	if after := srv.names(); slices.Equal(after, before) {
		t.Error("the allowed prune removed nothing, so the refused ones prove nothing")
	}
}

// TestGRPCUncleanRepository runs the guarded commands on a repository whose
// prefix a server could store under another name. This server keeps it as it
// is written, so the commands must read it there.
func TestGRPCUncleanRepository(t *testing.T) {
	t.Parallel()
	srv, addr := serveGRPC(t)
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	cfg := h.file("service.json", fmt.Sprintf(`{
  "connection": {"address": %q}, "repo": "hosts/./a", "passphrase_file": %q, "sources": [%q],
  "schedule": {"every": "1h"}
}`, addr, h.pass, src), 0o600)
	repo := []string{"--repo", "hosts/./a", "--passphrase-file", h.pass}
	run := func(want int, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
		if code := runWith(context.Background(), e, args); code != want {
			t.Errorf("%s = %d, want %d: %s", args[0], code, want, stderr.String())
		}
		return stderr.String()
	}
	guarded := func(want int) string {
		t.Helper()
		return run(want, "service", "--config", cfg, "--check") +
			run(want, append([]string{"verify", "--address", addr}, repo...)...) +
			run(want, append([]string{"prune", "--prune-address", addr, "--keep-last", "1"}, repo...)...)
	}
	run(exitOK, append([]string{"init", "--address", addr}, repo...)...)
	run(exitOK, append([]string{"backup", "--address", addr, src}, repo...)...)
	guarded(exitOK)
	for _, name := range srv.names() {
		if !strings.HasPrefix(name, "hosts/./a/") {
			t.Errorf("object %q is not under the prefix as it is written", name)
		}
	}
	srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire", Prefix: "hosts/a/", Action: "delete"})
	if out := guarded(exitFailure); strings.Count(out, `policy "expire" (action delete`) != 3 {
		t.Errorf("want three commands to name the policy: %s", out)
	}
}

// TestGRPCVerifyStuckListing has a server that cannot finish listing the
// snapshots: the scheduled verify must fail, and not report the part it saw.
func TestGRPCVerifyStuckListing(t *testing.T) {
	t.Parallel()
	for name, token := range map[string]string{"empty token": "", "repeated token": "again"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, addr := serveGRPC(t)
			srv.stuckDir, srv.stuckToken = "hosts/a/snapshots/", token
			h := newHarness(t)
			src := h.source(map[string]string{"a.txt": "alpha"})
			cfg := h.file("service.json", fmt.Sprintf(`{
  "connection": {"address": %q}, "repo": "hosts/a", "passphrase_file": %q, "sources": [%q],
  "schedule": {"every": "1h"}, "verify": {"schedule": {"every": "1h"}}, "log_format": "json"
}`, addr, h.pass, src), 0o600)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stdout bytes.Buffer
			var logs logBuffer
			e := &env{
				stdin: strings.NewReader(""), stdout: &stdout, stderr: &logs, open: openSDK,
				clock: &stepClock{now: time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)},
				ran: func() {
					if log := logs.String(); strings.Contains(log, `"msg":"verify f`) {
						cancel()
					}
				},
			}
			if code := runWith(ctx, e, []string{"init", "--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass}); code != exitOK {
				t.Fatalf("init = %d: %s", code, logs.String())
			}
			if code := runWith(ctx, e, []string{"service", "--config", cfg}); code != exitOK {
				t.Fatalf("service = %d: %s", code, logs.String())
			}
			if logs.count("verify failed") != 1 || logs.count("verify finished") != 0 ||
				!strings.Contains(logs.String(), "the listing could not go on") {
				t.Errorf("want one failed verify and no finished one:\n%s", logs.String())
			}
		})
	}
}

// TestGRPCVerifyStalledRead has a server that never answers the read of a
// pack: the scheduled verify must fail after the connection's timeout and let
// the backup that waits for it run.
func TestGRPCVerifyStalledRead(t *testing.T) {
	t.Parallel()
	srv, addr := serveGRPC(t)
	srv.silentDir = "hosts/a/packs/"
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	cfg := h.file("service.json", fmt.Sprintf(`{
  "connection": {"address": %q, "timeout": "1s"}, "repo": "hosts/a", "passphrase_file": %q, "sources": [%q],
  "schedule": {"every": "1h"}, "verify": {"schedule": {"every": "1h"}}, "log_format": "json"
}`, addr, h.pass, src), 0o600)
	// The deadline ends the service if the verify never lets go.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stdout bytes.Buffer
	var logs logBuffer
	released := func() bool {
		_, after, failed := strings.Cut(logs.String(), `"msg":"verify failed"`)
		return failed && strings.Contains(after, `"msg":"run finished"`)
	}
	e := &env{
		stdin: strings.NewReader(""), stdout: &stdout, stderr: &logs, open: openSDK,
		clock: &stepClock{now: time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)},
		ran: func() {
			if released() {
				cancel()
			}
		},
	}
	if code := runWith(ctx, e, []string{"init", "--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass}); code != exitOK {
		t.Fatalf("init = %d: %s", code, logs.String())
	}
	code := runWith(ctx, e, []string{"service", "--config", cfg})
	if !released() {
		t.Fatalf("service = %d, want a failed verify and then a finished backup:\n%s", code, logs.String())
	}
	if code != exitOK {
		t.Errorf("service = %d: %s", code, logs.String())
	}
}
