// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyCharacters matches a key that has only characters the server allows.
var keyCharacters = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

// checkKey refuses a key that the server could read as another key.
func checkKey(key string) error {
	if !keyCharacters.MatchString(key) {
		return fmt.Errorf("key %q is empty or has a character that is not allowed", key)
	}
	for _, component := range strings.Split(key, "/") {
		if component == "" || component == "." || component == ".." {
			return fmt.Errorf("key %q has the path component %q", key, component)
		}
	}
	return nil
}

// TestReadmeCheckKey_IsThisCode keeps the example in the guide and the function
// tested here the same.
func TestReadmeCheckKey_IsThisCode(t *testing.T) {
	source, err := os.ReadFile("readme_test.go")
	require.NoError(t, err)
	_, code, found := strings.Cut(string(source), "\nfunc checkKey(")
	require.True(t, found)
	code, _, found = strings.Cut(code, "\n}\n")
	require.True(t, found)

	guide, err := os.ReadFile("README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "\nfunc checkKey("+strings.ReplaceAll(code, "\t", "    ")+"\n}\n")
	assert.Contains(t, string(guide), "\nvar keyCharacters = regexp.MustCompile(`"+keyCharacters.String()+"`)\n")
}

func TestReadmeCheckKey_RefusesKeysTheServerReadsDifferently(t *testing.T) {
	for _, key := range []string{
		"default:report", "a:b", ":a", "a b", "a\\b", "a%2Fb", "caf\u00e9", "a\n", "a\x00b",
		"", ".", "..", "a/../b", "a/./b", "a//b", "/a", "a/b/",
	} {
		assert.Error(t, checkKey(key), "key %q", key)
	}
}

func TestReadmeCheckKey_AcceptsKeysOfTheServer(t *testing.T) {
	for _, key := range []string{"report", "a/b.txt", "a-b_c.D9", "a..b", ".hidden/x"} {
		assert.NoError(t, checkKey(key), "key %q", key)
	}
	// Every ASCII character. TestValidateKey_AllowedCharacters in pkg/validation
	// holds the server at the same set.
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./"
	for c := range rune(128) {
		key := "a" + string(c) + "b"
		assert.Equal(t, strings.ContainsRune(allowed, c), checkKey(key) == nil, "key %q", key)
	}
}

// headerRecorder answers every request and keeps the headers of the last one.
type headerRecorder struct{ last http.Header }

func (r *headerRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.last = req.Header.Clone()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("{}")),
		Request:    req,
	}, nil
}

// TestBackupGuide_QUICHeaders makes the calls of the backup agent's store with
// the QUIC client: the token and the tenant go out with an upload and a
// download only, as the guide of the agent says.
func TestBackupGuide_QUICHeaders(t *testing.T) {
	recorder := &headerRecorder{}
	client := &QUICClient{
		baseURL:    "https://objstore.example",
		httpClient: &http.Client{Transport: recorder},
		config:     &ClientConfig{Token: "token", TenantID: "acme"},
	}
	for name, tt := range map[string]struct {
		call func() error
		sent bool
	}{
		"put":    {func() error { _, err := client.Put(t.Context(), "a", []byte("x"), nil); return err }, true},
		"get":    {func() error { _, err := client.Get(t.Context(), "a"); return err }, true},
		"exists": {func() error { _, err := client.Exists(t.Context(), "a"); return err }, false},
		"list":   {func() error { _, err := client.List(t.Context(), &ListOptions{}); return err }, false},
		"delete": {func() error { return client.Delete(t.Context(), "a") }, false},
	} {
		recorder.last = nil
		require.NoError(t, tt.call(), name)
		require.NotNil(t, recorder.last, name)
		assert.Equal(t, tt.sent, recorder.last.Get("Authorization") != "", "%s: token", name)
		assert.Equal(t, tt.sent, recorder.last.Get("X-Tenant-ID") != "", "%s: tenant", name)
	}

	guide, err := os.ReadFile("../../../docs/backup-agent/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "with uploads and downloads only over `quic`")
	assert.Contains(t, string(guide), "**Do not use `quic` where a proxy or server depends on the token or the tenant.**")
	assert.NotContains(t, string(guide), "Tenant ID sent with each request")
}
