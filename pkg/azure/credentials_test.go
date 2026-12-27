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

//go:build azureblob

package azure

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-pipeline-go/pipeline"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-storage-blob-go/azblob"
	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var credSettings = map[string]string{"accountName": "acct", "containerName": "c"}

func credHandle(t *testing.T, material string) enclave.ByteAccess {
	t.Helper()
	h, err := enclave.NewMemory([]byte(material))
	if err != nil {
		t.Fatalf("NewMemory: %v", err)
	}
	t.Cleanup(func() { _ = h.Destroy() })
	return h
}

// splitKey moves a table-driven accountKey entry out of the settings map and
// into a credential handle, the only place Configure accepts it.
func splitKey(t *testing.T, in map[string]string) (map[string]string, common.Credentials) {
	t.Helper()
	out := make(map[string]string, len(in))
	var creds common.Credentials
	for k, v := range in {
		if k == "accountKey" {
			creds.Secret = credHandle(t, v)
			continue
		}
		out[k] = v
	}
	return out, creds
}

func TestConfigureRejectsCredentialInSettings(t *testing.T) {
	for _, k := range []string{"accountKey", "account_key", "sasToken", "accessKey"} {
		settings := map[string]string{"accountName": "acct", "containerName": "c", k: "dGVzdC1rZXk="}
		if err := New().Configure(settings, credHandle2(t)); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("Configure with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
		if _, err := NewManager(settings, credHandle2(t)); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("NewManager with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
	}
}

// credHandle2 is a usable account key, so a rejection can only come from the
// settings map.
func credHandle2(t *testing.T) common.Credentials {
	t.Helper()
	return common.Credentials{Secret: credHandle(t, "dGVzdC1rZXk=")}
}

func TestConfigureFailsClosedOnUnusableHandle(t *testing.T) {
	destroyed := credHandle(t, "dGVzdC1rZXk=")
	if err := destroyed.Destroy(); err != nil {
		t.Fatalf("Destroy: %v", err)
	}

	a := New()
	err := a.Configure(credSettings, common.Credentials{Secret: destroyed})
	var unavailable *common.CredentialUnavailableError
	if !errors.As(err, &unavailable) || !errors.Is(err, enclave.ErrEnclaveDestroyed) {
		t.Fatalf("err = %v, want *CredentialUnavailableError wrapping ErrEnclaveDestroyed", err)
	}
	if a.(*Azure).sharedKey != nil {
		t.Error("backend configured despite an unusable credential")
	}
}

// tokenSource is a credential chain that gives the tokens of get.
type tokenSource struct {
	get    func() (azcore.AccessToken, error)
	calls  int
	scopes []string
}

func (s *tokenSource) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	s.calls++
	s.scopes = o.Scopes
	return s.get()
}

func validToken() (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "tok", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// useChain replaces the credential chain of the SDK.
func useChain(t *testing.T, get func() (azcore.AccessToken, error)) *tokenSource {
	t.Helper()
	src := &tokenSource{get: get}
	old := azureNewChainCredential
	azureNewChainCredential = func() (azcore.TokenCredential, error) { return src, nil }
	t.Cleanup(func() { azureNewChainCredential = old })
	return src
}

// captureRequests answers every request of the backends configured next and
// returns the Authorization headers that were sent.
func captureRequests(t *testing.T) *[]string {
	t.Helper()
	var sent []string
	old := azureNewPipeline
	azureNewPipeline = func(c azblob.Credential, o azblob.PipelineOptions) pipeline.Pipeline {
		o.HTTPSender = pipeline.FactoryFunc(func(pipeline.Policy, *pipeline.PolicyOptions) pipeline.PolicyFunc {
			return func(_ context.Context, r pipeline.Request) (pipeline.Response, error) {
				sent = append(sent, r.Header.Get("Authorization"))
				return pipeline.NewHTTPResponse(&http.Response{
					StatusCode: http.StatusCreated, Header: http.Header{}, Body: http.NoBody, Request: r.Request,
				}), nil
			}
		})
		return azblob.NewPipeline(c, o)
	}
	t.Cleanup(func() { azureNewPipeline = old })
	return &sent
}

func TestConfigureWithoutKeyUsesTheChain(t *testing.T) {
	src := useChain(t, validToken)
	sent := captureRequests(t)

	a := &Azure{}
	if err := a.Configure(credSettings, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if a.sharedKey != nil || src.calls != 1 || len(src.scopes) != 1 || src.scopes[0] != storageScope {
		t.Errorf("shared key %v, %d token requests, scopes %v", a.sharedKey, src.calls, src.scopes)
	}
	if err := a.Put("k", strings.NewReader("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	m, err := NewManager(map[string]string{"accountName": "acct"}, noCreds)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := m.CreateBucket(context.Background(), "bucket"); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if len(*sent) < 2 {
		t.Fatalf("%d requests", len(*sent))
	}
	for _, h := range *sent {
		if h != "Bearer tok" {
			t.Errorf("Authorization = %q", h)
		}
	}
}

func TestConfigureWithKeyDoesNotAskTheChain(t *testing.T) {
	src := useChain(t, validToken)
	sent := captureRequests(t)
	settings := map[string]string{"accountName": "acct", "containerName": "c", "endpoint": "http://127.0.0.1:10000/acct"}

	a := &Azure{}
	if err := a.Configure(settings, credHandle2(t)); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := a.Put("k", strings.NewReader("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if src.calls != 0 || len(*sent) == 0 || !strings.HasPrefix((*sent)[0], "SharedKey acct:") {
		t.Errorf("%d token requests, sent %v", src.calls, *sent)
	}
}

func TestConfigureUnusableHandleDoesNotAskTheChain(t *testing.T) {
	src := useChain(t, validToken)
	destroyed := credHandle(t, "dGVzdC1rZXk=")
	if err := destroyed.Destroy(); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	for name, creds := range map[string]common.Credentials{"secret": {Secret: destroyed}, "key": {Key: destroyed}} {
		if err := New().Configure(credSettings, creds); !errors.Is(err, enclave.ErrEnclaveDestroyed) {
			t.Errorf("%s: err = %v, want ErrEnclaveDestroyed", name, err)
		}
	}
	if src.calls != 0 {
		t.Errorf("the chain was asked %d times", src.calls)
	}
}

func TestConfigureWithoutKeyFailures(t *testing.T) {
	boom := errors.New("boom")
	src := useChain(t, func() (azcore.AccessToken, error) { return azcore.AccessToken{}, boom })
	if err := New().Configure(credSettings, noCreds); !errors.Is(err, boom) {
		t.Errorf("no token: err = %v, want boom", err)
	}

	src.get = func() (azcore.AccessToken, error) {
		return azcore.AccessToken{Token: "old", ExpiresOn: time.Now().Add(-time.Second)}, nil
	}
	if err := New().Configure(credSettings, noCreds); err == nil {
		t.Error("an ended token was accepted")
	}

	src.calls = 0
	if err := New().Configure(map[string]string{"containerName": "c"}, noCreds); !errors.Is(err, common.ErrAccountNotSet) {
		t.Errorf("no account: err = %v, want ErrAccountNotSet", err)
	}
	plain := map[string]string{"accountName": "acct", "containerName": "c", "endpoint": "http://127.0.0.1:10000/acct"}
	if err := New().Configure(plain, noCreds); !errors.Is(err, common.ErrInvalidArgument) || !strings.Contains(err.Error(), "https") {
		t.Errorf("http endpoint: err = %v, want ErrInvalidArgument naming https", err)
	}
	if src.calls != 0 {
		t.Errorf("a refused configuration asked for %d tokens", src.calls)
	}

	azureNewChainCredential = func() (azcore.TokenCredential, error) { return nil, boom }
	if err := New().Configure(credSettings, noCreds); !errors.Is(err, boom) {
		t.Errorf("no chain: err = %v, want boom", err)
	}
}

func TestChainTokenRenewal(t *testing.T) {
	boom := errors.New("boom")
	src := &tokenSource{get: validToken}
	token := &chainToken{source: src}
	cred := azblob.NewTokenCredential("", nil)

	if wait := token.renew(cred); wait <= tokenRetry || wait > time.Hour-tokenMargin {
		t.Errorf("wait after a token of one hour = %v", wait)
	}

	// While the token is valid a failed renewal only comes again soon.
	src.get = func() (azcore.AccessToken, error) { return azcore.AccessToken{}, boom }
	if wait := token.renew(cred); wait != tokenRetry {
		t.Errorf("wait after a failure = %v", wait)
	}
	if err := token.check(); err != nil || cred.Token() != "tok" {
		t.Errorf("valid token after a failure: %q, %v", cred.Token(), err)
	}

	// Once it has ended no request is sent, and the error says why.
	reached := false
	next := pipeline.PolicyFunc(func(context.Context, pipeline.Request) (pipeline.Response, error) {
		reached = true
		return nil, nil
	})
	send := func() error {
		u, err := url.Parse("https://acct.blob.core.windows.net/c")
		if err != nil {
			t.Fatal(err)
		}
		req, err := pipeline.NewRequest(http.MethodGet, *u, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = chainCredential{TokenCredential: cred, token: token}.New(next, nil).Do(context.Background(), req)
		return err
	}
	token.expires = time.Now().Add(-time.Second)
	if err := send(); !errors.Is(err, boom) || reached {
		t.Errorf("ended token: err = %v, request sent = %v", err, reached)
	}
	token.err = nil
	if err := send(); !errors.Is(err, errTokenEnded) || reached {
		t.Errorf("ended token without a failure: err = %v, request sent = %v", err, reached)
	}

	// A source that answers with no usable token is a failure too.
	src.get = func() (azcore.AccessToken, error) { return azcore.AccessToken{}, nil }
	if wait := token.renew(cred); wait != tokenRetry {
		t.Errorf("wait after an empty token = %v", wait)
	}
	if err := send(); !errors.Is(err, errNoValidToken) || reached {
		t.Errorf("empty token: err = %v, request sent = %v", err, reached)
	}

	src.get = func() (azcore.AccessToken, error) {
		return azcore.AccessToken{Token: "new", ExpiresOn: time.Now().Add(time.Minute)}, nil
	}
	if wait := token.renew(cred); wait != tokenRetry || cred.Token() != "new" {
		t.Errorf("short token: wait = %v, token = %q", wait, cred.Token())
	}
	if err := send(); err != nil || !reached {
		t.Errorf("renewed token: err = %v, request sent = %v", err, reached)
	}
}

func TestMultipartNeedsTheSharedKey(t *testing.T) {
	useChain(t, validToken)
	sent := captureRequests(t)
	ctx := context.Background()

	a := &Azure{}
	if err := a.Configure(credSettings, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	fromAccount := &Azure{container: a.account.Container("other")}
	for name, b := range map[string]*Azure{"configured": a, "from the account": fromAccount} {
		if _, err := b.InitiateMultipartUpload(ctx, "k", nil); !errors.Is(err, errNeedsSharedKey) || !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("%s: initiate = %v, want errNeedsSharedKey", name, err)
		}
		// An upload that a backend with the key started is not completed here.
		if err := b.publish(ctx, b.container.(sourceAPI), "k", "staging", "id", 1, azblob.BlobHTTPHeaders{}, nil); !errors.Is(err, errNeedsSharedKey) {
			t.Errorf("%s: publish = %v, want errNeedsSharedKey", name, err)
		}
	}
	if len(*sent) != 0 {
		t.Errorf("%d requests were sent", len(*sent))
	}
}

func TestConfigureWithHandle(t *testing.T) {
	a := New()
	key := credHandle(t, "dGVzdC1rZXk=")
	if err := a.Configure(credSettings, common.Credentials{Secret: key}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if a.(*Azure).sharedKey == nil {
		t.Fatal("backend not configured")
	}
	if held, err := key.EqualTo([]byte("dGVzdC1rZXk=")); err != nil || !held {
		t.Errorf("handle after Configure: held = %v, err = %v", held, err)
	}
}
