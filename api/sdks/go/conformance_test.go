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
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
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

var (
	errNoReleaseTag  = errors.New("the revision is not a release tag and does not have exactly one")
	errNotAVersion   = errors.New("not a semantic version")
	errUpgradeRecord = errors.New("the file does not hold the tag and the commit of the release")
	errNotADirectory = errors.New("not a directory of the checkout")
	errNotAFile      = errors.New("not a regular file")
	errUpgradeData   = errors.New("differs from what the release wrote")
)

// semanticVersion has the three numbers and the pre-release of a version.
var semanticVersion = regexp.MustCompile(`^(0|[1-9]\d*)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

// gitRepoVariables is the output of `git rev-parse --local-env-vars`. A git
// hook sets some of them, and they win over the directory git runs in.
var gitRepoVariables = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_CONFIG", "GIT_CONFIG_COUNT",
	"GIT_CONFIG_PARAMETERS", "GIT_DIR", "GIT_GRAFT_FILE", "GIT_IMPLICIT_WORK_TREE", "GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS", "GIT_OBJECT_DIRECTORY", "GIT_PREFIX", "GIT_REPLACE_REF_BASE",
	"GIT_SHALLOW_FILE", "GIT_WORK_TREE",
}

// gitCommand returns a git command that uses the repository at root only,
// whatever repository the environment of the test names.
func gitCommand(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains(gitRepoVariables, name)
	})
	return cmd
}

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
// committed directory cannot change, so neither can this list. upgradeFiles in
// internal/surface/upgrade.go names the files that hold them.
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

// upgradeReleases returns the data directories in the repository at root that the
// current server must read: those of the major version of the VERSION file. The
// first release of a major version has none, and the release before it belongs to
// an earlier one. That release is returned then, as previousRelease in
// internal/surface requires its data. An alpha of a new major version may still
// change the stored forms, so it does not have to read them.
func upgradeReleases(root string) ([]string, error) {
	version, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		return nil, err
	}
	current, err := parseVersion(strings.TrimSpace(string(version)))
	if err != nil {
		return nil, fmt.Errorf("VERSION: %w", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, upgradeDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var releases, previous []string
	var latest []string // the version of previous
	for _, e := range entries {
		if !e.IsDir() { // the .commit files
			continue
		}
		release, err := parseVersion(e.Name())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", upgradeDir, err)
		}
		dir := filepath.Join(root, upgradeDir, e.Name())
		switch c := compareNumbers(release[0], current[0]); {
		case c == 0:
			releases = append(releases, dir)
		case c < 0 && (latest == nil || compareReleases(release, latest) > 0):
			previous, latest = []string{dir}, release
		}
	}
	if len(releases) == 0 && !slices.Contains(strings.Split(current[3], "."), "alpha") {
		return previous, nil
	}
	return releases, nil
}

// parseVersion splits a version by semanticVersion.
func parseVersion(version string) ([]string, error) {
	m := semanticVersion.FindStringSubmatch(version)
	if m == nil {
		return nil, fmt.Errorf("%q: %w", version, errNotAVersion)
	}
	return m[1:], nil
}

// compareReleases orders two versions, split by semanticVersion, as Semantic
// Versioning does.
func compareReleases(a, b []string) int {
	if c := slices.CompareFunc(a[:3], b[:3], compareNumbers); c != 0 {
		return c
	}
	if a[3] == "" || b[3] == "" { // A release comes after its pre-releases.
		return cmp.Compare(len(b[3]), len(a[3]))
	}
	return slices.CompareFunc(strings.Split(a[3], "."), strings.Split(b[3], "."), func(a, b string) int {
		aNumber, bNumber := strings.Trim(a, "0123456789") == "", strings.Trim(b, "0123456789") == ""
		switch {
		case aNumber && bNumber:
			return compareNumbers(a, b)
		case aNumber:
			return -1
		case bNumber:
			return 1
		}
		return strings.Compare(a, b)
	})
}

// compareNumbers orders two decimal numbers without leading zeros.
func compareNumbers(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// checkUpgradeRecord checks the form of the .commit file of a data directory.
// TestUpgradeData in internal/surface, which runs with the whole history,
// compares the commit with the release tag.
func checkUpgradeRecord(release string) error {
	record, err := os.ReadFile(release + ".commit")
	if err != nil {
		return err
	}
	commit, ok := strings.CutPrefix(string(record), "v"+filepath.Base(release)+" ")
	if !ok || !regexp.MustCompile(`^[0-9a-f]{40}\n$`).MatchString(commit) {
		return fmt.Errorf("%s.commit: %w: %q", release, errUpgradeRecord, record)
	}
	return nil
}

// TestConformanceUpgradeMajor checks which data directories are tested.
func TestConformanceUpgradeMajor(t *testing.T) {
	root := t.TempDir()
	if got, err := upgradeReleases(root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without VERSION: %q, %v", got, err)
	}
	setVersion := func(version string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "VERSION"), []byte(version+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setVersion("1.0.0")
	if got, err := upgradeReleases(root); err != nil || len(got) != 0 {
		t.Errorf("without data: %q, %v", got, err)
	}
	mkdir := func(name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, upgradeDir, name), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"0.9.2-alpha", "1.0.0-rc.1", "1.0.0", "1.4.0", "2.0.0-alpha", "10.0.0", "12.9.0", "12.10.0-rc.9", "12.10.0-rc.10", "12.10.0-beta.11", "14.0.0-rc.1", "14.0.0"} {
		mkdir(name)
	}
	if err := os.WriteFile(filepath.Join(root, upgradeDir, "1.0.0.commit"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[string][]string{
		"0.9.0-alpha": {"0.9.2-alpha"},
		"1.5.0":       {"1.0.0", "1.0.0-rc.1", "1.4.0"},
		"2.0.0":       {"2.0.0-alpha"},
		"3.0.0-alpha": nil,
		"10.1.0":      {"10.0.0"},
		// The first release of a major version follows one of an earlier one.
		"3.0.0-rc.1":     {"2.0.0-alpha"},
		"4.0.0":          {"2.0.0-alpha"},
		"11.0.0-beta":    {"10.0.0"},
		"13.0.0":         {"12.10.0-rc.10"},
		"13.0.0-alpha":   nil,
		"15.0.0-rc.1":    {"14.0.0"},
		"15.0.0-alpha.2": nil,
	} {
		setVersion(version)
		releases, err := upgradeReleases(root)
		var got []string
		for _, release := range releases {
			got = append(got, filepath.Base(release))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("version %s: %q, %v; want %q", version, got, err, want)
		}
	}
	setVersion("1.x")
	if got, err := upgradeReleases(root); !errors.Is(err, errNotAVersion) {
		t.Errorf("malformed VERSION: %q, %v", got, err)
	}
	setVersion("1.0.0")
	mkdir("v1.0.0")
	if got, err := upgradeReleases(root); !errors.Is(err, errNotAVersion) {
		t.Errorf("malformed directory name: %q, %v", got, err)
	}
}

// TestConformanceUpgrade starts the current server on a copy of the data
// directory each earlier release of the major version wrote, or the last release
// before the major version when it has none yet. Every transport must read, list, change and delete what is in it. A copy with damaged files
// must not pass.
func TestConformanceUpgrade(t *testing.T) {
	root := conformanceRoot(t)
	if *upgradeFrom != "" {
		if err := writeUpgradeData(t, root, *upgradeFrom); err != nil {
			t.Fatal(err)
		}
		return
	}
	releases, err := upgradeReleases(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) == 0 {
		// Under the freeze, TestUpgradeData in internal/surface fails when the
		// previous release has none.
		t.Skipf("NOT TESTED: no release before this version has a data directory in %s", upgradeDir)
	}
	binPath := buildServer(t, root)
	for _, release := range releases {
		serve := func(t *testing.T, change func(t *testing.T, dir string)) *conformanceEnv {
			t.Helper()
			storageDir := t.TempDir()
			if err := os.CopyFS(storageDir, os.DirFS(release)); err != nil {
				t.Fatal(err)
			}
			change(t, storageDir)
			return startConformanceServer(t, binPath, storageDir)
		}
		t.Run(filepath.Base(release), func(t *testing.T) {
			if err := checkUpgradeRecord(release); err != nil {
				t.Error(err)
			}
			testUpgrade(t, serve(t, func(*testing.T, string) {}))
		})
		t.Run(filepath.Base(release)+" damaged", func(t *testing.T) {
			var want []string
			env := serve(t, func(t *testing.T, dir string) {
				t.Helper()
				want = damageUpgradeData(t, dir)
			})
			got := fmt.Sprint(checkUpgradeData(env))
			for _, p := range env.protocolNames() {
				for _, w := range want {
					if p == "quic" && w == "get upgrade/empty" {
						continue // It sends as many bytes as the metadata says: none.
					}
					if !strings.Contains(got, w+" via "+p+":") {
						t.Errorf("damage not reported: %s via %s", w, p)
					}
				}
			}
		})
		t.Run(filepath.Base(release)+" with another interval", func(t *testing.T) {
			env := serve(t, func(t *testing.T, dir string) {
				t.Helper()
				file := filepath.Join(dir, ".replication-policies.json")
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				changed := bytes.Replace(data, []byte(`"check_interval": 86400000000000`), []byte(`"check_interval": 43200000000000`), 1)
				if bytes.Equal(changed, data) {
					t.Fatalf("no interval to change in %q", data)
				}
				if err := os.WriteFile(file, changed, 0o600); err != nil {
					t.Fatal(err)
				}
			})
			got := fmt.Sprint(checkUpgradeData(env))
			for _, p := range env.protocolNames() {
				if !strings.Contains(got, "replication policy via "+p+":") {
					t.Errorf("the interval is not reported via %s", p)
				}
			}
		})
	}
}

// damageUpgradeData changes the files of what the clients read in a data
// directory, the objects with their metadata and the replication policy, and
// returns the start of the error that each change must cause. A release can have
// written more files, which no client reads: releaseFiles in internal/surface
// lists them, and they stay as they are.
func damageUpgradeData(t *testing.T, dir string) []string {
	t.Helper()
	var want []string
	damage := func(file, report string, change func(data []byte) []byte) {
		t.Helper()
		want = append(want, report)
		path := filepath.Join(dir, filepath.FromSlash(file))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		damaged := change(data)
		if bytes.Equal(damaged, data) {
			t.Errorf("%s: nothing to damage in %q", file, data)
		}
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(old, damaged string) func([]byte) []byte {
		return func(data []byte) []byte { return bytes.Replace(data, []byte(old), []byte(damaged), 1) }
	}
	for _, o := range upgradeObjects() {
		damage(o.key, "get "+o.key, func(data []byte) []byte { return append(slices.Clone(data), 'x') })
		damage(o.key+".metadata.json", "metadata of "+o.key, replace("upgrade-test", "damaged"))
	}
	damage(".replication-policies.json", "replication policy", replace(`"upgrade/"`, `"damaged/"`))
	return want
}

// TestConformanceUpgradeDamage damages the data of a release that wrote a file
// beside an object. Only what a client reads can report damage.
func TestConformanceUpgradeDamage(t *testing.T) {
	const sidecar = "upgrade/empty.checksum"
	files := map[string]string{
		sidecar:                      "sum",
		".replication-policies.json": `{"source_prefix":"upgrade/"}`,
	}
	want := []string{"replication policy"}
	for _, o := range upgradeObjects() {
		files[o.key], files[o.key+".metadata.json"] = string(o.data), `{"owner":"upgrade-test"}`
		want = append(want, "get "+o.key, "metadata of "+o.key)
	}
	dir := t.TempDir()
	for file, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := damageUpgradeData(t, dir)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the damage to report is %q, want %q", got, want)
	}
	for file, data := range files {
		now, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		if changed := string(now) != data; changed != (file != sidecar) {
			t.Errorf("%s: changed = %v: %q", file, changed, now)
		}
	}
}

// checkUpgradeData compares what every transport reads with what the release
// wrote.
func checkUpgradeData(env *conformanceEnv) error {
	ctx := context.Background()
	objects := upgradeObjects()
	var keys []string
	for _, o := range objects {
		keys = append(keys, o.key)
	}
	slices.Sort(keys)

	var errs []error
	for _, p := range env.protocolNames() {
		client := env.clients[p]
		for _, o := range objects {
			errs = append(errs, checkUpgradeObject(p, client, o))
		}
		res, err := client.List(ctx, &ListOptions{Prefix: "upgrade/"})
		if err != nil {
			errs = append(errs, fmt.Errorf("list via %s: %w", p, err))
			continue
		}
		var listed []string
		for _, o := range res.Objects {
			listed = append(listed, o.Key)
		}
		slices.Sort(listed)
		if !slices.Equal(listed, keys) {
			errs = append(errs, fmt.Errorf("list via %s: %w: %q, want %q", p, errUpgradeData, listed, keys))
		}
		want := upgradeReplicationPolicy()
		policy, err := client.GetReplicationPolicy(ctx, want.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("replication policy via %s: %w", p, err))
			continue
		}
		if p == "unix" { // Its client returns neither field, on new data too.
			errs = append(errs, checkUnixSchedule(ctx, client, want))
			want.SourceBackend, want.CheckIntervalSeconds = policy.SourceBackend, policy.CheckIntervalSeconds
		}
		if policy.SourceBackend != want.SourceBackend || policy.SourcePrefix != want.SourcePrefix ||
			policy.DestinationBackend != want.DestinationBackend ||
			policy.CheckIntervalSeconds != want.CheckIntervalSeconds || policy.Enabled != want.Enabled {
			errs = append(errs, fmt.Errorf("replication policy via %s: %w: %+v, want %+v", p, errUpgradeData, policy, want))
		}
	}
	return errors.Join(errs...)
}

// checkUnixSchedule compares the interval that the Unix server sends for the
// policy want. The server sends it as the text of a duration, which the client
// leaves out.
func checkUnixSchedule(ctx context.Context, client Client, want *ReplicationPolicy) error {
	unix, ok := client.(*UnixClient)
	if !ok {
		return fmt.Errorf("replication policy via unix: %w: the client is a %T", errUpgradeData, client)
	}
	var sent struct {
		Schedule string `json:"schedule"`
	}
	if err := unix.call(ctx, "get_replication_policy", map[string]string{"id": want.ID}, &sent); err != nil {
		return fmt.Errorf("replication policy via unix: %w", err)
	}
	interval := (time.Duration(want.CheckIntervalSeconds) * time.Second).String()
	if sent.Schedule != interval {
		return fmt.Errorf("replication policy via unix: %w: the schedule %q, want %q", errUpgradeData, sent.Schedule, interval)
	}
	return nil
}

func testUpgrade(t *testing.T, env *conformanceEnv) {
	t.Helper()
	ctx := context.Background()
	if err := checkUpgradeData(env); err != nil {
		t.Error(err)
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
		if err := checkUpgradeObject(next, env.clients[next], o); err != nil {
			t.Error(err)
		}
		if err := env.clients[next].Delete(ctx, o.key); err != nil {
			t.Errorf("delete %s via %s: %v", o.key, next, err)
		}
		if ok, err := env.clients[p].Exists(ctx, o.key); err != nil || ok {
			t.Errorf("%s after the delete, via %s: exists=%v err=%v", o.key, p, ok, err)
		}
	}
}

// checkUpgradeObject compares what the client of transport p reads with o.
func checkUpgradeObject(p string, client Client, o upgradeObject) error {
	ctx := context.Background()
	var errs []error
	got, err := client.Get(ctx, o.key)
	if err != nil {
		errs = append(errs, fmt.Errorf("get %s via %s: %w", o.key, p, err))
	} else if !bytes.Equal(got.Data, o.data) {
		errs = append(errs, fmt.Errorf("get %s via %s: %w: %q, want %q", o.key, p, errUpgradeData, got.Data, o.data))
	}
	meta, err := client.GetMetadata(ctx, o.key)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("metadata of %s via %s: %w", o.key, p, err))...)
	}
	// HTTP carries the names in headers and changes their case.
	custom := map[string]string{}
	for k, v := range meta.Custom {
		custom[strings.ToLower(k)] = v
	}
	if meta.ContentType != o.meta.ContentType || !maps.Equal(custom, o.meta.Custom) {
		errs = append(errs, fmt.Errorf("metadata of %s via %s: %w: %+v, want %+v", o.key, p, errUpgradeData, meta, o.meta))
	}
	return errors.Join(errs...)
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
		out, err := gitCommand(root, args...).Output()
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
	// The pattern also matches tags such as v1-experiment. upgradeReleases refuses
	// a data directory with such a name, so none is written for it.
	tags := slices.DeleteFunc(strings.Fields(out), func(tag string) bool {
		_, err := parseVersion(upgradeRelease{tag: tag}.dir())
		return err != nil
	})
	if slices.Contains(tags, rev) {
		return upgradeRelease{tag: rev, commit: commit}, nil
	}
	if len(tags) != 1 {
		return upgradeRelease{}, fmt.Errorf("%s: %w: %q", rev, errNoReleaseTag, tags)
	}
	return upgradeRelease{tag: tags[0], commit: commit}, nil
}

// TestConformanceUpgradeRelease checks that releases with the same VERSION
// value get a data directory each, named by the tag. The environment names
// another repository, as in a git hook, and that one must not change.
func TestConformanceUpgradeRelease(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "test")
		t.Setenv("GIT_"+who+"_EMAIL", "test@example.invalid")
	}
	gitIn := func(root string, args ...string) string {
		t.Helper()
		out, err := gitCommand(root, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	caller := t.TempDir()
	gitIn(caller, "init", "--quiet")
	gitIn(caller, "commit", "--quiet", "--allow-empty", "--message", "caller")
	callerState := func() string {
		t.Helper()
		return gitIn(caller, "for-each-ref") + "\n" + gitIn(caller, "status", "--porcelain")
	}
	before := callerState()
	t.Setenv("GIT_DIR", filepath.Join(caller, ".git"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(caller, ".git", "index"))

	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		return gitIn(root, args...)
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

	// The reader of the data directories refuses these names.
	for _, tag := range []string{"v1-experiment", "v1.0", "v1.0.0-rc/1", "v1.0.0-rc_1"} {
		git("tag", tag, commits["untagged"])
		if got, err := findUpgradeRelease(root, tag); !errors.Is(err, errNoReleaseTag) {
			t.Errorf("the tag %s, which is not a release: %+v, %v", tag, got, err)
		}
		if err := writeUpgradeData(t, root, tag); !errors.Is(err, errNoReleaseTag) {
			t.Errorf("write the data of %s: %v", tag, err)
		}
		git("tag", tag+"-beside", commits["v0.9.1-alpha"])
	}
	if _, err := os.Lstat(filepath.Join(root, "api")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a tag that is not a release changed the tree: %v", err)
	}
	want := upgradeRelease{"v0.9.1-alpha", commits["v0.9.1-alpha"]}
	if got, err := findUpgradeRelease(root, want.commit); err != nil || got != want {
		t.Errorf("a release beside tags that are none: %+v, %v; want %+v", got, err, want)
	}

	// A record without its data directory stops the writer before the build.
	record := filepath.Join(root, upgradeDir, want.dir()+".commit")
	if err := os.MkdirAll(filepath.Dir(record), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", record); err != nil {
		t.Fatal(err)
	}
	if err := writeUpgradeData(t, root, want.tag); !errors.Is(err, fs.ErrExist) {
		t.Errorf("write the data beside a record: %v", err)
	}
	if after := callerState(); after != before {
		t.Errorf("the repository in GIT_DIR changed:\n%s\nwant:\n%s", after, before)
	}
}

// TestConformanceUpgradeStore checks that the writer replaces no file, follows
// no link, and leaves nothing behind that stops the next attempt.
func TestConformanceUpgradeStore(t *testing.T) {
	release := upgradeRelease{"v1.2.3", strings.Repeat("a", 40)}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "object"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	// tree lists what is under root: the files with their content, the links with
	// their target.
	tree := func(t *testing.T, root string) []string {
		t.Helper()
		var list []string
		err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			var content string
			switch {
			case e.Type() == fs.ModeSymlink:
				content, err = os.Readlink(path)
			case !e.IsDir():
				var data []byte
				data, err = os.ReadFile(path)
				content = string(data)
			}
			list = append(list, strings.TrimPrefix(path, root)+" "+content)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	write := func(path string) error { return os.WriteFile(path, []byte("kept"), 0o600) }
	for _, tc := range []struct {
		name    string
		prepare func(dest string) error
	}{
		{"record", func(dest string) error { return write(dest + ".commit") }},
		{"record is a link", func(dest string) error {
			target := filepath.Join(filepath.Dir(dest), "target")
			return errors.Join(write(target), os.Symlink(target, dest+".commit"))
		}},
		{"record is a link to nothing", func(dest string) error { return os.Symlink("target", dest+".commit") }},
		{"directory", func(dest string) error {
			return errors.Join(os.Mkdir(dest, 0o750), write(filepath.Join(dest, "object")))
		}},
		{"empty directory", func(dest string) error { return os.Mkdir(dest, 0o750) }},
		{"directory is a file", write},
		{"directory is a link", func(dest string) error {
			target := filepath.Join(filepath.Dir(dest), "target")
			return errors.Join(os.Mkdir(target, 0o750), os.Symlink(target, dest))
		}},
		{"directory is a link to nothing", func(dest string) error { return os.Symlink("target", dest) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dest := filepath.Join(root, upgradeDir, release.dir())
			if err := errors.Join(os.MkdirAll(filepath.Dir(dest), 0o750), tc.prepare(dest)); err != nil {
				t.Fatal(err)
			}
			before := tree(t, root)
			if err := storeUpgradeData(root, release, source); err == nil {
				t.Error("no error")
			}
			if after := tree(t, root); !slices.Equal(after, before) {
				t.Errorf("the tree is %q, want %q", after, before)
			}
		})
	}

	for _, linked := range []string{"api", "api/surface", upgradeDir} {
		t.Run("link at "+linked, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			below := strings.TrimPrefix(strings.TrimPrefix(upgradeDir, linked), "/")
			if err := errors.Join(
				os.MkdirAll(filepath.Join(outside, below), 0o750),
				os.MkdirAll(filepath.Dir(filepath.Join(root, linked)), 0o750),
				os.Symlink(outside, filepath.Join(root, linked)),
			); err != nil {
				t.Fatal(err)
			}
			before := slices.Concat(tree(t, root), tree(t, outside))
			if err := storeUpgradeData(root, release, source); !errors.Is(err, errNotADirectory) {
				t.Errorf("error %v, want %v", err, errNotADirectory)
			}
			if after := slices.Concat(tree(t, root), tree(t, outside)); !slices.Equal(after, before) {
				t.Errorf("the trees are %q, want %q", after, before)
			}
		})
	}

	t.Run("retry", func(t *testing.T) {
		root := t.TempDir()
		// The copy writes the first file and then fails at the socket.
		broken := t.TempDir()
		if err := write(filepath.Join(broken, "a")); err != nil {
			t.Fatal(err)
		}
		socket, err := new(net.ListenConfig).Listen(t.Context(), "unix", filepath.Join(broken, "b"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = socket.Close() })
		if err := storeUpgradeData(root, release, broken); err == nil {
			t.Error("a copy that fails: no error")
		}
		if err := storeUpgradeData(root, release, source); err != nil {
			t.Fatal(err)
		}
		parent := filepath.Join(root, upgradeDir)
		want := []string{" ", "/1.2.3 ", "/1.2.3/object data", "/1.2.3.commit " + release.tag + " " + release.commit + "\n"}
		if got := tree(t, parent); !slices.Equal(got, want) {
			t.Errorf("the tree is %q, want %q", got, want)
		}
		if err := checkUpgradeRecord(filepath.Join(parent, release.dir())); err != nil {
			t.Error(err)
		}
	})
}

// TestConformanceGuardHistory checks that the CI jobs that run the guards of
// internal/surface fetch the whole history. Under the freeze the guards read
// the merge base with the main branch and fail without it.
func TestConformanceGuardHistory(t *testing.T) {
	// test-fips runs coverage too, and RELEASABILITY_TEST names TestUpgradeData.
	runsGuards := regexp.MustCompile(`(?m)^ +run: .*(?:\bmake (?:coverage|test-fips)\b|\$RELEASABILITY_TEST\b)`)
	checkout := regexp.MustCompile(`(?m)^      - uses: actions/checkout@.*\n(?:        .*\n)*`)
	fullHistory := regexp.MustCompile(`(?m)^          fetch-depth: 0(?: +#.*)?$`)
	header := regexp.MustCompile(`(?m)^  ([a-z][a-z0-9-]*):\n`)
	for file, want := range map[string][]string{
		"ci.yml":      {"lint", "image", "fips"},
		"nightly.yml": {"fips"},
	} {
		workflow, err := os.ReadFile(filepath.Join(conformanceRoot(t), ".github", "workflows", file))
		if err != nil {
			t.Fatal(err)
		}
		env, jobs, ok := strings.Cut(string(workflow), "\njobs:\n")
		if !ok {
			t.Fatalf("%s has no jobs", file)
		}
		// A pull request that changes documents only skips make coverage.
		docsOnly := regexp.MustCompile(`(?m)^  RELEASABILITY_TEST: .*\bTestUpgradeData\b`)
		if file == "ci.yml" && !docsOnly.MatchString(env) {
			t.Errorf("RELEASABILITY_TEST in %s does not run TestUpgradeData", file)
		}
		headers := header.FindAllStringSubmatchIndex(jobs, -1)
		var names []string
		for i, h := range headers {
			end := len(jobs)
			if i+1 < len(headers) {
				end = headers[i+1][0]
			}
			name, job := jobs[h[2]:h[3]], jobs[h[1]:end]
			if !runsGuards.MatchString(job) {
				continue
			}
			names = append(names, name)
			if step := checkout.FindString(job); !fullHistory.MatchString(step) {
				t.Errorf("job %s in %s runs the guards without `fetch-depth: 0`:\n%s", name, file, step)
			}
		}
		if !slices.Equal(names, want) {
			t.Errorf("the jobs in %s that run the guards are %q, want %q", file, names, want)
		}
	}
}

// writeUpgradeData builds the server of a release from its source in git and
// lets it write the release's data directory. A directory that exists is left
// alone: it is the record of what the release wrote.
func writeUpgradeData(t *testing.T, root, rev string) error {
	t.Helper()
	release, err := findUpgradeRelease(root, rev)
	if err != nil {
		return err
	}
	// storeUpgradeData refuses these too, but only after the build.
	parent, err := openUpgradeDir(root)
	if err != nil {
		return err
	}
	if err := parent.Close(); err != nil {
		return err
	}
	dest := filepath.Join(root, upgradeDir, release.dir())
	for _, path := range []string{dest, dest + ".commit"} {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%s: %w", path, fs.ErrExist)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	src := t.TempDir()
	archive := filepath.Join(src, "source.tar")
	tree := filepath.Join(src, "tree")
	if err := os.Mkdir(tree, 0o750); err != nil {
		return err
	}
	for _, cmd := range []*exec.Cmd{
		gitCommand(root, "archive", "--format=tar", "--output="+archive, "--end-of-options", release.commit),
		exec.Command("tar", "-xf", archive, "-C", tree),
	} {
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w\n%s", cmd.Args[0], err, out)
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
		return nil // The subtest has failed this test.
	}
	if err := storeUpgradeData(root, release, storageDir); err != nil {
		return err
	}
	t.Logf("written by %s %s: %s", release.tag, release.commit, dest)
	return nil
}

// openUpgradeDir opens upgradeDir in the checkout at root and creates what is
// missing of it. It refuses a link at any part of that path, because git records
// nothing behind a link. The result stays on that directory when the path
// changes later.
func openUpgradeDir(root string) (*os.Root, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for name := range strings.SplitSeq(upgradeDir, "/") {
		next, err := openPlainDir(dir, name)
		err = errors.Join(err, dir.Close())
		if err != nil {
			if next != nil {
				err = errors.Join(err, next.Close())
			}
			return nil, fmt.Errorf("%s in %s: %w", name, dir.Name(), err)
		}
		dir = next
	}
	return dir, nil
}

// openPlainDir opens the directory name in dir, or creates it. A link is refused.
func openPlainDir(dir *os.Root, name string) (*os.Root, error) {
	if err := dir.Mkdir(name, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	found, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !found.IsDir() {
		return nil, errNotADirectory
	}
	next, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := next.Stat(".")
	if err == nil && !os.SameFile(found, opened) { // replaced by a link since
		err = errNotADirectory
	}
	if err != nil {
		return nil, errors.Join(err, next.Close())
	}
	return next, nil
}

// copyUpgradeData copies the files under source to the new directory name in dir.
func copyUpgradeData(dir *os.Root, name, source string) error {
	return fs.WalkDir(os.DirFS(source), ".", func(file string, e fs.DirEntry, err error) error {
		dest := path.Join(name, file)
		switch {
		case err != nil:
			return err
		case e.IsDir():
			return dir.Mkdir(dest, 0o750)
		case !e.Type().IsRegular():
			return fmt.Errorf("%s: %w", file, errNotAFile)
		}
		data, err := os.ReadFile(filepath.Join(source, file))
		if err != nil {
			return err
		}
		return dir.WriteFile(dest, data, 0o600)
	})
}

// storeUpgradeData copies storageDir to the data directory of a release and
// writes the .commit file beside it. It replaces nothing and follows no link, at
// either path or above them in the checkout. After an error neither is there,
// unless it was there before, so the next attempt can write them.
func storeUpgradeData(root string, release upgradeRelease, storageDir string) (err error) {
	parent, err := openUpgradeDir(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, parent.Close()) }()
	staged := ".staged-" + rand.Text()
	defer func() { err = errors.Join(err, parent.RemoveAll(staged)) }()
	if err := copyUpgradeData(parent, staged, storageDir); err != nil {
		return err
	}

	dest := release.dir()
	record, err := parent.OpenFile(dest+".commit", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = record.WriteString(release.tag + " " + release.commit + "\n")
	err = errors.Join(err, record.Close())
	if err == nil {
		err = moveUpgradeData(parent, staged, dest)
	}
	if err != nil {
		return errors.Join(err, parent.Remove(dest+".commit"))
	}
	return nil
}

// moveUpgradeData renames staged to dest. A rename alone replaces an empty
// directory.
func moveUpgradeData(parent *os.Root, staged, dest string) error {
	if _, err := parent.Lstat(dest); err == nil {
		return fmt.Errorf("%s: %w", dest, fs.ErrExist)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return parent.Rename(staged, dest)
}
