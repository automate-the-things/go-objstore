package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/backup/pkg/prune"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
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
	// policyToken, if set, is the bearer token GetPolicies requires.
	policyToken string
	// tokenPolicies are the policies of the tenants that a bearer token names.
	// They stand in for policies when the call has such a token.
	tokenPolicies map[string][]*objstorepb.LifecyclePolicy
	// policyHang makes GetPolicies wait until the call is canceled.
	policyHang bool
	// getHang makes Get wait until the call is canceled.
	getHang bool
	// gets counts the calls of Get.
	gets int
}

func (s *grpcStore) GetPolicies(ctx context.Context, _ *objstorepb.GetPoliciesRequest) (*objstorepb.GetPoliciesResponse, error) {
	s.mu.Lock()
	hang := s.policyHang
	s.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.policyToken != "" && !slices.Contains(metadata.ValueFromIncomingContext(ctx, "authorization"), "Bearer "+s.policyToken) {
		return nil, status.Error(codes.PermissionDenied, "no right to read policies")
	}
	if s.policyErr != nil {
		return nil, s.policyErr
	}
	for _, auth := range metadata.ValueFromIncomingContext(ctx, "authorization") {
		if policies, ok := s.tokenPolicies[strings.TrimPrefix(auth, "Bearer ")]; ok {
			return &objstorepb.GetPoliciesResponse{Success: true, Policies: policies}, nil
		}
	}
	return &objstorepb.GetPoliciesResponse{Success: true, Policies: s.policies}, nil
}

// count returns how many objects the server holds.
func (s *grpcStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objs)
}

// damagePacks overwrites every stored pack.
func (s *grpcStore) damagePacks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.objs {
		if strings.Contains(name, "/packs/") {
			s.objs[name] = []byte("not a pack")
		}
	}
}

// expire removes every object whose name begins with prefix, as a lifecycle policy
// does, and returns how many it removed.
func (s *grpcStore) expire(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := len(s.objs)
	maps.DeleteFunc(s.objs, func(name string, _ []byte) bool { return strings.HasPrefix(name, prefix) })
	return before - len(s.objs)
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
	hang := s.getHang
	s.gets++
	s.mu.Unlock()
	if hang {
		<-stream.Context().Done()
		return status.FromContextError(stream.Context().Err()).Err()
	}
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

// TestVerifyServerPolicy verifies through the SDK: a policy that covers the
// repository, or policies that cannot be read, are a problem next to the result
// of the data check.
func TestVerifyServerPolicy(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	flags := []string{"--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass}
	runSDK(t, exitOK, append([]string{"init"}, flags...)...)
	runSDK(t, exitOK, append([]string{"backup", h.source(map[string]string{"a.txt": "alpha"})}, flags...)...)
	verify := append([]string{"verify"}, flags...)

	srv.setPolicies(nil,
		&objstorepb.LifecyclePolicy{Id: "logs", Prefix: "logs/", Action: "delete"},
		&objstorepb.LifecyclePolicy{Id: "archive-all", Action: "archive"})
	out, _ := runSDK(t, exitProblems, verify...)
	if !strings.Contains(out, `"archive-all"`) || strings.Contains(out, `"logs"`) || !strings.Contains(out, "1 problems found") {
		t.Errorf("verify does not report the one policy: %s", out)
	}
	srv.damagePacks()
	out, _ = runSDK(t, exitProblems, append(slices.Clone(verify), "--json")...)
	var rep verifyReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Problems) < 2 || !strings.Contains(rep.Problems[0].Object, `"archive-all"`) {
		t.Errorf("verify --json problems %+v, want the policy and the damaged pack", rep.Problems)
	}

	// The refused lookup hides neither the damage nor itself.
	srv.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
	out, _ = runSDK(t, exitProblems, append(slices.Clone(verify), "--json")...)
	rep = verifyReport{}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Problems) < 2 || rep.Problems[0].Op != "check server policies" || rep.Problems[1].Op == "check server policies" {
		t.Errorf("verify --json problems %+v, want the refused lookup and the damaged pack", rep.Problems)
	}
	out, _ = runSDK(t, exitProblems, verify...)
	if !strings.Contains(out, "problem: prune check server policies") || !strings.Contains(out, "problem: restore ") {
		t.Errorf("verify does not report the refused lookup and the damage: %s", out)
	}
}

// TestVerifyUnreadablePolicies verifies sound data as an identity that may not
// read the policies: the data is checked and counted, and the command fails.
func TestVerifyUnreadablePolicies(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	flags := []string{"--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass}
	runSDK(t, exitOK, append([]string{"init"}, flags...)...)
	runSDK(t, exitOK, append([]string{"backup", h.source(map[string]string{"a.txt": "alpha"})}, flags...)...)
	srv.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
	verify := append([]string{"verify"}, flags...)

	out, errOut := runSDK(t, exitFailure, verify...)
	if !strings.Contains(out, "checked 1 snapshots, 1 indexes, 1 packs") || !strings.Contains(out, "problem: prune check server policies") ||
		!strings.Contains(out, "1 problems found") || !strings.Contains(errOut, "check server policies") {
		t.Errorf("verify = %q, %q, want the counts and the refused lookup", out, errOut)
	}
	out, errOut = runSDK(t, exitFailure, append(verify, "--json")...)
	var rep verifyReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Snapshots != 1 || rep.Files != 1 || len(rep.Problems) != 1 || rep.Problems[0].Op != "check server policies" ||
		!strings.Contains(errOut, "check server policies") {
		t.Errorf("verify --json = %+v, %q, want the counts and the refused lookup", rep, errOut)
	}
}

// TestServerPolicyUnopened runs prune and verify through the SDK on a repository
// that lost its config or its keys. Both name the policy that covers it, or the
// refused lookup of the policies. Verify prints the error of the open too. Prune does
// not open the repository, and says what a policy can have removed.
func TestServerPolicyUnopened(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]string{"config": "hosts/a/config", "keys": "hosts/a/keys/"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, addr := newGRPCStore(t)
			h := newHarness(t)
			flags := []string{"--repo", "hosts/a", "--passphrase-file", h.pass}
			runSDK(t, exitOK, append([]string{"init", "--address", addr}, flags...)...)
			if srv.expire(lost) == 0 {
				t.Fatalf("no object under %s", lost)
			}
			before := srv.count()
			for _, args := range [][]string{
				append([]string{"prune", "--prune-address", addr, "--keep-last", "1"}, flags...),
				append([]string{"verify", "--address", addr}, flags...),
			} {
				srv.setPolicies(nil)
				_, unopened := runSDK(t, exitFailure, args...)
				unopened = strings.TrimSpace(unopened)

				srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-hosts", Prefix: "hosts/", Action: "delete"})
				_, covered := runSDK(t, exitFailure, args...)
				srv.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
				_, refused := runSDK(t, exitFailure, args...)
				if !strings.Contains(covered, `"expire-hosts"`) || !strings.Contains(refused, "check server policies") {
					t.Errorf("%s = %q and %q, want the policy and the refused lookup", args[0], covered, refused)
				}
				opens := args[0] == "verify"
				if strings.Contains(covered, unopened) != opens || strings.Contains(refused, unopened) != opens {
					t.Errorf("%s = %q and %q, want %q in both: %v", args[0], covered, refused, unopened, opens)
				}
				const removed = "can already have removed the config or the keys"
				if !opens && (!strings.Contains(covered, removed) || strings.Contains(refused, removed)) {
					t.Errorf("%s = %q and %q, want %q with the policy only", args[0], covered, refused, removed)
				}
			}
			if n := srv.count(); n != before {
				t.Errorf("%d objects after the failed runs, want %d", n, before)
			}
		})
	}
}

// TestVerifySnapshotRemovedByPolicy verifies a snapshot by the short form of its ID
// after a lifecycle policy removed its manifest. The error names the policy, or the
// refused lookup of the policies, next to the ID that is not found.
func TestVerifySnapshotRemovedByPolicy(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	flags := []string{"--address", addr, "--repo", "hosts/a", "--passphrase-file", h.pass}
	runSDK(t, exitOK, append([]string{"init"}, flags...)...)
	runSDK(t, exitOK, append([]string{"backup", h.source(map[string]string{"a.txt": "alpha"})}, flags...)...)
	out, _ := runSDK(t, exitOK, append([]string{"snapshots"}, flags...)...)
	id := strings.Fields(out)[6]
	if srv.expire("hosts/a/snapshots/") != 1 {
		t.Fatal("the repository does not have one snapshot")
	}
	verify := append([]string{"verify", id}, flags...)

	srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-snapshots", Prefix: "hosts/a/snapshots/", Action: "delete"})
	if _, errOut := runSDK(t, exitFailure, verify...); !strings.Contains(errOut, `"expire-snapshots"`) || !strings.Contains(errOut, errNoSnapshot.Error()) {
		t.Errorf("verify = %q, want the policy and the ID that is not found", errOut)
	}
	srv.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
	if _, errOut := runSDK(t, exitFailure, verify...); !strings.Contains(errOut, "check server policies") || !strings.Contains(errOut, errNoSnapshot.Error()) {
		t.Errorf("verify = %q, want the refused lookup and the ID that is not found", errOut)
	}
}

// TestPruneEndsAtPolicyTimeout prunes on a server that answers neither the policy
// check nor a read, over gRPC and REST and as the service does. The run ends when the
// check has timed out, and does not open the repository.
func TestPruneEndsAtPolicyTimeout(t *testing.T) {
	t.Parallel()
	srv, grpcAddr := newGRPCStore(t)
	srv.policyHang, srv.getHang = true, true
	web := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(web.Close)
	h := newHarness(t)
	command := func(protocol, addr string) func(context.Context) error {
		return func(ctx context.Context) error {
			var stdout, stderr bytes.Buffer
			e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
			if code := runWith(ctx, e, []string{"prune", "--prune-protocol", protocol, "--prune-address", addr, "--prune-timeout", "200ms",
				"--keep-last", "1", "--repo", "hosts/a", "--passphrase-file", h.pass}); code != exitFailure {
				return fmt.Errorf("exit code %d", code)
			}
			return errors.New(stderr.String())
		}
	}
	cfg, err := loadConfig(h.file("hang.json", fmt.Sprintf(`{"connection": {"address": %q}, "repo": "hosts/a",
  "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"},
  "prune": {"connection": {"address": %q, "timeout": "200ms"}, "keep_last": 1}}`, grpcAddr, h.pass, h.source(nil), grpcAddr), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(context.Context) error{
		"grpc": command("grpc", grpcAddr),
		"rest": command("rest", web.Listener.Addr().String()),
		"service": func(ctx context.Context) error {
			e := &env{stdin: strings.NewReader(""), open: openSDK}
			return e.pruneOnce(ctx, cfg, slog.New(slog.DiscardHandler))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The test's own limit ends a run that waits for ever.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := run(ctx)
			if ctx.Err() != nil {
				t.Fatalf("prune did not end at its policy timeout: %v", err)
			}
			if err == nil || !strings.Contains(err.Error(), "check server policies") || strings.Contains(err.Error(), "prune open") {
				t.Errorf("prune = %v, want only the failed policy check", err)
			}
		})
	}
}

// TestPruneEndsAtPolicyError prunes, as the command and as the service do, on a server
// that answers the policy check and no read. A policy that covers the repository or a
// refused lookup ends the run before it reads an object.
func TestPruneEndsAtPolicyError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err      error
		policies []*objstorepb.LifecyclePolicy
		want     string
	}{
		"covered": {nil, []*objstorepb.LifecyclePolicy{{Id: "expire-hosts", Prefix: "hosts/", Action: "delete"}}, `"expire-hosts"`},
		"refused": {status.Error(codes.PermissionDenied, "no right to read policies"), nil, "no right to read policies"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, addr := newGRPCStore(t)
			srv.getHang = true
			srv.setPolicies(tc.err, tc.policies...)
			h := newHarness(t)
			cfg, err := loadConfig(h.file("hang.json", fmt.Sprintf(`{"connection": {"address": %q}, "repo": "hosts/a",
  "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"},
  "prune": {"connection": {"address": %q}, "keep_last": 1}}`, addr, h.pass, h.source(nil), addr), 0o600))
			if err != nil {
				t.Fatal(err)
			}
			// The test's own limit ends a run that waits for ever.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			var stdout, stderr bytes.Buffer
			e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
			code := runWith(ctx, e, []string{"prune", "--prune-address", addr, "--keep-last", "1", "--repo", "hosts/a", "--passphrase-file", h.pass})
			if code != exitFailure || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("prune = %d, %q, want %s", code, stderr.String(), tc.want)
			}
			if err := e.pruneOnce(ctx, cfg, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("prune of the service = %v, want %s", err, tc.want)
			}
			if ctx.Err() != nil {
				t.Error("prune did not end at its policy error")
			}
			srv.mu.Lock()
			defer srv.mu.Unlock()
			if srv.gets != 0 {
				t.Errorf("%d reads of an object, want none", srv.gets)
			}
		})
	}
}

// TestServicePruneUnopened runs the prune of the service on a repository that lost
// its config. The error names the policy that covers it, and there is no open.
func TestServicePruneUnopened(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	cfg, err := loadConfig(h.file("service.json", fmt.Sprintf(`{"connection": {"address": %q}, "repo": "hosts/a",
  "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"},
  "prune": {"connection": {"address": %q}, "keep_last": 1}}`, addr, h.pass, h.source(nil), addr), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	srv.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-hosts", Prefix: "hosts/", Action: "delete"})
	e := &env{stdin: strings.NewReader(""), open: openSDK}
	err = e.pruneOnce(t.Context(), cfg, slog.New(slog.DiscardHandler))
	if !errors.Is(err, prune.ErrServerPolicy) || errors.Is(err, repo.ErrNoRepository) || !strings.Contains(err.Error(), `"expire-hosts"`) {
		t.Errorf("prune = %v, want the policy and no failed open", err)
	}
}

// TestServiceCheckServerPolicy checks a service configuration through the SDK.
// The check covers the server that takes the backups also when the prune identity
// connects to another one.
func TestServiceCheckServerPolicy(t *testing.T) {
	t.Parallel()
	own, ownAddr := newGRPCStore(t)
	pruner, prunerAddr := newGRPCStore(t)
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	config := func(name, extra string) []string {
		return []string{"service", "--check", "--config", h.file(name, fmt.Sprintf(`{"connection": {"address": %q},
  "repo": "hosts/a", "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"}%s}`, ownAddr, h.pass, src, extra), 0o600)}
	}
	alone := config("alone.json", "")
	pruned := config("pruned.json", fmt.Sprintf(`, "prune": {"connection": {"address": %q}, "keep_last": 1}`, prunerAddr))

	runSDK(t, exitOK, alone...)
	own.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-hosts", Prefix: "hosts/a/packs/", Action: "delete"})
	if out, errOut := runSDK(t, exitFailure, alone...); !strings.Contains(errOut, `"expire-hosts"`) || strings.Contains(out, "is valid") {
		t.Errorf("--check = %q, %q, want the policy named", out, errOut)
	}
	own.setPolicies(status.Error(codes.PermissionDenied, "no right to read policies"))
	if _, errOut := runSDK(t, exitFailure, alone...); !strings.Contains(errOut, "check server policies") {
		t.Errorf("--check with unreadable policies: %s", errOut)
	}
	if out, errOut := runSDK(t, exitFailure, pruned...); !strings.Contains(errOut, " connection: prune check server policies") || strings.Contains(out, "is valid") {
		t.Errorf("--check with unreadable policies on the backup server = %q, %q", out, errOut)
	}
	own.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-hosts", Prefix: "hosts/a/packs/", Action: "delete"})
	if out, errOut := runSDK(t, exitFailure, pruned...); !strings.Contains(errOut, `"expire-hosts"`) || strings.Contains(out, "is valid") {
		t.Errorf("--check with a policy on the backup server = %q, %q, want the policy named", out, errOut)
	}
	pruner.setPolicies(nil, &objstorepb.LifecyclePolicy{Id: "expire-all", Action: "delete"})
	if _, errOut := runSDK(t, exitFailure, pruned...); !strings.Contains(errOut, `"expire-hosts"`) || !strings.Contains(errOut, `"expire-all"`) {
		t.Errorf("--check with a policy on both servers: %s", errOut)
	}
	own.setPolicies(nil)
	if _, errOut := runSDK(t, exitFailure, pruned...); !strings.Contains(errOut, `prune.connection: prune check server policies "expire-all"`) {
		t.Errorf("--check with a policy on the prune server: %s", errOut)
	}
	pruner.setPolicies(nil)
	runSDK(t, exitOK, pruned...)
	if n := own.count() + pruner.count(); n != 0 {
		t.Errorf("--check wrote %d objects", n)
	}
}

// TestServiceCheckPolicyRight checks a service configuration whose identities
// connect to one address, where a token is needed to read policies. The backup
// identity needs that right as well as the prune identity.
func TestServiceCheckPolicyRight(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	srv.policyToken = "reader"
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	token := h.file("reader.token", "reader", 0o600)
	config := func(name, backupToken, pruneToken, pruneTenant string) []string {
		return []string{"service", "--check", "--config", h.file(name, fmt.Sprintf(`{"connection": {"address": %q, "token_file": %q},
  "repo": "hosts/a", "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"},
  "prune": {"connection": {"address": %q, "token_file": %q, "tenant": %q}, "keep_last": 1}}`,
			addr, backupToken, h.pass, src, addr, pruneToken, pruneTenant), 0o600)}
	}
	runSDK(t, exitOK, config("same.json", token, token, "")...)
	runSDK(t, exitOK, config("tenant.json", token, token, "other")...)
	for _, tenant := range []string{"", "other"} {
		if _, errOut := runSDK(t, exitFailure, config("backup"+tenant+".json", "", token, tenant)...); !strings.Contains(errOut, " connection: prune check server policies") {
			t.Errorf("--check with prune tenant %q and no right for the backup identity: %s", tenant, errOut)
		}
	}
	if _, errOut := runSDK(t, exitFailure, config("prune.json", token, "", "")...); !strings.Contains(errOut, " prune.connection: prune check server policies") {
		t.Errorf("--check with no right for the prune identity: %s", errOut)
	}
}

// TestServiceCheckTokenTenants checks a service configuration whose identities
// connect to one address without a tenant setting, on a server that takes the
// tenant from the token. A policy of either tenant fails the check.
func TestServiceCheckTokenTenants(t *testing.T) {
	t.Parallel()
	covering := []*objstorepb.LifecyclePolicy{{Id: "expire-hosts", Prefix: "hosts/", Action: "delete"}}
	for name, tc := range map[string]struct {
		policies map[string][]*objstorepb.LifecyclePolicy
		code     int
		want     string
	}{
		"backup tenant": {map[string][]*objstorepb.LifecyclePolicy{"writer": covering, "pruner": nil}, exitFailure, ` connection: prune check server policies "expire-hosts"`},
		"prune tenant":  {map[string][]*objstorepb.LifecyclePolicy{"writer": nil, "pruner": covering}, exitFailure, ` prune.connection: prune check server policies "expire-hosts"`},
		"no policy":     {map[string][]*objstorepb.LifecyclePolicy{"writer": nil, "pruner": nil}, exitOK, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, addr := newGRPCStore(t)
			srv.tokenPolicies = tc.policies
			h := newHarness(t)
			config := h.file("service.json", fmt.Sprintf(`{"connection": {"address": %q, "token_file": %q},
  "repo": "hosts/a", "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"},
  "prune": {"connection": {"address": %q, "token_file": %q}, "keep_last": 1}}`,
				addr, h.file("backup.token", "writer", 0o600), h.pass, h.source(nil),
				addr, h.file("prune.token", "pruner", 0o600)), 0o600)
			if _, errOut := runSDK(t, tc.code, "service", "--check", "--config", config); !strings.Contains(errOut, tc.want) {
				t.Errorf("--check = %q, want %q", errOut, tc.want)
			}
		})
	}
}

// TestSameIdentity changes one connection setting at a time. Only the timeout
// leaves two connections the same identity.
func TestSameIdentity(t *testing.T) {
	t.Parallel()
	base := connFlags{
		prefix: "connection.", protocol: "grpc", address: "a:1", tls: true, caFile: "/ca", certFile: "/cert",
		keyFile: "/key", tokenFile: "/token", tenant: "t1", timeout: time.Second,
	}
	for name, tc := range map[string]struct {
		change func(*connFlags)
		want   bool
	}{
		"prefix":     {func(c *connFlags) { c.prefix = "prune.connection." }, true},
		"timeout":    {func(c *connFlags) { c.timeout = time.Minute }, true},
		"protocol":   {func(c *connFlags) { c.protocol = "rest" }, false},
		"address":    {func(c *connFlags) { c.address = "b:1" }, false},
		"tls":        {func(c *connFlags) { c.tls = false }, false},
		"ca file":    {func(c *connFlags) { c.caFile = "/ca2" }, false},
		"cert file":  {func(c *connFlags) { c.certFile = "/cert2" }, false},
		"key file":   {func(c *connFlags) { c.keyFile = "/key2" }, false},
		"token file": {func(c *connFlags) { c.tokenFile = "" }, false},
		"tenant":     {func(c *connFlags) { c.tenant = "" }, false},
	} {
		other := base
		tc.change(&other)
		if got := other.sameIdentity(&base); got != tc.want {
			t.Errorf("sameIdentity with another %s = %v, want %v", name, got, tc.want)
		}
	}
}

// TestPolicyTimeout runs the commands that read the policies against a server that
// accepts the call and never answers it. Each ends at its request timeout.
func TestPolicyTimeout(t *testing.T) {
	t.Parallel()
	srv, addr := newGRPCStore(t)
	h := newHarness(t)
	src := h.source(map[string]string{"a.txt": "alpha"})
	repo := []string{"--repo", "hosts/a", "--passphrase-file", h.pass}
	runSDK(t, exitOK, append([]string{"init", "--address", addr}, repo...)...)
	runSDK(t, exitOK, append([]string{"backup", "--address", addr, src}, repo...)...)
	before := srv.count()
	srv.mu.Lock()
	srv.policyHang = true
	srv.mu.Unlock()
	config := h.file("hang.json", fmt.Sprintf(`{"connection": {"address": %q, "timeout": "200ms"},
  "repo": "hosts/a", "passphrase_file": %q, "sources": [%q], "schedule": {"every": "1h"}}`, addr, h.pass, src), 0o600)
	for name, args := range map[string][]string{
		"service --check": {"service", "--check", "--config", config},
		"prune":           append([]string{"prune", "--prune-address", addr, "--prune-timeout", "200ms", "--keep-last", "1"}, repo...),
		"verify":          append([]string{"verify", "--address", addr, "--timeout", "200ms"}, repo...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The test's own limit ends a command that waits for ever.
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var stdout, stderr bytes.Buffer
			e := &env{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, open: openSDK}
			code := runWith(ctx, e, args)
			if err := ctx.Err(); err != nil {
				t.Fatalf("%s did not end at its request timeout: %v", name, err)
			}
			if code != exitFailure || !strings.Contains(stderr.String(), "check server policies") {
				t.Errorf("%s = %d, %q, want the failed policy check", name, code, stderr.String())
			}
		})
	}
	t.Cleanup(func() {
		if n := srv.count(); n != before {
			t.Errorf("%d objects after the stopped runs, want %d", n, before)
		}
	})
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
