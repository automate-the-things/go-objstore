// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQUICClient_NewClient(t *testing.T) {
	config := &ClientConfig{
		Protocol:           ProtocolQUIC,
		Address:            "localhost:4433",
		UseTLS:             true,
		InsecureSkipVerify: true,
		ConnectionTimeout:  10 * time.Second,
	}

	client, err := newQUICClient(config)
	require.NoError(t, err)
	assert.NotNil(t, client)
	assert.Equal(t, "https://localhost:4433", client.baseURL)
}

func TestQUICClient_NewClient_InvalidConfig(t *testing.T) {
	_, err := newQUICClient(nil)
	assert.Equal(t, ErrInvalidConfig, err)
}

func TestQUICClient_Close(t *testing.T) {
	config := &ClientConfig{
		Protocol:           ProtocolQUIC,
		Address:            "localhost:4433",
		UseTLS:             true,
		InsecureSkipVerify: true,
	}

	client, err := newQUICClient(config)
	require.NoError(t, err)

	err = client.Close()
	assert.NoError(t, err)
}

func TestQUICClient_Interface(t *testing.T) {
	// Verify QUICClient implements Client interface at compile time
	var _ Client = (*QUICClient)(nil)
}

// incompleteExists are existence answers, over QUIC, MCP or a Unix socket, that do
// not say whether the object exists.
var incompleteExists = map[string]string{
	"no value":   `{}`,
	"null value": `{"exists":null}`,
	"null":       `null`,
}

func TestQUICClient_Exists_Incomplete(t *testing.T) {
	for name, body := range incompleteExists {
		t.Run(name, func(t *testing.T) {
			exists, err := quicServer(t, answer(body)).Exists(context.Background(), "k")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.False(t, exists)
		})
	}
}

func TestQUICClient_Exists_NotFound(t *testing.T) {
	exists, err := quicServer(t, answer(`{"exists":false}`)).Exists(context.Background(), "k")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestQUICClient_GetPolicies_Malformed(t *testing.T) {
	for name, body := range malformedPolicyLists {
		t.Run(name, func(t *testing.T) {
			policies, err := quicServer(t, answer(body)).GetPolicies(context.Background(), "")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.Nil(t, policies)
		})
	}
}

func TestQUICClient_GetPolicies_Empty(t *testing.T) {
	policies, err := quicServer(t, answer(`{"count":0,"policies":[]}`)).GetPolicies(context.Background(), "")
	require.NoError(t, err)
	assert.Empty(t, policies)
}
