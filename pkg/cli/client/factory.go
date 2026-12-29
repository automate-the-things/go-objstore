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

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var (
	// ErrConfigRequired is returned when client config is nil
	ErrConfigRequired = errors.New("client config is required")
	// ErrUnsupportedProtocol is returned when an unsupported protocol is specified
	ErrUnsupportedProtocol = errors.New("unsupported protocol")
	// ErrServerURLRequired is returned when server URL is missing
	ErrServerURLRequired = errors.New("server URL is required")
	// ErrMaxResultsOverflow is returned when MaxResults exceeds int32 range
	ErrMaxResultsOverflow = errors.New("MaxResults exceeds int32 range")
	// ErrServerNotServing is returned when health check fails
	ErrServerNotServing = errors.New("server not serving")
	// ErrNoSyncResult is returned when sync result is nil
	ErrNoSyncResult = errors.New("no sync result returned")
	// ErrNoStatus is returned when status is nil
	ErrNoStatus = errors.New("no status returned")
	// ErrServerError is returned when server returns non-success status
	ErrServerError = errors.New("server returned error")
)

// policiesAnswer is the answer of the REST and QUIC servers to a run of the
// lifecycle policies. An older server leaves Success and FailedActions out.
type policiesAnswer struct {
	Message          string `json:"message"`
	PoliciesCount    int    `json:"policies_count"`
	ObjectsProcessed int    `json:"objects_processed"`
	Success          *bool  `json:"success"`
	FailedActions    *int   `json:"failed_actions"`
}

// readPoliciesAnswer returns the counts of the answer in body, and an error when
// the answer reports actions that failed.
func readPoliciesAnswer(body io.Reader) (policiesCount, objectsProcessed int, err error) {
	var answer policiesAnswer
	if err := json.NewDecoder(body).Decode(&answer); err != nil {
		return 0, 0, err
	}
	return answer.PoliciesCount, answer.ObjectsProcessed, answer.failure()
}

// failure returns an error when actions failed. The message decides only for a
// server that sends no other sign of them.
func (a *policiesAnswer) failure() error {
	message := a.Message
	failed := a.Success != nil && !*a.Success
	if a.FailedActions != nil && *a.FailedActions > 0 {
		failed = true
		if count := fmt.Sprintf("failed actions: %d", *a.FailedActions); !strings.Contains(message, count) {
			message += " (" + count + ")"
		}
	}
	if a.Success == nil && a.FailedActions == nil {
		failed = strings.Contains(strings.ToLower(message), "applied with errors")
	}
	if !failed {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrServerError, message)
}

// readSyncAnswer returns the sync result of the answer in body. The REST and QUIC
// servers send it in a field of its own, with the duration as text. An answer
// without that field is the result itself.
func readSyncAnswer(body io.Reader) (*common.SyncResult, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Result *struct {
			common.SyncResult
			Duration string `json:"duration"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return nil, err
	}
	if answer.Result == nil {
		var result common.SyncResult
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, err
		}
		return &result, nil
	}
	result := answer.Result.SyncResult
	if answer.Result.Duration != "" {
		if result.Duration, err = time.ParseDuration(answer.Result.Duration); err != nil {
			return nil, err
		}
	}
	return &result, nil
}

// NewClient creates a new client based on the protocol specified in the config
func NewClient(config *Config) (Client, error) {
	if config == nil {
		return nil, ErrConfigRequired
	}

	// Default to REST if no protocol specified
	protocol := config.Protocol
	if protocol == "" {
		protocol = "rest"
	}

	switch protocol {
	case "rest", "http", "https":
		return NewRESTClient(config)
	case "grpc":
		return NewGRPCClient(config)
	case "quic", "http3":
		return NewQUICClient(config)
	case "unix":
		return NewUnixSocketClient(config)
	default:
		return nil, fmt.Errorf("%w: %s (supported: rest, grpc, quic, unix)", ErrUnsupportedProtocol, config.Protocol)
	}
}
