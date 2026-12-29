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

package surface

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/surface/wire"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/quic"
	"github.com/jeremyhahn/go-objstore/pkg/server/unix"
)

// keepingStorage is a storage that gives back the policies it was given.
type keepingStorage struct {
	*wire.Storage

	policies []common.LifecyclePolicy
}

// AddPolicy implements common.LifecycleManager.
func (s *keepingStorage) AddPolicy(policy common.LifecyclePolicy) error {
	s.policies = append(s.policies, policy)
	return nil
}

// GetPolicies implements common.LifecycleManager.
func (s *keepingStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return slices.Clone(s.policies), nil
}

// policyServer adds and lists lifecycle policies over one transport.
type policyServer struct {
	name string
	// add sends a request with the members of a policy.
	add func(policy string) error
	// list returns the JSON array of the policies in the answer.
	list func() (json.RawMessage, error)
}

func policyServers(t *testing.T) []policyServer {
	t.Helper()
	mcpText := func(tool, arguments string) (string, error) {
		answer, err := serveMCP(mcpFilled, "tools/call",
			map[string]any{"name": tool, "arguments": json.RawMessage(arguments)})
		if err != nil {
			return "", err
		}
		return answerText(answer)
	}
	socket := unix.NewHandler(mcpFilled, adapters.NewNoOpLogger(), nil, nil)
	socketResult := func(method, params string) (json.RawMessage, error) {
		var request unix.Request
		if err := json.Unmarshal([]byte(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`), &request); err != nil {
			return nil, err
		}
		data, err := json.Marshal(socket.Handle(t.Context(), &request))
		if err != nil {
			return nil, err
		}
		var answer struct {
			Result, Error json.RawMessage
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			return nil, err
		}
		if answer.Error != nil {
			return nil, fmt.Errorf("%w: %s", errToolAnswer, answer.Error)
		}
		return answer.Result, nil
	}
	quicHandler, err := quic.NewHandler(mcpFilled, 1<<20, time.Minute, time.Minute,
		adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	quicBody := func(method, body string) ([]byte, error) {
		w := httptest.NewRecorder()
		quicHandler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "/policies", strings.NewReader(body)))
		if w.Code >= http.StatusBadRequest {
			return nil, fmt.Errorf("%w: status %d: %s", errToolAnswer, w.Code, w.Body)
		}
		return w.Body.Bytes(), nil
	}
	policiesOf := func(data []byte) (json.RawMessage, error) {
		var answer struct {
			Policies json.RawMessage `json:"policies"`
		}
		err := json.Unmarshal(data, &answer)
		return answer.Policies, err
	}
	return []policyServer{
		{
			"MCP",
			func(policy string) error { _, err := mcpText("objstore_add_policy", policy); return err },
			func() (json.RawMessage, error) {
				text, err := mcpText("objstore_get_policies", `{}`)
				if err != nil {
					return nil, err
				}
				return policiesOf([]byte(text))
			},
		},
		{
			"Unix socket",
			func(policy string) error {
				_, err := socketResult("add_policy", policy)
				return err
			},
			func() (json.RawMessage, error) { return socketResult("get_policies", `{}`) },
		},
		{
			"QUIC",
			func(policy string) error { _, err := quicBody(http.MethodPost, policy); return err },
			func() (json.RawMessage, error) {
				data, err := quicBody(http.MethodGet, "")
				if err != nil {
					return nil, err
				}
				return policiesOf(data)
			},
		},
	}
}

// TestRetentionUnit adds a policy over each transport and reads it back over
// every one. The retention is the same number of seconds each time.
func TestRetentionUnit(t *testing.T) {
	storage := &keepingStorage{Storage: wire.NewStorage()}
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends: map[string]common.Storage{mcpFilled: storage}, DefaultBackend: mcpFilled,
	}); err != nil {
		t.Fatal(err)
	}
	const seconds = 90
	servers := policyServers(t)
	for _, writer := range servers {
		storage.policies = nil
		if err := writer.add(fmt.Sprintf(`{"id":"expire-reports","action":"delete","retention_seconds":%d}`, seconds)); err != nil {
			t.Fatalf("add over %s: %v", writer.name, err)
		}
		if len(storage.policies) != 1 || storage.policies[0].Retention != seconds*time.Second {
			t.Errorf("%s stores %v, want one policy with %d seconds", writer.name, storage.policies, seconds)
		}
		for _, reader := range servers {
			t.Run(writer.name+" to "+reader.name, func(t *testing.T) {
				data, err := reader.list()
				if err != nil {
					t.Fatal(err)
				}
				var policies []struct {
					ID        string `json:"id"`
					Retention int64  `json:"retention_seconds"`
				}
				if err := json.Unmarshal(data, &policies); err != nil {
					t.Fatalf("%v in %s", err, data)
				}
				if len(policies) != 1 || policies[0].ID != "expire-reports" || policies[0].Retention != seconds {
					t.Errorf("got %s, want one policy with %d seconds", data, seconds)
				}
			})
		}
	}
}
