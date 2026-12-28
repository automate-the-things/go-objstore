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

package rest

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// openAPIGet is the part of a GET operation that these tests read.
type openAPIGet struct {
	Description string `yaml:"description"`
	Responses   map[string]struct {
		Description string `yaml:"description"`
		Headers     map[string]struct {
			Description string `yaml:"description"`
		} `yaml:"headers"`
	} `yaml:"responses"`
}

func openAPIGetOf(t *testing.T, path string) openAPIGet {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi/objstore.yaml")
	require.NoError(t, err)
	var doc struct {
		Paths map[string]struct {
			Get openAPIGet `yaml:"get"`
		} `yaml:"paths"`
	}
	require.NoError(t, binding.YAML.BindBody(raw, &doc))
	item, ok := doc.Paths[path]
	require.True(t, ok, "path %s is missing", path)
	return item.Get
}

// TestMetricsDescription_MatchesServer compares what the API reference says
// about /metrics with the server: open without configured authentication, 401
// and 403 only with it.
func TestMetricsDescription_MatchesServer(t *testing.T) {
	metrics := openAPIGetOf(t, "/metrics")
	assert.Contains(t, metrics.Description, "without an auth section they allow every request")
	assert.Contains(t, metrics.Description, "the TLS handshake asks for one on every path, also when the metrics are public")
	assert.Contains(t, metrics.Responses["401"].Description, "only when the server has authentication configured")
	assert.Contains(t, metrics.Responses["403"].Description, "only when the server has authorization configured")

	get := func(config *ServerConfig) int {
		config.Mode = gin.TestMode
		w := httptest.NewRecorder()
		newRESTServer(t, config).Router().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
		return w.Code
	}
	require.False(t, DefaultServerConfig().MetricsPublic)
	assert.Equal(t, http.StatusOK, get(DefaultServerConfig()))

	unauthenticated := DefaultServerConfig()
	unauthenticated.Authenticator = denyAllAuthenticator{}
	assert.Equal(t, http.StatusUnauthorized, get(unauthenticated))

	denied := DefaultServerConfig()
	denied.Authenticator = readerOnlyAuthenticator{}
	denied.Authorizer = adapters.NewRBACAuthorizer(map[string][]string{})
	assert.Equal(t, http.StatusForbidden, get(denied))
}

// TestMetricsPublic_MutualTLSStillNeedsClientCertificate serves public metrics
// with the TLS configuration of an mTLS listener: a client without a
// certificate gets no answer, one with a certificate gets the metrics.
func TestMetricsPublic_MutualTLSStillNeedsClientCertificate(t *testing.T) {
	certFile, keyFile, cleanup := createTestTLSFiles(t)
	defer cleanup()
	tlsConfig, err := (&adapters.TLSConfig{
		Mode:           adapters.TLSModeMutual,
		ServerCertFile: certFile,
		ServerKeyFile:  keyFile,
		ClientCAFile:   certFile,
		// The test certificate is not a client certificate, so the listener
		// asks for one without checking its use.
		ClientAuth: tls.RequireAnyClientCert,
	}).Build()
	require.NoError(t, err)

	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.MetricsPublic = true
	server := httptest.NewUnstartedServer(newRESTServer(t, config).Router())
	server.TLS = tlsConfig
	server.StartTLS()
	defer server.Close()

	get := func(certificates ...tls.Certificate) (int, error) {
		transport := &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true, // #nosec G402 -- test server with a self-signed certificate
			Certificates:       certificates,
		}}
		defer transport.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/metrics", http.NoBody)
		require.NoError(t, err)
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, nil
	}

	_, err = get()
	require.ErrorContains(t, err, "certificate required")

	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	require.NoError(t, err)
	code, err := get(certificate)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

// tagEncrypter stands for an authenticated cipher: its ciphertext is longer
// than the plaintext.
type tagEncrypter struct{}

const cipherTag = "sixteen-byte-tag"

func (tagEncrypter) Encrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(cipherTag), data)), nil
}

func (tagEncrypter) Decrypt(_ context.Context, data io.Reader) (io.ReadCloser, error) {
	raw, err := io.ReadAll(data)
	return io.NopCloser(bytes.NewReader(bytes.TrimPrefix(raw, []byte(cipherTag)))), err
}

func (tagEncrypter) Algorithm() string { return "tag" }
func (tagEncrypter) KeyID() string     { return "key-1" }

func (e tagEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (tagEncrypter) DefaultKeyID() string                            { return "key-1" }
func (tagEncrypter) Close() error                                    { return nil }

// TestGetObject_EncryptedLengthIsCiphertext shows the limit of the download
// check in docs/servers/api.md: with encryption at rest, Content-Length is the
// size of the ciphertext, so a complete body looks cut off to the client.
func TestGetObject_EncryptedLengthIsCiphertext(t *testing.T) {
	const plaintext = "the whole object"
	storage := local.New()
	require.NoError(t, storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	encrypted, ok := storage.(*local.Local)
	require.True(t, ok)
	encrypted.SetAtRestEncrypterFactory(tagEncrypter{})
	require.NoError(t, storage.PutWithMetadata(t.Context(), "report.txt", strings.NewReader(plaintext), &common.Metadata{}))

	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	initTestFacade(t, storage)
	rest, err := NewServer(storage, config)
	require.NoError(t, err)
	server := httptest.NewServer(rest.Router())
	defer server.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/objects/report.txt", http.NoBody)
	require.NoError(t, err)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int64(len(plaintext)+len(cipherTag)), resp.ContentLength)
	body, err := io.ReadAll(resp.Body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, plaintext, string(body))

	length := openAPIGetOf(t, "/objects/{key}").Responses["200"].Headers["Content-Length"].Description
	assert.Contains(t, length, "the size of the ciphertext")
	for _, name := range []string{"Metadata", "ObjectResponse"} {
		assert.Contains(t, openAPISchemaNamed(t, name).Properties["size"].Description, "the size of the ciphertext", name)
	}
	guide, err := os.ReadFile("../../../docs/servers/api.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "a complete download over REST or QUIC looks cut off")
}
