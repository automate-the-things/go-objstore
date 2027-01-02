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

package unix

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/surface"
	"github.com/jeremyhahn/go-objstore/internal/surface/wire"
)

var updateSurface = flag.Bool("update", false, "write the baseline of the socket messages instead of comparing with it")

// wireRequests holds at least one request for each method. They are written out
// on purpose: a constant or a type of this package would follow a rename.
var wireRequests = []wire.Request{
	{Name: "put", Reaches: []string{"put"}, Document: `{"jsonrpc":"2.0","id":1,"method":"put","params":{
		"key":"reports/2026.txt","data":"YW5udWFsIHJlcG9ydA==",
		"metadata":{"content_type":"text/plain","content_encoding":"identity","custom":{"owner":"finance"}}}}`},
	{Name: "get", Reaches: []string{"get"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get","params":{"key":"reports/2026.txt"}}`},
	{Name: "delete", Reaches: []string{"delete"}, Document: `{"jsonrpc":"2.0","id":1,"method":"delete","params":{"key":"reports/2026.txt"}}`},
	{Name: "exists", Reaches: []string{"exists"}, Document: `{"jsonrpc":"2.0","id":1,"method":"exists","params":{"key":"reports/2026.txt"}}`},
	{Name: "list", Reaches: []string{"list"}, Document: `{"jsonrpc":"2.0","id":1,"method":"list","params":{
		"prefix":"reports/","delimiter":"/","max_results":25,"continue_from":"page-2"}}`},
	{Name: "get_metadata", Reaches: []string{"get_metadata"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get_metadata","params":{"key":"reports/2026.txt"}}`},
	{Name: "update_metadata", Reaches: []string{"update_metadata"}, Document: `{"jsonrpc":"2.0","id":1,"method":"update_metadata","params":{
		"key":"reports/2026.txt",
		"metadata":{"content_type":"text/plain","content_encoding":"identity","custom":{"owner":"finance"}}}}`},
	{Name: "archive", Reaches: []string{"configure", "archive"}, Document: `{"jsonrpc":"2.0","id":1,"method":"archive","params":{
		"key":"reports/2026.txt","destination_type":"wire-destination","destination_settings":{"path":"/srv/archive"}}}`},
	{Name: "add_policy", Reaches: []string{"add_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"add_policy","params":{
		"id":"expire-reports","prefix":"reports/","action":"delete","retention_seconds":90}}`},
	{Name: "add_policy-days", Reaches: []string{"add_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"add_policy","params":{
		"id":"expire-reports","prefix":"reports/","action":"delete","after_days":2}}`},
	{Name: "remove_policy", Reaches: []string{"remove_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"remove_policy","params":{"id":"expire-reports"}}`},
	{Name: "get_policies", Reaches: []string{"get_policies"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get_policies"}`},
	{Name: "apply_policies", Reaches: []string{"delete"}, Document: `{"jsonrpc":"2.0","id":1,"method":"apply_policies"}`},
	{Name: "add_replication_policy", Reaches: []string{"add_replication_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"add_replication_policy","params":{
		"id":"copy-reports","source_prefix":"reports/","destination_type":"s3","destination":{"bucket":"copies"},
		"schedule":"5m","enabled":true}}`},
	{Name: "remove_replication_policy", Reaches: []string{"remove_replication_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"remove_replication_policy","params":{"id":"copy-reports"}}`},
	{Name: "get_replication_policy", Reaches: []string{"get_replication_policy"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get_replication_policy","params":{"id":"copy-reports"}}`},
	{Name: "get_replication_policies", Reaches: []string{"get_replication_policies"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get_replication_policies"}`},
	{Name: "trigger_replication", Reaches: []string{"sync"}, Document: `{"jsonrpc":"2.0","id":1,"method":"trigger_replication","params":{"id":"copy-reports"}}`},
	{Name: "trigger_replication-all", Reaches: []string{"sync"}, Document: `{"jsonrpc":"2.0","id":1,"method":"trigger_replication"}`},
	{Name: "get_replication_status", Reaches: []string{"get_replication_status"}, Document: `{"jsonrpc":"2.0","id":1,"method":"get_replication_status","params":{"id":"copy-reports"}}`},
	{Name: "health", Document: `{"jsonrpc":"2.0","id":1,"method":"health"}`},
	{Name: "ping", Document: `{"jsonrpc":"2.0","id":1,"method":"ping"}`},

	{Name: "refused-object", Document: `{"jsonrpc":"2.0","id":1,"method":"get","params":{"key":"missing"}}`},
	{Name: "refused-policy", Document: `{"jsonrpc":"2.0","id":1,"method":"get_replication_policy","params":{"id":"missing"}}`},
	{Name: "refused-parameters", Document: `{"jsonrpc":"2.0","id":1,"method":"get","params":{"key":7}}`},
	{Name: "refused-method", Document: `{"jsonrpc":"2.0","id":1,"method":"rename"}`},
	{Name: "refused-version", Document: `{"jsonrpc":"1.0","id":1,"method":"ping"}`},
}

// socketTransport starts a server on a real socket. Each request passes through
// rewrite, which stands in for a server that reads other names.
func socketTransport(t *testing.T, storage *wire.Storage, rewrite *strings.Replacer) wire.Transport {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	server := createTestServer(t, storage, path)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- server.Start(ctx) }()
	waitForReady(t, server)

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		cancel()
		<-stopped
	})
	if err := conn.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewReader(conn)
	return wire.Transport{
		Fields: []string{"params"},
		Varies: []string{"error.message", "result.version"},
		Send: func(document map[string]any) (wire.Reply, error) {
			line, err := json.Marshal(document)
			if err != nil {
				return wire.Reply{}, err
			}
			if _, err := conn.Write([]byte(rewrite.Replace(string(line)) + "\n")); err != nil {
				return wire.Reply{}, err
			}
			answer, err := replies.ReadBytes('\n')
			if err != nil {
				return wire.Reply{}, err
			}
			var reply map[string]any
			if err := json.Unmarshal(answer, &reply); err != nil {
				return wire.Reply{}, err
			}
			return wire.Reply{Document: reply, Refused: reply["error"] != nil}, nil
		},
	}
}

func recordWire(t *testing.T, requests []wire.Request, rewrite *strings.Replacer) []string {
	t.Helper()
	storage := wire.NewStorage()
	lines, err := wire.Record(storage, socketTransport(t, storage, rewrite), requests)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestWireSurface compares the messages of the socket with
// api/surface/unix-socket.txt.
func TestWireSurface(t *testing.T) {
	lines := recordWire(t, wireRequests, strings.NewReplacer())
	guard := surface.LineGuard("the Unix socket messages", "api/surface/unix-socket.txt", lines)
	if err := guard.Run("../../..", *updateSurface); err != nil {
		t.Error(err)
	}
}

// TestWireRequestsAreComplete holds the requests to the methods in protocol.go.
func TestWireRequestsAreComplete(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "protocol.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	methods := 0
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || !strings.HasPrefix(spec.Names[0].Name, "Method") {
			return true
		}
		methods++
		literal, ok := spec.Values[0].(*ast.BasicLit)
		if !ok {
			t.Errorf("%s is not a string literal", spec.Names[0].Name)
			return true
		}
		method, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Error(err)
		}
		if !slices.ContainsFunc(wireRequests, func(r wire.Request) bool { return r.Name == method }) {
			t.Errorf("no request is recorded for the method %s", method)
		}
		return true
	})
	if methods == 0 {
		t.Error("protocol.go declares no method")
	}
}

// TestWireChanges renames a name in the server and in the requests at once, as
// a change of the server together with its clients does.
func TestWireChanges(t *testing.T) {
	recorded := recordWire(t, wireRequests, strings.NewReplacer())
	for _, tt := range []struct{ name, old, renamed string }{
		{"archive parameter", `"destination_type":"wire-destination"`, `"destination_kind":"wire-destination"`},
		{"method", `"method":"apply_policies"`, `"method":"run_policies"`},
		{"nested parameter", `"content_encoding":`, `"encoding":`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := slices.Clone(wireRequests)
			for i := range requests {
				requests[i].Document = strings.ReplaceAll(requests[i].Document, tt.old, tt.renamed)
			}
			lines := recordWire(t, requests, strings.NewReplacer(tt.renamed, tt.old))
			if !surface.CompareLines(recorded, lines).Incompatible() {
				t.Errorf("the rename of %s to %s is accepted", tt.old, tt.renamed)
			}
		})
	}
}
