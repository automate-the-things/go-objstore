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
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/cli"
	"github.com/jeremyhahn/go-objstore/pkg/cli/client"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
	"github.com/jeremyhahn/go-objstore/pkg/server/quic"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
	"github.com/jeremyhahn/go-objstore/pkg/validation"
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

// TestGuides_BackupAgentQUICHeaders holds what the backup agent's guide says of
// the token and the tenant over QUIC. TestBackupGuide_QUICHeaders in api/sdks/go
// makes the calls.
func TestGuides_BackupAgentQUICHeaders(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/backup-agent/README.md")
	require.NoError(t, err)
	guide := string(raw)
	assert.Contains(t, guide, "with uploads and downloads only over `quic`")
	assert.Contains(t, guide, "**Do not use `quic` where a proxy or server depends on the token or the tenant.**")
	assert.NotContains(t, guide, "Tenant ID sent with each request")
}

// TestGuides_SDKKeyRules compares the key rules of the SDK page with the
// server's validation, and looks for the link to them in the guides that do not
// repeat them.
func TestGuides_SDKKeyRules(t *testing.T) {
	raw, err := os.ReadFile("../../../api/sdks/README.md")
	require.NoError(t, err)
	_, rules, found := strings.Cut(string(raw), "\n## Check keys\n")
	require.True(t, found, "the SDK page has no key rules")
	rules, _, _ = strings.Cut(rules, "\n## ")
	assert.Contains(t, rules, "**Check every key before you pass it to an object call**")

	assert.Contains(t, rules, "at most 1024 bytes")
	require.NoError(t, validation.ValidateKey(strings.Repeat("a", 1024)))
	require.Error(t, validation.ValidateKey(strings.Repeat("a", 1025)))
	assert.Contains(t, rules, "only the characters `a-z`, `A-Z`, `0-9`, `-`, `_`, `.` and `/`")
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./"
	for c := range rune(128) {
		key := "a" + string(c) + "b"
		assert.Equal(t, strings.ContainsRune(allowed, c), validation.ValidateKey(key) == nil, "key %q", key)
	}
	assert.Contains(t, rules, "no `..` path component")
	require.Error(t, validation.ValidateKey("a/../b"))

	for _, sdk := range []string{"rust", "typescript", "csharp"} {
		guide, err := os.ReadFile("../../../api/sdks/" + sdk + "/README.md")
		require.NoError(t, err)
		assert.Contains(t, string(guide), "**Check every key before you pass it to an object call.** The rules are in [Check keys](../README.md#check-keys).", sdk)
	}
}

var (
	markdownLink    = regexp.MustCompile(`\]\(([^()\s]+)\)`)
	markdownHeading = regexp.MustCompile(`(?m)^#+ +(.+?) *$`)
	notInAnchor     = regexp.MustCompile(`[^a-z0-9 _-]`)
)

// TestGuides_LinksResolve follows the relative links of the SDK pages, the
// encryption guide and the specification to a file or directory, and to the heading a link
// names.
func TestGuides_LinksResolve(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	for _, page := range []string{
		"api/sdks/README.md", "api/sdks/rust/README.md", "api/sdks/typescript/README.md", "api/sdks/csharp/README.md",
		"docs/encryption/engineering.md", "docs/SPEC.md",
	} {
		raw, err := os.ReadFile(filepath.Join(root, page))
		require.NoError(t, err)
		for _, link := range markdownLink.FindAllStringSubmatch(string(raw), -1) {
			if strings.Contains(link[1], "://") {
				continue
			}
			target, anchor, _ := strings.Cut(link[1], "#")
			path := filepath.Join(root, page)
			if target != "" {
				path = filepath.Join(filepath.Dir(path), target)
			}
			_, err := os.Stat(path)
			if !assert.NoError(t, err, "%s links to %s", page, link[1]) || anchor == "" {
				continue
			}
			text, err := os.ReadFile(path)
			require.NoError(t, err)
			var anchors []string
			for _, heading := range markdownHeading.FindAllStringSubmatch(string(text), -1) {
				anchors = append(anchors, strings.ReplaceAll(notInAnchor.ReplaceAllString(strings.ToLower(heading[1]), ""), " ", "-"))
			}
			assert.Contains(t, anchors, anchor, "%s links to %s", page, link[1])
		}
	}
}

// policyRecorder is a gRPC server that keeps the last replication policy.
type policyRecorder struct {
	objstorepb.UnimplementedObjectStoreServer
	last *objstorepb.ReplicationPolicy
}

func (r *policyRecorder) AddReplicationPolicy(_ context.Context, req *objstorepb.AddReplicationPolicyRequest) (*objstorepb.AddReplicationPolicyResponse, error) {
	r.last = req.GetPolicy()
	return &objstorepb.AddReplicationPolicyResponse{Success: true}, nil
}

// TestGuides_EncryptionKeyIDs adds a policy with key IDs in the ways the
// encryption guide lists and looks for the IDs in the stored policy.
func TestGuides_EncryptionKeyIDs(t *testing.T) {
	const interval = 5 * time.Minute
	encryption := &common.EncryptionPolicy{Source: &common.EncryptionConfig{Enabled: true, Provider: "custom", DefaultKey: "key-1"}}
	add := func(config *client.Config) error {
		remote, err := client.NewClient(config)
		require.NoError(t, err)
		defer func() { _ = remote.Close() }()
		ctx := &cli.CommandContext{Client: remote}
		return ctx.AddReplicationPolicyCommand("cli", "local", "s3", nil, nil, "", interval, "transparent", "", "key-1", "")
	}

	// The REST API stores the block. It refuses the policy of the CLI, which
	// names the interval differently.
	storage := NewMockStorageWithReplication()
	router, _ := setupTestRouter(t, storage)
	require.Equal(t, http.StatusCreated, postReplicationPolicyTo(t, storage, map[string]any{
		"id": "api", "source_backend": "local", "destination_backend": "s3",
		"check_interval_seconds": 300, "encryption": encryption,
	}))
	assert.Equal(t, encryption, storage.replicationMgr.policies["api"].Encryption)
	server := httptest.NewServer(router)
	defer server.Close()
	require.ErrorContains(t, add(&client.Config{ServerURL: server.URL, Protocol: "rest"}), "CheckIntervalSeconds")
	assert.NotContains(t, storage.replicationMgr.policies, "cli")

	// The CLI sends the policy without the block over gRPC.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	recorder := &policyRecorder{}
	grpcServer := grpc.NewServer()
	objstorepb.RegisterObjectStoreServer(grpcServer, recorder)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	require.NoError(t, add(&client.Config{ServerURL: listener.Addr().String(), Protocol: "grpc"}))
	require.Equal(t, "cli", recorder.last.GetId())
	assert.Nil(t, recorder.last.GetEncryption())

	// Over QUIC the CLI sends the policy as JSON, with the interval in
	// nanoseconds where the server reads seconds.
	handler, err := quic.NewHandler("", 1<<20, time.Minute, time.Minute, adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator(), nil, nil)
	require.NoError(t, err)
	body, err := json.Marshal(common.ReplicationPolicy{
		ID: "quic", SourceBackend: "local", DestinationBackend: "s3", CheckInterval: interval, Encryption: encryption,
	})
	require.NoError(t, err)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/replication/policies", bytes.NewReader(body)))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, encryption, storage.replicationMgr.policies["quic"].Encryption)
	assert.NotEqual(t, interval, storage.replicationMgr.policies["quic"].CheckInterval)

	raw, err := os.ReadFile("../../../docs/encryption/engineering.md")
	require.NoError(t, err)
	guide := string(raw)
	assert.Contains(t, guide, "| `objstore replication add` over `grpc` | Not stored: the CLI leaves out `--backend-key`, `--source-dek` and `--dest-dek` |")
	assert.Contains(t, guide, "| `objstore replication add` over `rest` | Not stored: the server refuses the policy |")
	assert.Contains(t, guide, "| `objstore replication add` over `quic` | Stored, in a policy with a wrong check interval |")
	assert.Contains(t, guide, "To store the key IDs, send the policy to the [REST API](../replication/README.md#rest).")
}

// metadataKeeper leaves the caller's metadata as it is, as the cloud backends
// do. The local backend writes the stored size into it.
type metadataKeeper struct{ common.Storage }

func (k metadataKeeper) PutWithMetadata(ctx context.Context, key string, data io.Reader, _ *common.Metadata) error {
	return k.Storage.PutWithMetadata(ctx, key, data, nil)
}

// TestReplicationBytes_AreObjectSizes syncs an object of 11 bytes whose metadata
// states 4, and looks at the sizes that the reply and the status count.
func TestReplicationBytes_AreObjectSizes(t *testing.T) {
	factory.RegisterStorage("metadata-keeper", func(settings map[string]string, creds common.Credentials) (common.Storage, error) {
		storage := local.New()
		return metadataKeeper{storage}, storage.Configure(settings, creds)
	})
	for destination, size := range map[string]string{"local": "11", "metadata-keeper": "4"} {
		t.Run(destination, func(t *testing.T) {
			sourcePath, copyPath := t.TempDir(), t.TempDir()
			source := local.New()
			require.NoError(t, source.Configure(map[string]string{"path": sourcePath}, common.Credentials{}))
			require.NoError(t, source.PutWithContext(t.Context(), "a", strings.NewReader("data")))
			require.NoError(t, os.WriteFile(filepath.Join(sourcePath, "a"), []byte("longer data"), 0o600))
			manager, err := replication.NewPersistentReplicationManager(nil, filepath.Join(t.TempDir(), "policies.json"),
				time.Hour, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger(), replication.WithClientLocalBackends(true))
			require.NoError(t, err)
			require.NoError(t, manager.AddPolicy(common.ReplicationPolicy{
				ID: "to-dr", SourceBackend: "local", SourceSettings: map[string]string{"path": sourcePath},
				DestinationBackend: destination, DestinationSettings: map[string]string{"path": copyPath},
				CheckInterval: time.Hour, ReplicationMode: common.ReplicationModeTransparent, Enabled: true,
			}))
			router, _ := setupTestRouter(t, &managedStorage{NewMockStorageWithReplication(), manager})
			request := func(method, path, body string) string {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/replication/"+path, strings.NewReader(body)))
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				return w.Body.String()
			}
			assert.Contains(t, request(http.MethodPost, "trigger", `{"policy_id": "to-dr"}`), `"bytes_total":`+size+",")
			assert.Contains(t, request(http.MethodGet, "status/to-dr", ""), `"total_bytes_synced":`+size+",")
			copied, err := os.ReadFile(filepath.Join(copyPath, "a"))
			require.NoError(t, err)
			assert.Equal(t, "longer data", string(copied))
		})
	}

	for schema, field := range map[string]string{
		"SyncResultResponse":        "bytes_total",
		"ReplicationStatusResponse": "total_bytes_synced",
	} {
		assert.Contains(t, openAPISchemaNamed(t, schema).Properties[field].Description,
			"For a `local` or `memory` destination, the size is the number of bytes stored there. "+
				"For any other destination, it is the size in the metadata of the source object. "+
				"It is not a measure of the bytes transferred.", field)
	}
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
