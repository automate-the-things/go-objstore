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

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/surface"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
	"github.com/jeremyhahn/go-objstore/pkg/server/grpc"
	"github.com/jeremyhahn/go-objstore/pkg/version"
)

var update = flag.Bool("update", false, "write the baseline or the output fixtures instead of comparing with them")

// runMainEnv makes the test binary run as the objstore command.
const runMainEnv = "OBJSTORE_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		main() // It ends the process.
	}
	os.Exit(m.Run())
}

// TestCommandSurface compares the command tree with its committed baseline.
func TestCommandSurface(t *testing.T) {
	guard := surface.CommandGuard("objstore command", rootCmd)
	if err := guard.Run("../..", *update); err != nil {
		t.Error(err)
	}
}

var outputTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// binaryData is the object binaryKey. It has zero bytes, bytes that are no
// UTF-8 text, both line ends, a terminal code and no line end after the last byte.
const (
	binaryKey  = "2026.bin"
	binaryData = "\x00\x01\xff\xfe\r\n%d %s\n\x1b[0m\x80 \n\n\x00\x7f"
)

// outputStorage holds the fixed data behind the output fixtures. A method that
// no command under test needs is absent and panics.
type outputStorage struct{ common.Storage }

func (outputStorage) metadata() *common.Metadata {
	return &common.Metadata{
		ContentType: "text/plain", ContentEncoding: "gzip", Size: 2048, LastModified: outputTime,
		ETag: "etag-1", Custom: map[string]string{"author": "fixture"},
	}
}

func (s outputStorage) GetMetadata(context.Context, string) (*common.Metadata, error) {
	return s.metadata(), nil
}

func (outputStorage) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	if key == binaryKey {
		return io.NopCloser(strings.NewReader(binaryData)), nil
	}
	return io.NopCloser(strings.NewReader("a report")), nil
}

func (outputStorage) Exists(_ context.Context, key string) (bool, error) {
	return key == "reports/2026.txt", nil
}

func (s outputStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return &common.ListResult{Objects: []*common.ObjectInfo{
		{Key: "reports/2025.txt", Metadata: &common.Metadata{Size: 10, LastModified: outputTime}},
		{Key: "reports/2026.txt", Metadata: s.metadata()},
	}}, nil
}

func (outputStorage) PutWithContext(_ context.Context, _ string, data io.Reader) error {
	_, err := io.Copy(io.Discard, data)
	return err
}

func (outputStorage) PutWithMetadata(_ context.Context, _ string, data io.Reader, _ *common.Metadata) error {
	_, err := io.Copy(io.Discard, data)
	return err
}

func (outputStorage) DeleteWithContext(context.Context, string) error { return nil }

func (outputStorage) AddPolicy(common.LifecyclePolicy) error { return nil }

func (outputStorage) RemovePolicy(string) error { return nil }

func (outputStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{
		{ID: "expire-logs", Prefix: "logs/", Retention: 30 * 24 * time.Hour, Action: "delete"},
		{ID: "archive-reports", Prefix: "reports/", Retention: 90 * 24 * time.Hour, Action: "archive", Destination: discardArchiver{}},
	}, nil
}

func (outputStorage) Archive(string, common.Archiver) error { return nil }

// discardArchiver is the destination of the archive policy of outputStorage.
type discardArchiver struct{}

func (discardArchiver) Put(_ string, data io.Reader) error {
	_, err := io.Copy(io.Discard, data)
	return err
}

// outputReplication is the fixed replication manager of outputStorage. A method
// that no command under test needs is absent and panics.
type outputReplication struct{ common.ReplicationManager }

func (outputStorage) GetReplicationManager() (common.ReplicationManager, error) {
	return outputReplication{}, nil
}

func (outputReplication) policy() common.ReplicationPolicy {
	return common.ReplicationPolicy{
		ID: "mirror", SourceBackend: "local", DestinationBackend: "s3", SourcePrefix: "reports/",
		CheckInterval: time.Hour, LastSyncTime: outputTime, Enabled: true, ReplicationMode: common.ReplicationModeTransparent,
	}
}

func (outputReplication) AddPolicy(common.ReplicationPolicy) error { return nil }

func (outputReplication) RemovePolicy(string) error { return nil }

func (r outputReplication) GetPolicies() ([]common.ReplicationPolicy, error) {
	return []common.ReplicationPolicy{r.policy()}, nil
}

func (r outputReplication) GetPolicy(string) (*common.ReplicationPolicy, error) {
	p := r.policy()
	return &p, nil
}

func (outputReplication) result() (*common.SyncResult, error) {
	return &common.SyncResult{PolicyID: "mirror", Synced: 3, Deleted: 1, BytesTotal: 2048, Duration: time.Second}, nil
}

func (r outputReplication) SyncPolicy(context.Context, string) (*common.SyncResult, error) {
	return r.result()
}

func (r outputReplication) SyncPolicyParallel(context.Context, string, int) (*common.SyncResult, error) {
	return r.result()
}

func (outputReplication) GetReplicationStatus(string) (*replication.ReplicationStatus, error) {
	return &replication.ReplicationStatus{
		PolicyID: "mirror", SourceBackend: "local", DestinationBackend: "s3", Enabled: true,
		TotalObjectsSynced: 3, TotalObjectsDeleted: 1, TotalBytesSynced: 2048, LastSyncTime: outputTime,
		AverageSyncDuration: time.Second, SyncCount: 2,
	}, nil
}

// startOutputServer serves storage over gRPC and returns its address. The
// REST client of the command drops some fields, such as the size of a listed
// object, so its output cannot serve as a fixture.
func startOutputServer(t *testing.T, storage common.Storage) string {
	t.Helper()
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends: map[string]common.Storage{"default": storage}, DefaultBackend: "default",
	}); err != nil {
		t.Fatal(err)
	}
	const anyPort = "127.0.0.1:0"
	server, err := grpc.NewServer(grpc.WithAddress(anyPort), grpc.WithLogging(false), grpc.WithAudit(false))
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.Start() }()
	t.Cleanup(server.ForceStop)
	for deadline := time.Now().Add(10 * time.Second); server.GetAddress() == anyPort; {
		select {
		case err := <-stopped:
			t.Fatalf("the server stopped: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("the server did not start")
		}
	}
	return server.GetAddress()
}

// recordOutput writes the fixtures of TestCommandOutput again.
const recordOutput = "go test -tags local -run TestCommandOutput ./cmd/objstore -update"

// TestCommandOutput runs the commands that print data, each in its own process,
// and compares the output in the default format, as JSON and as a table with
// testdata/output. After an intended change, run recordOutput. Under the freeze
// it records additions only.
// sortHealthFields sorts the rows of the health fields, which the command
// prints in random order. Every other line keeps its place, and so does a row
// that such a line separates from the others.
func sortHealthFields(output string) string {
	lines := strings.SplitAfter(output, "\n")
	field := func(line string) bool {
		return strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "│") && strings.Count(line, "│") > 2
	}
	for start := 0; start < len(lines); start++ {
		end := start
		for end < len(lines) && field(lines[end]) {
			end++
		}
		slices.Sort(lines[start:end])
		start = end
	}
	return strings.Join(lines, "")
}

// TestHealthOutputFrame moves lines of the health output and compares the
// result with the fixture, as TestCommandOutput does.
func TestHealthOutputFrame(t *testing.T) {
	const (
		text  = "testdata/output/health-server.default"
		table = "testdata/output/health-server.table"
	)
	for _, tc := range []struct {
		name, file string
		// from and to are the places of the line that moves.
		from, to int
		refused  bool
	}{
		{"field of the text", text, 1, 4, false},
		{"heading of the text", text, 0, 5, true},
		{"row of the table", table, 3, 6, false},
		{"top border", table, 0, 1, true},
		{"heading of the table", table, 1, 2, true},
		{"separator", table, 2, 4, true},
		{"bottom border", table, 8, 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.SplitAfter(string(data), "\n")
			line := lines[tc.from]
			lines = slices.Insert(slices.Delete(lines, tc.from, tc.from+1), tc.to, line)
			guard, err := surface.OutputGuard("health output", "cmd/objstore/"+tc.file,
				[]byte(sortHealthFields(strings.Join(lines, ""))))
			if err != nil {
				t.Fatal(err)
			}
			if err := guard.Run("../..", false); (err != nil) != tc.refused {
				t.Errorf("the guard returns %v, want a refusal: %v", err, tc.refused)
			}
		})
	}
}

// TestGetToStdout downloads a binary object to stdout, as a pipe gets it. Any
// other byte there, such as a status line, damages the download.
func TestGetToStdout(t *testing.T) {
	address := startOutputServer(t, outputStorage{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for source, flags := range map[string][]string{
		"server": {"--server", address, "--server-protocol", "grpc"},
		"local":  {"--backend-path", "storage"},
	} {
		for destination, args := range map[string][]string{
			"implicit": {"get", binaryKey},
			"dash":     {"get", binaryKey, "-"},
		} {
			for _, format := range []string{"default", "json", "table"} {
				t.Run(source+"/"+destination+"/"+format, func(t *testing.T) {
					t.Parallel()
					dir := t.TempDir()
					if err := os.Mkdir(filepath.Join(dir, "storage"), 0o750); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "storage", binaryKey), []byte(binaryData), 0o600); err != nil {
						t.Fatal(err)
					}
					args := slices.Concat(args, flags)
					if format != "default" {
						args = append(args, "-o", format)
					}
					cmd := exec.CommandContext(t.Context(), exe, args...)
					cmd.Dir = dir
					cmd.Env = []string{runMainEnv + "=1", "HOME=" + dir, "TZ=UTC", "GODEBUG=" + os.Getenv("GODEBUG")}
					var stdout, stderr bytes.Buffer
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					if err := cmd.Run(); err != nil {
						t.Fatalf("objstore %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
					}
					if stdout.String() != binaryData {
						t.Errorf("objstore %s wrote %q, want %q", strings.Join(args, " "), stdout.String(), binaryData)
					}
				})
			}
		}
	}
}

func TestCommandOutput(t *testing.T) {
	address := startOutputServer(t, outputStorage{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The address and the version differ between runs and releases, and so does
	// the padding after them in a table cell of 38 characters.
	cell := func(value string) string { return fmt.Sprintf("%-38s", value) }
	stable := strings.NewReplacer(
		cell(address), cell("ADDRESS"), address, "ADDRESS",
		cell(version.Get()), cell("VERSION"), version.Get(), "VERSION")
	remote := []string{"--server", address, "--server-protocol", "grpc"}
	local := []string{"--backend-path", "storage"}

	for name, args := range map[string][]string{
		"policy-list":   append([]string{"policy", "list"}, remote...),
		"get-metadata":  append([]string{"get", "reports/2026.txt", "--metadata"}, remote...),
		"get-file":      append([]string{"get", "reports/2026.txt", "report.txt"}, remote...),
		"list":          append([]string{"list", "reports/"}, remote...),
		"exists":        append([]string{"exists", "reports/2026.txt"}, remote...),
		"put":           append([]string{"put", "upload.txt", "reports/2026.txt"}, remote...),
		"delete":        append([]string{"delete", "reports/2026.txt"}, remote...),
		"archive":       append([]string{"archive", "2026.txt", "local", "--destination-path", "archive"}, local...),
		"policy-add":    append([]string{"policy", "add", "expire-logs", "logs/", "30", "delete"}, remote...),
		"policy-remove": append([]string{"policy", "remove", "expire-logs"}, remote...),
		"policy-apply":  append([]string{"policy", "apply"}, remote...),
		"config":        append([]string{"config"}, local...),
		"config-server": append([]string{"config"}, remote...),
		"health":        append([]string{"health"}, local...),
		"health-server": append([]string{"health"}, remote...),

		"replication-add":     append([]string{"replication", "add", "mirror", "local", "s3", "--dest-bucket", "copies"}, remote...),
		"replication-remove":  append([]string{"replication", "remove", "mirror"}, remote...),
		"replication-list":    append([]string{"replication", "list"}, remote...),
		"replication-get":     append([]string{"replication", "get", "mirror"}, remote...),
		"replication-status":  append([]string{"replication", "status", "mirror"}, remote...),
		"replication-trigger": append([]string{"replication", "trigger", "mirror"}, remote...),
	} {
		// The default format is the one without -o.
		for _, format := range []string{"default", "json", "table"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				for file, data := range map[string]string{"upload.txt": "a report", "storage/2026.txt": "a report"} {
					file = filepath.Join(dir, file)
					if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				flags := []string{"-o", format}
				if format == "default" {
					flags = nil
				}
				cmd := exec.CommandContext(t.Context(), exe, append(flags, args...)...)
				cmd.Dir = dir
				cmd.Env = []string{runMainEnv + "=1", "HOME=" + dir, "TZ=UTC", "GODEBUG=" + os.Getenv("GODEBUG")}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("objstore %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
				}
				got := stable.Replace(stdout.String())
				if format != "json" && strings.HasPrefix(name, "health") {
					got = sortHealthFields(got)
				}

				guard, err := surface.OutputGuard("output of objstore "+strings.Join(args, " "),
					"cmd/objstore/testdata/output/"+name+"."+format, []byte(got))
				if err != nil {
					t.Fatal(err)
				}
				guard.Record = recordOutput
				if err := guard.Run("../..", *update); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// failedPolicyStorage holds one expired object that cannot be deleted.
type failedPolicyStorage struct{ outputStorage }

func (failedPolicyStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{{ID: "expire-reports", Prefix: "reports/2025", Action: "delete"}}, nil
}

func (failedPolicyStorage) DeleteWithContext(context.Context, string) error {
	return errors.New("disk error")
}

// noDestinationStorage holds one expired object and an archive policy that has
// no destination.
type noDestinationStorage struct{ outputStorage }

func (noDestinationStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{{ID: "archive-reports", Prefix: "reports/2025", Action: "archive"}}, nil
}

// TestPolicyApplyFailure runs the command against a server on which the action
// of a policy fails: no message of success and an exit code that is not zero.
func TestPolicyApplyFailure(t *testing.T) {
	for name, storage := range map[string]common.Storage{
		"delete fails":                failedPolicyStorage{},
		"archive without destination": noDestinationStorage{},
	} {
		t.Run(name, func(t *testing.T) {
			address := startOutputServer(t, storage)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			cmd := exec.CommandContext(t.Context(), exe, "policy", "apply", "--server", address, "--server-protocol", "grpc")
			cmd.Dir = dir
			cmd.Env = []string{runMainEnv + "=1", "HOME=" + dir, "TZ=UTC", "GODEBUG=" + os.Getenv("GODEBUG")}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			var exit *exec.ExitError
			if err := cmd.Run(); !errors.As(err, &exit) {
				t.Errorf("the command ended with %v, want an exit code that is not zero", err)
			}
			if stdout.Len() != 0 {
				t.Errorf("the command wrote %q, want no message of success", stdout.String())
			}
			if want := "failed actions: 1"; !strings.Contains(stderr.String(), want) {
				t.Errorf("the error is %q, want one with %q", stderr.String(), want)
			}
		})
	}
}
