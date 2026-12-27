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
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/surface"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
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
	guard := surface.LineGuard("objstore command", surface.CommandFile, surface.Commands(rootCmd))
	if err := guard.Run("../..", *update); err != nil {
		t.Error(err)
	}
}

var outputTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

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

func (outputStorage) GetWithContext(context.Context, string) (io.ReadCloser, error) {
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

func (outputStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{
		{ID: "expire-logs", Prefix: "logs/", Retention: 30 * 24 * time.Hour, Action: "delete"},
		{ID: "archive-reports", Prefix: "reports/", Retention: 90 * 24 * time.Hour, Action: "archive"},
	}, nil
}

// startOutputServer serves outputStorage over gRPC and returns its address. The
// REST client of the command drops some fields, such as the size of a listed
// object, so its output cannot serve as a fixture.
func startOutputServer(t *testing.T) string {
	t.Helper()
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	storage := outputStorage{}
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
// and compares the JSON and the table output with testdata/output. The
// replication commands are absent, because the clients of the command lose
// fields of their answers. After an intended change, run recordOutput. Under
// the freeze it records additions only.
func TestCommandOutput(t *testing.T) {
	address := startOutputServer(t)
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
		"config":        append([]string{"config"}, local...),
		"config-server": append([]string{"config"}, remote...),
		"health":        append([]string{"health"}, local...),
		"health-server": append([]string{"health"}, remote...),
	} {
		for _, format := range []string{"json", "table"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				cmd := exec.CommandContext(t.Context(), exe, append([]string{"-o", format}, args...)...)
				cmd.Dir = dir
				cmd.Env = []string{runMainEnv + "=1", "HOME=" + dir, "TZ=UTC", "GODEBUG=" + os.Getenv("GODEBUG")}
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				if err := cmd.Run(); err != nil {
					t.Fatalf("objstore %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
				}
				got := stable.Replace(stdout.String())
				if format == "table" && strings.HasPrefix(name, "health") {
					// The command prints these rows in random order.
					lines := strings.SplitAfter(got, "\n")
					slices.Sort(lines)
					got = strings.Join(lines, "")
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
