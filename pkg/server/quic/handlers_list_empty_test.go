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

package quic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/server/grpc"
	"github.com/jeremyhahn/go-objstore/pkg/server/rest"
	"github.com/jeremyhahn/go-objstore/pkg/server/unix"
	"google.golang.org/protobuf/encoding/protojson"
)

// nilListStorage answers every listing with a nil object slice.
type nilListStorage struct {
	common.Storage
}

func (nilListStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return &common.ListResult{}, nil
}

// TestEmptyListing_IsAnEmptyArray checks the answer of each server to a store
// that has no objects. The MCP answers are checked in the mcp package.
func TestEmptyListing_IsAnEmptyArray(t *testing.T) {
	handler := createHandlerWithStorage(t, nilListStorage{memory.New()}, 1024, time.Minute, time.Minute, &mockLogger{}, adapters.NewNoOpAuthenticator())

	servers := map[string]func(t *testing.T) []byte{
		"quic": func(t *testing.T) []byte {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/objects", http.NoBody))
			return w.Body.Bytes()
		},
		"rest": func(t *testing.T) []byte {
			h, err := rest.NewHandler("")
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/objects", http.NoBody)
			h.ListObjects(c)
			return w.Body.Bytes()
		},
		"unix": func(t *testing.T) []byte {
			resp := unix.NewHandler("", &mockLogger{}, nil, nil).Handle(context.Background(), &unix.Request{
				JSONRPC: "2.0", Method: unix.MethodList, ID: 1,
			})
			if resp.Error != nil {
				t.Fatalf("list: %v", resp.Error)
			}
			body, err := json.Marshal(resp.Result)
			if err != nil {
				t.Fatal(err)
			}
			return body
		},
		"grpc": func(t *testing.T) []byte {
			server, err := grpc.NewServer()
			if err != nil {
				t.Fatal(err)
			}
			resp, err := server.List(context.Background(), &objstorepb.ListRequest{})
			if err != nil {
				t.Fatal(err)
			}
			body, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			return body
		},
	}

	for name, list := range servers {
		t.Run(name, func(t *testing.T) {
			body := list(t)
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatalf("answer %q: %v", body, err)
			}
			if got := string(fields["objects"]); got != "[]" {
				t.Errorf("objects = %q, want []", got)
			}
		})
	}
}
