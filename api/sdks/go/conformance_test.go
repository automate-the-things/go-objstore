//go:build conformance

// Cross-protocol conformance suite: launches one objstore-server process with
// all five transports enabled against a temp-dir local backend, then drives
// the unified Go SDK through an operation matrix asserting that every
// transport observes identical state — including byte-for-byte round trips of
// binary payloads written via one transport and read via every other.
//
// TestConformanceUpgrade serves the data directories that earlier releases
// wrote with the same server and transports.
//
// Run with: make conformance-test
// (or: go test -tags conformance -run TestConformance -v ./...)
package objstore

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// upgradeDir holds one data directory for each release, named by its tag without
// the leading v. The file <directory>.commit beside it names the tag and the
// commit whose server wrote the data.
const upgradeDir = "api/surface/upgrade"

var upgradeFrom = flag.String("upgrade-from", "",
	"write the data directory of this release tag, or of the one release tag on this commit, "+
		"with its own server, and do not test it")

var errNoReleaseTag = errors.New("the revision is not a release tag and does not have exactly one")

// conformanceEnv holds the shared server process and per-protocol clients.
type conformanceEnv struct {
	clients map[string]Client
}

// freePort reserves an ephemeral TCP port and returns it. The listener is
// closed before returning, so a small race window exists; acceptable for
// tests on a single host.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// conformanceRoot returns the repository root.
func conformanceRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return root
}

// buildServer builds cmd/objstore-server from the source tree at root.
func buildServer(t *testing.T, root string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "objstore-server")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/objstore-server")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build objstore-server: %v\n%s", err, out)
	}
	return binPath
}

// startConformanceServer launches the server binPath on storageDir with every
// transport enabled, returning a ready-to-use client per protocol.
func startConformanceServer(t *testing.T, binPath, storageDir string) *conformanceEnv {
	t.Helper()

	restPort := freePort(t)
	grpcPort := freePort(t)
	quicPort := freePort(t)
	mcpPort := freePort(t)
	unixSock := filepath.Join(t.TempDir(), "objstore.sock")

	server := exec.Command(binPath,
		"--backend", "local",
		"--path", storageDir,
		"--grpc", "--grpc-addr", fmt.Sprintf("127.0.0.1:%d", grpcPort),
		"--rest", "--rest-port", fmt.Sprintf("%d", restPort),
		"--quic", "--quic-addr", fmt.Sprintf("127.0.0.1:%d", quicPort), "--quic-self-signed",
		"--mcp", "--mcp-mode", "http", "--mcp-addr", fmt.Sprintf("127.0.0.1:%d", mcpPort),
		"--unix", "--unix-socket", unixSock,
	)
	server.Stdout = os.Stderr
	server.Stderr = os.Stderr
	if err := server.Start(); err != nil {
		t.Fatalf("start objstore-server: %v", err)
	}
	t.Cleanup(func() {
		_ = server.Process.Kill()
		_, _ = server.Process.Wait()
	})

	// Wait for readiness: REST /health plus the unix socket file.
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", restPort)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("server did not become ready within 30s")
		}
		resp, err := http.Get(healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if _, err := os.Stat(unixSock); err == nil {
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	configs := map[string]*ClientConfig{
		"rest": {Protocol: ProtocolREST, Address: fmt.Sprintf("127.0.0.1:%d", restPort)},
		"grpc": {Protocol: ProtocolGRPC, Address: fmt.Sprintf("127.0.0.1:%d", grpcPort)},
		"quic": {Protocol: ProtocolQUIC, Address: fmt.Sprintf("127.0.0.1:%d", quicPort), UseTLS: true, InsecureSkipVerify: true},
		"mcp":  {Protocol: ProtocolMCP, Address: fmt.Sprintf("127.0.0.1:%d", mcpPort)},
		"unix": {Protocol: ProtocolUnix, Address: unixSock},
	}

	env := &conformanceEnv{clients: make(map[string]Client, len(configs))}
	for name, cfg := range configs {
		client, err := NewClient(cfg)
		if err != nil {
			t.Fatalf("NewClient(%s): %v", name, err)
		}
		t.Cleanup(func() { _ = client.Close() })
		env.clients[name] = client
	}

	return env
}

// protocolNames returns a stable iteration order.
func (e *conformanceEnv) protocolNames() []string {
	return []string{"rest", "grpc", "quic", "mcp", "unix"}
}

// TestConformance is the cross-protocol drift guard.
func TestConformance(t *testing.T) {
	env := startConformanceServer(t, buildServer(t, conformanceRoot(t)), t.TempDir())
	ctx := context.Background()

	payloads := map[string][]byte{
		"empty":   {},
		"text":    []byte("hello conformance"),
		"binary":  {0x00, 0x01, 0xff, 0xfe, 0x80, 0x00, 0x7f},
		"unicode": []byte("héllo wörld — ✓ 日本語"),
		"large":   bytes.Repeat([]byte{0xAB, 0x00, 0xCD}, 350_000), // ~1 MiB with NULs
	}

	t.Run("round_trip_matrix", func(t *testing.T) {
		// Write each payload via every transport, then read it back via every
		// transport — byte-for-byte. This is the guard against encoding drift
		// (the class of bug where one SDK base64s and another does not).
		for _, writer := range env.protocolNames() {
			for payloadName, payload := range payloads {
				if writer == "unix" || writer == "mcp" {
					if payloadName == "empty" {
						// The JSON-RPC transports reject empty payloads at the
						// client validation layer; skip.
						continue
					}
				}
				key := fmt.Sprintf("conformance/%s/%s", writer, payloadName)
				if _, err := env.clients[writer].Put(ctx, key, payload, nil); err != nil {
					t.Errorf("put via %s (%s): %v", writer, payloadName, err)
					continue
				}
				for _, reader := range env.protocolNames() {
					got, err := env.clients[reader].Get(ctx, key)
					if err != nil {
						t.Errorf("get via %s of %s-written %s: %v", reader, writer, payloadName, err)
						continue
					}
					if !bytes.Equal(got.Data, payload) {
						t.Errorf("byte mismatch: wrote via %s, read via %s (%s): got %d bytes, want %d",
							writer, reader, payloadName, len(got.Data), len(payload))
					}
				}
			}
		}
	})

	t.Run("keys_with_slashes", func(t *testing.T) {
		key := "conformance/nested/deeply/key.txt"
		payload := []byte("nested key payload")
		if _, err := env.clients["rest"].Put(ctx, key, payload, nil); err != nil {
			t.Fatalf("put: %v", err)
		}
		for _, reader := range env.protocolNames() {
			got, err := env.clients[reader].Get(ctx, key)
			if err != nil {
				t.Errorf("get via %s: %v", reader, err)
				continue
			}
			if !bytes.Equal(got.Data, payload) {
				t.Errorf("byte mismatch via %s", reader)
			}
		}
	})

	t.Run("exists_and_delete_visibility", func(t *testing.T) {
		key := "conformance/visibility/obj"
		if _, err := env.clients["grpc"].Put(ctx, key, []byte("x"), nil); err != nil {
			t.Fatalf("put: %v", err)
		}
		for _, p := range env.protocolNames() {
			ok, err := env.clients[p].Exists(ctx, key)
			if err != nil || !ok {
				t.Errorf("exists via %s: ok=%v err=%v", p, ok, err)
			}
		}
		if err := env.clients["unix"].Delete(ctx, key); err != nil {
			t.Fatalf("delete via unix: %v", err)
		}
		for _, p := range env.protocolNames() {
			ok, err := env.clients[p].Exists(ctx, key)
			if err != nil {
				t.Errorf("exists via %s after delete: %v", p, err)
				continue
			}
			if ok {
				t.Errorf("object still visible via %s after delete", p)
			}
		}
	})

	t.Run("list_visibility", func(t *testing.T) {
		prefix := "conformance/list/"
		for i := 0; i < 3; i++ {
			key := fmt.Sprintf("%sitem-%d", prefix, i)
			if _, err := env.clients["quic"].Put(ctx, key, []byte("v"), nil); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
		}
		for _, p := range env.protocolNames() {
			res, err := env.clients[p].List(ctx, &ListOptions{Prefix: prefix})
			if err != nil {
				t.Errorf("list via %s: %v", p, err)
				continue
			}
			if len(res.Objects) != 3 {
				t.Errorf("list via %s: %d objects, want 3", p, len(res.Objects))
			}
		}
	})

	t.Run("get_missing_key_is_not_found", func(t *testing.T) {
		// Error-shape parity: a missing key must surface as a not-found error
		// (not a generic internal error) on every transport.
		for _, p := range env.protocolNames() {
			_, err := env.clients[p].Get(ctx, "conformance/definitely-missing")
			if err == nil {
				t.Errorf("get via %s: expected error for missing key", p)
				continue
			}
			msg := strings.ToLower(err.Error())
			if !strings.Contains(msg, "not found") && !strings.Contains(msg, "notfound") {
				t.Errorf("get via %s: error %q does not indicate not-found", p, err)
			}
		}
	})

	t.Run("replication_policy_parity", func(t *testing.T) {
		// Add a policy via one transport, observe it via the others, remove it
		// via yet another — the policy_id-vs-id class of drift guard.
		policy := &ReplicationPolicy{
			ID:                   "conf-policy-1",
			SourceBackend:        "memory",
			SourcePrefix:         "conformance/",
			DestinationBackend:   "memory",
			CheckIntervalSeconds: 60,
			Enabled:              true,
		}
		if err := env.clients["rest"].AddReplicationPolicy(ctx, policy); err != nil {
			t.Fatalf("add policy via rest: %v", err)
		}

		for _, p := range env.protocolNames() {
			policies, err := env.clients[p].GetReplicationPolicies(ctx)
			if err != nil {
				t.Errorf("get policies via %s: %v", p, err)
				continue
			}
			found := false
			for _, got := range policies {
				if got.ID == policy.ID {
					found = true
				}
			}
			if !found {
				t.Errorf("policy %s not visible via %s", policy.ID, p)
			}
		}

		if err := env.clients["grpc"].RemoveReplicationPolicy(ctx, policy.ID); err != nil {
			t.Errorf("remove policy via grpc: %v", err)
		}
	})

	t.Run("health_parity", func(t *testing.T) {
		for _, p := range env.protocolNames() {
			status, err := env.clients[p].Health(ctx)
			if err != nil {
				t.Errorf("health via %s: %v", p, err)
				continue
			}
			if status == nil {
				t.Errorf("health via %s: nil status", p)
			}
		}
	})
}

// upgradeObject is one object of an upgrade data directory.
type upgradeObject struct {
	key    string
	writer string
	data   []byte
	meta   *Metadata
}

// upgradeObjects returns the objects every upgrade data directory holds. A
// committed directory cannot change, so neither can this list.
func upgradeObjects() []upgradeObject {
	meta := func(contentType string) *Metadata {
		return &Metadata{ContentType: contentType, Custom: map[string]string{"owner": "upgrade-test"}}
	}
	objects := []upgradeObject{
		{"upgrade/empty", "rest", []byte{}, meta("application/octet-stream")},
		{"upgrade/nested/deeply/object.txt", "grpc", []byte("héllo wörld"), meta("text/plain")},
	}
	for _, p := range (&conformanceEnv{}).protocolNames() {
		data := append([]byte(p), 0x00, 0x01, 0xff, 0xfe, 0x80, '\n', '\r')
		objects = append(objects, upgradeObject{"upgrade/by/" + p, p, data, meta("application/x-upgrade")})
	}
	return objects
}

func upgradeReplicationPolicy() *ReplicationPolicy {
	return &ReplicationPolicy{
		ID: "upgrade-replication", SourceBackend: "memory", SourcePrefix: "upgrade/",
		DestinationBackend: "memory", CheckIntervalSeconds: 86400, Enabled: true,
	}
}

// TestConformanceUpgrade starts the current server on a copy of the data
// directory each earlier release wrote. Every transport must read, list,
// change and delete what is in it.
func TestConformanceUpgrade(t *testing.T) {
	root := conformanceRoot(t)
	if *upgradeFrom != "" {
		writeUpgradeData(t, root, *upgradeFrom)
		return
	}
	releases, err := filepath.Glob(filepath.Join(root, upgradeDir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	releases = slices.DeleteFunc(releases, func(path string) bool {
		return strings.HasSuffix(path, ".commit")
	})
	if len(releases) == 0 {
		// Before the freeze only. From then on TestUpgradeData in
		// internal/surface fails when the previous release has none.
		t.Skipf("NOT TESTED: no release has a data directory in %s", upgradeDir)
	}
	binPath := buildServer(t, root)
	for _, release := range releases {
		t.Run(filepath.Base(release), func(t *testing.T) {
			if _, err := os.Stat(release + ".commit"); err != nil {
				t.Errorf("the commit that wrote the data is not recorded: %v", err)
			}
			storageDir := t.TempDir()
			if err := os.CopyFS(storageDir, os.DirFS(release)); err != nil {
				t.Fatal(err)
			}
			testUpgrade(t, startConformanceServer(t, binPath, storageDir))
		})
	}
}

func testUpgrade(t *testing.T, env *conformanceEnv) {
	t.Helper()
	ctx := context.Background()
	objects := upgradeObjects()
	var keys []string
	for _, o := range objects {
		keys = append(keys, o.key)
	}
	slices.Sort(keys)

	for _, p := range env.protocolNames() {
		client := env.clients[p]
		for _, o := range objects {
			checkUpgradeObject(t, p, client, o)
		}
		res, err := client.List(ctx, &ListOptions{Prefix: "upgrade/"})
		if err != nil {
			t.Errorf("list via %s: %v", p, err)
			continue
		}
		var listed []string
		for _, o := range res.Objects {
			listed = append(listed, o.Key)
		}
		slices.Sort(listed)
		if !slices.Equal(listed, keys) {
			t.Errorf("list via %s: %q, want %q", p, listed, keys)
		}
		want := upgradeReplicationPolicy()
		policy, err := client.GetReplicationPolicy(ctx, want.ID)
		if err != nil {
			t.Errorf("replication policy via %s: %v", p, err)
			continue
		}
		if p == "unix" { // Its client returns neither field, on new data too.
			want.SourceBackend, want.CheckIntervalSeconds = policy.SourceBackend, policy.CheckIntervalSeconds
		}
		if policy.SourceBackend != want.SourceBackend || policy.SourcePrefix != want.SourcePrefix ||
			policy.DestinationBackend != want.DestinationBackend ||
			policy.CheckIntervalSeconds != want.CheckIntervalSeconds || policy.Enabled != want.Enabled {
			t.Errorf("replication policy via %s: %+v, want %+v", p, policy, want)
		}
	}

	// Each transport replaces an object of the earlier release, and the next
	// transport reads the new one and deletes it.
	names := env.protocolNames()
	for i, p := range names {
		next := names[(i+1)%len(names)]
		o := upgradeObject{
			key: "upgrade/by/" + p, data: []byte("replaced via " + p),
			meta: &Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "current"}},
		}
		if _, err := env.clients[p].Put(ctx, o.key, o.data, o.meta); err != nil {
			t.Errorf("replace %s via %s: %v", o.key, p, err)
			continue
		}
		checkUpgradeObject(t, next, env.clients[next], o)
		if err := env.clients[next].Delete(ctx, o.key); err != nil {
			t.Errorf("delete %s via %s: %v", o.key, next, err)
		}
		if ok, err := env.clients[p].Exists(ctx, o.key); err != nil || ok {
			t.Errorf("%s after the delete, via %s: exists=%v err=%v", o.key, p, ok, err)
		}
	}
}

// checkUpgradeObject compares what the client of transport p reads with o.
func checkUpgradeObject(t *testing.T, p string, client Client, o upgradeObject) {
	t.Helper()
	ctx := context.Background()
	got, err := client.Get(ctx, o.key)
	if err != nil {
		t.Errorf("get %s via %s: %v", o.key, p, err)
		return
	}
	if !bytes.Equal(got.Data, o.data) {
		t.Errorf("get %s via %s: %q, want %q", o.key, p, got.Data, o.data)
	}
	meta, err := client.GetMetadata(ctx, o.key)
	if err != nil {
		t.Errorf("metadata of %s via %s: %v", o.key, p, err)
		return
	}
	// HTTP carries the names in headers and changes their case.
	custom := map[string]string{}
	for k, v := range meta.Custom {
		custom[strings.ToLower(k)] = v
	}
	if meta.ContentType != o.meta.ContentType || !maps.Equal(custom, o.meta.Custom) {
		t.Errorf("metadata of %s via %s: %+v, want %+v", o.key, p, meta, o.meta)
	}
}

// upgradeRelease is a release that writes an upgrade data directory.
type upgradeRelease struct {
	tag    string
	commit string
}

// dir returns the name of the data directory of the release. The VERSION file
// cannot name it: more than one release has the same value there.
func (r upgradeRelease) dir() string { return strings.TrimPrefix(r.tag, "v") }

// findUpgradeRelease resolves rev, a release tag or a commit that has one, in
// the repository at root.
func findUpgradeRelease(root, rev string) (upgradeRelease, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	commit, err := git("rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return upgradeRelease{}, err
	}
	// The nested modules have tags of their own, such as backup/v0.9.0-alpha.
	out, err := git("tag", "--list", "--points-at", commit, "v[0-9]*")
	if err != nil {
		return upgradeRelease{}, err
	}
	tags := strings.Fields(out)
	if slices.Contains(tags, rev) {
		return upgradeRelease{tag: rev, commit: commit}, nil
	}
	if len(tags) != 1 {
		return upgradeRelease{}, fmt.Errorf("%s: %w: %q", rev, errNoReleaseTag, tags)
	}
	return upgradeRelease{tag: tags[0], commit: commit}, nil
}

// TestConformanceUpgradeRelease checks that releases with the same VERSION
// value get a data directory each, named by the tag.
func TestConformanceUpgradeRelease(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "test")
		t.Setenv("GIT_"+who+"_EMAIL", "test@example.invalid")
	}
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet")
	if err := os.WriteFile(filepath.Join(root, "VERSION"), []byte("0.9.0-alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "VERSION")
	commits := map[string]string{}
	for _, name := range []string{"v0.9.0-alpha", "v0.9.1-alpha", "v0.9.2-alpha", "untagged"} {
		git("commit", "--quiet", "--allow-empty", "--message", name)
		commits[name] = git("rev-parse", "HEAD")
		if name != "untagged" {
			git("tag", "--annotate", "--message", name, name)
			git("tag", "backup/"+name)
		}
	}

	for rev, want := range map[string]upgradeRelease{
		"v0.9.0-alpha":          {"v0.9.0-alpha", commits["v0.9.0-alpha"]},
		"v0.9.1-alpha":          {"v0.9.1-alpha", commits["v0.9.1-alpha"]},
		"v0.9.2-alpha":          {"v0.9.2-alpha", commits["v0.9.2-alpha"]},
		commits["v0.9.1-alpha"]: {"v0.9.1-alpha", commits["v0.9.1-alpha"]},
	} {
		got, err := findUpgradeRelease(root, rev)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", rev, got, err, want)
		}
		if dir := got.dir(); dir != strings.TrimPrefix(want.tag, "v") {
			t.Errorf("%s: data directory %s", rev, dir)
		}
	}

	if got, err := findUpgradeRelease(root, "HEAD"); !errors.Is(err, errNoReleaseTag) {
		t.Errorf("a commit without a tag: %+v, %v", got, err)
	}
	git("tag", "v0.9.3-alpha", "v0.9.2-alpha^{commit}")
	if got, err := findUpgradeRelease(root, commits["v0.9.2-alpha"]); !errors.Is(err, errNoReleaseTag) {
		t.Errorf("a commit with two tags: %+v, %v", got, err)
	}
	if got, err := findUpgradeRelease(root, "v0.9.3-alpha"); err != nil || got.dir() != "0.9.3-alpha" {
		t.Errorf("a tag on a commit with two: %+v, %v", got, err)
	}
	if got, err := findUpgradeRelease(root, "v9.9.9"); err == nil {
		t.Errorf("a tag that does not exist: %+v", got)
	}
}

// writeUpgradeData builds the server of a release from its source in git and
// lets it write the release's data directory. A directory that exists is left
// alone: it is the record of what the release wrote.
func writeUpgradeData(t *testing.T, root, rev string) {
	t.Helper()
	release, err := findUpgradeRelease(root, rev)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, upgradeDir, release.dir())
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("%s exists or cannot be read: %v", dest, err)
	}

	src := t.TempDir()
	archive := filepath.Join(src, "source.tar")
	tree := filepath.Join(src, "tree")
	if err := os.Mkdir(tree, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"git", "-C", root, "archive", "--format=tar", "--output=" + archive, "--end-of-options", release.commit},
		{"tar", "-xf", archive, "-C", tree},
	} {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", args[0], err, out)
		}
	}

	storageDir := t.TempDir()
	written := t.Run("write", func(t *testing.T) {
		ctx := context.Background()
		env := startConformanceServer(t, buildServer(t, tree), storageDir)
		for _, o := range upgradeObjects() {
			if _, err := env.clients[o.writer].Put(ctx, o.key, o.data, o.meta); err != nil {
				t.Errorf("put %s via %s: %v", o.key, o.writer, err)
			}
		}
		if err := env.clients["rest"].AddReplicationPolicy(ctx, upgradeReplicationPolicy()); err != nil {
			t.Errorf("add the replication policy: %v", err)
		}
	})
	if !written {
		return
	}
	if err := os.CopyFS(dest, os.DirFS(storageDir)); err != nil {
		t.Fatal(err)
	}
	record := release.tag + " " + release.commit + "\n"
	if err := os.WriteFile(dest+".commit", []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("written by %s: %s", strings.TrimSpace(record), dest)
}
