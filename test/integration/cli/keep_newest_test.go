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

//go:build integration

package cli_test

import (
	"net"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	grpcserver "github.com/jeremyhahn/go-objstore/pkg/server/grpc"
	restserver "github.com/jeremyhahn/go-objstore/pkg/server/rest"
)

// servePolicies starts a REST and a gRPC server on one local store and returns
// the flags that make the CLI use each.
func servePolicies(t *testing.T) map[string][]string {
	t.Helper()
	store := local.New()
	require.NoError(t, store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	require.NoError(t, objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"default": store},
		DefaultBackend: "default",
	}))

	handler, err := restserver.NewHandler("")
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	restserver.SetupRoutes(router, handler)
	rest := httptest.NewServer(router)
	t.Cleanup(rest.Close)

	service, err := grpcserver.NewServer()
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	objstorepb.RegisterObjectStoreServer(server, service)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	return map[string][]string{
		"rest": {"--server", rest.URL, "--server-protocol", "rest"},
		"grpc": {"--server", listener.Addr().String(), "--server-protocol", "grpc"},
	}
}

// TestCLI_PolicyKeepNewest adds a policy with a keep-newest count and lists it,
// through a server and in local mode.
func TestCLI_PolicyKeepNewest(t *testing.T) {
	modes := servePolicies(t)
	modes["local"] = []string{"--backend", "local", "--backend-path", t.TempDir()}
	for name, flags := range modes {
		t.Run(name, func(t *testing.T) {
			run := func(args ...string) (string, string, error) {
				return runCLI(append(args, flags...)...)
			}
			id := "keep-" + name
			// The prefixes of two policies with a count must not overlap.
			prefix := "backups/" + name + "/"

			_, stderr, err := run("policy", "add", id, prefix, "5", "delete", "--keep-newest", "1")
			require.NoError(t, err, "stderr: %s", stderr)

			stdout, stderr, err := run("policy", "list")
			require.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, "ID: "+id+"\n")
			assert.Contains(t, stdout, "Keep newest: 1\n")

			stdout, stderr, err = run("policy", "list", "-o", "json")
			require.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, `"keep_newest": 1`)

			_, stderr, err = run("policy", "add", "bad", "other/"+name+"/", "5", "delete", "--keep-newest", "-1")
			require.Error(t, err)
			assert.Contains(t, stderr, "keep-newest")

			_, stderr, err = run("policy", "remove", id)
			require.NoError(t, err, "stderr: %s", stderr)
			stdout, stderr, err = run("policy", "list")
			require.NoError(t, err, "stderr: %s", stderr)
			assert.Contains(t, stdout, "No lifecycle policies found")
		})
	}
}
