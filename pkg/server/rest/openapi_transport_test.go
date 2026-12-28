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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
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

// newClientCertificate returns a certificate for client authentication and the
// file with the certificate that a server must trust to accept it.
func newClientCertificate(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "metrics client"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "client.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, path
}

// TestMetricsPublic_MutualTLSStillNeedsClientCertificate starts the REST server
// with public metrics and mutual TLS configured together. The authenticator
// refuses every request, so an answer shows that the metrics are public. Only
// the client with a trusted certificate gets one: the TLS handshake refuses a
// client without a certificate and one the server does not trust.
func TestMetricsPublic_MutualTLSStillNeedsClientCertificate(t *testing.T) {
	certFile, keyFile, cleanup := createTestTLSFiles(t)
	defer cleanup()
	trusted, clientCAFile := newClientCertificate(t)
	untrusted, _ := newClientCertificate(t)

	// The listener stays open and the server serves on it, so no other process
	// can take the port in between.
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()

	config := DefaultServerConfig()
	config.Mode = gin.TestMode
	config.MetricsPublic = true
	config.Authenticator = denyAllAuthenticator{}
	config.TLSConfig = &adapters.TLSConfig{
		Mode:           adapters.TLSModeMutual,
		ServerCertFile: certFile,
		ServerKeyFile:  keyFile,
		ClientCAFile:   clientCAFile,
		ClientAuth:     tls.RequireAndVerifyClientCert,
	}
	server := newRESTServer(t, config)
	server.httpServer.TLSConfig, err = config.TLSConfig.Build()
	require.NoError(t, err)
	stopped := make(chan error, 1)
	go func() { stopped <- server.httpServer.ServeTLS(listener, "", "") }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		assert.NoError(t, server.Shutdown(ctx))
		assert.ErrorIs(t, <-stopped, http.ErrServerClosed)
	}()

	serverCert, err := os.ReadFile(certFile)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(serverCert))
	get := func(path string, certificates ...tls.Certificate) (int, error) {
		transport := &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13,
			RootCAs:    roots,
			ServerName: "localhost",
			// Send the certificate also when the server does not name its issuer.
			GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
				if len(certificates) == 0 {
					return &tls.Certificate{}, nil
				}
				return &certificates[0], nil
			},
		}}
		defer transport.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+address+path, http.NoBody)
		require.NoError(t, err)
		resp, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, nil
	}

	// The listener accepts connections before the server serves them.
	code, err := get("/metrics", trusted)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
	code, err = get("/api/v1/objects", trusted)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, code)

	_, err = get("/metrics")
	require.Error(t, err, "a client without a certificate got an answer")
	_, err = get("/metrics", untrusted)
	require.Error(t, err, "a client with an untrusted certificate got an answer")
	// The two errors are refusals: the server still answers.
	code, err = get("/metrics", trusted)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
}

// TestGuides_CompleteMultipartUploadError makes the metadata of a completed
// upload impossible to save on the local backend: completion returns an error,
// the new bytes are there, and a second completion saves both.
func TestGuides_CompleteMultipartUploadError(t *testing.T) {
	dir := t.TempDir()
	storage := local.New()
	require.NoError(t, storage.Configure(map[string]string{"path": dir}, common.Credentials{}))
	uploader, ok := storage.(common.MultipartUploader)
	require.True(t, ok)
	uploadID, err := uploader.InitiateMultipartUpload(t.Context(), "video", &common.Metadata{ContentType: "video/mp4"})
	require.NoError(t, err)
	part, err := uploader.UploadPart(t.Context(), "video", uploadID, 1, strings.NewReader("new"), 3)
	require.NoError(t, err)
	parts := []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}

	blocker := filepath.Join(dir, "video"+common.MetadataSuffix)
	require.NoError(t, os.Mkdir(blocker, 0o700))
	require.Error(t, uploader.CompleteMultipartUpload(t.Context(), "video", uploadID, parts))
	stored, err := os.ReadFile(filepath.Join(dir, "video"))
	require.NoError(t, err)
	assert.Equal(t, "new", string(stored))

	require.NoError(t, os.Remove(blocker))
	_, err = storage.GetMetadata(t.Context(), "video")
	require.ErrorIs(t, err, common.ErrMetadataNotFound)
	require.NoError(t, uploader.CompleteMultipartUpload(t.Context(), "video", uploadID, parts))
	metadata, err := storage.GetMetadata(t.Context(), "video")
	require.NoError(t, err)
	assert.Equal(t, "video/mp4", metadata.ContentType)

	for _, path := range []string{"../../../docs/provider-multipart/README.md", "../../../docs/buckets/README.md"} {
		guide, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(guide), "makes the whole object appear, or nothing", path)
		assert.Contains(t, string(guide), "On `local`", path)
	}
}

// TestGuides_FileInfoFollowsTheHandle shows that the FileInfo of an open file
// changes with later calls on the handle, and that one from the filesystem does
// not.
func TestGuides_FileInfoFollowsTheHandle(t *testing.T) {
	storage := memory.New()
	require.NoError(t, storage.Put("a.txt", strings.NewReader("")))
	files := storagefs.New(storage)
	file, err := files.OpenFile("a.txt", os.O_RDWR, 0o600)
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	_, err = file.Write([]byte("data"))
	require.NoError(t, err)
	assert.Zero(t, info.Size(), "Write changed the FileInfo")
	require.NoError(t, file.Sync())
	assert.EqualValues(t, 4, info.Size())
	copied, err := files.Stat("a.txt")
	require.NoError(t, err)
	require.NoError(t, file.Truncate(2))
	assert.EqualValues(t, 2, info.Size())
	_, err = file.WriteAt([]byte("longer"), 0)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	assert.EqualValues(t, 6, info.Size())
	assert.EqualValues(t, 4, copied.Size())

	guide, err := os.ReadFile("../../../docs/storagefs/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "Do not read the `FileInfo` while another goroutine uses the handle")
}

// TestGuides_GoSDKAuthAndRetry holds what the Go SDK guide says of the calls
// that send the token and tenant over QUIC, and of the retries of PutStream.
func TestGuides_GoSDKAuthAndRetry(t *testing.T) {
	raw, err := os.ReadFile("../../../api/sdks/go/README.md")
	require.NoError(t, err)
	guide := string(raw)
	assert.Contains(t, guide, "| `Put`, `Get`, `PutStream`, `GetStream` | sent |")
	assert.Contains(t, guide, "| `Delete`, `List`, `Exists`, `GetMetadata`, `UpdateMetadata`, `Health` | not sent |")
	assert.Contains(t, guide, "`PutStream` sends the body with `Put`, and that `Put` follows the `Retry` setting")
	assert.NotContains(t, guide, "`GetStream` and `PutStream` are never retried")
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
