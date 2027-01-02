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

//go:build awss3

package s3

import (
	"context"
	"crypto/fips140"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/request"
	awss3 "github.com/aws/aws-sdk-go/service/s3"
	"github.com/aws/aws-sdk-go/service/s3/s3iface"
)

const createBucket = "bucket-one"

// objectRequest is one request as it arrived at an objectServer.
type objectRequest struct {
	method string
	header http.Header
	body   string
}

// objectServer is an S3 endpoint for one bucket, with path-style addresses. It
// records every request and honors If-None-Match: * on a put.
type objectServer struct {
	url string

	mu      sync.Mutex
	reqs    []objectRequest
	objects map[string]objectRequest
	status  int    // the answer to every put, when it is not zero
	onPut   func() // called before a put is answered

	// conflicts is the number of creates of a created key that get a 409, as
	// from a service that still works on the first one.
	conflicts int
}

func newObjectServer(t *testing.T) *objectServer {
	t.Helper()
	o := &objectServer{objects: map[string]objectRequest{}}
	srv := httptest.NewServer(o)
	t.Cleanup(srv.Close)
	o.url = srv.URL
	return o
}

func (o *objectServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the client stopped; the service stores nothing
	}
	req := objectRequest{method: r.Method, header: r.Header.Clone(), body: string(body)}
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"+createBucket), "/")

	o.mu.Lock()
	defer o.mu.Unlock()
	o.reqs = append(o.reqs, req)
	stored, found := o.objects[key]
	switch {
	case r.Method == http.MethodPut:
		if o.onPut != nil {
			o.onPut()
		}
		switch {
		case o.status != 0:
			w.WriteHeader(o.status)
		case found && o.conflicts > 0 && r.Header.Get("If-None-Match") == "*" && stored.header.Get("If-None-Match") == "*":
			o.conflicts--
			w.WriteHeader(http.StatusConflict)
		case found && r.Header.Get("If-None-Match") == "*":
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			o.objects[key] = req
		}
	case key == "":
		_, _ = fmt.Fprint(w, "<ListBucketResult>")
		for _, k := range slices.Sorted(maps.Keys(o.objects)) {
			_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", k)
		}
		_, _ = fmt.Fprint(w, "</ListBucketResult>")
	case !found:
		w.WriteHeader(http.StatusNotFound)
	default:
		// A nil value keeps net/http from guessing a content type.
		w.Header()["Content-Type"] = stored.header["Content-Type"]
		for name, values := range stored.header {
			if strings.HasPrefix(name, "X-Amz-Meta-") {
				w.Header()[name] = values
			}
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(stored.body)))
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, stored.body)
		}
	}
}

func (o *objectServer) requests() []objectRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.reqs)
}

// configured returns an S3 that the real Configure made from the settings of a
// bucket with static credentials, and extra.
func configured(t *testing.T, extra map[string]string) (*S3, error) {
	t.Helper()
	settings := map[string]string{"bucket": createBucket, "region": "us-east-1"}
	maps.Copy(settings, extra)
	s := &S3{}
	return s, s.Configure(settings, common.Credentials{Key: credHandle(t, "AKIDEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")})
}

// endpointStore returns an S3 for srv. stated is the value of
// ConditionalPutSetting; without one the setting is absent.
func endpointStore(t *testing.T, srv *objectServer, stated ...string) *S3 {
	t.Helper()
	settings := map[string]string{"endpoint": srv.url, "forcePathStyle": "true"}
	if len(stated) > 0 {
		settings[ConditionalPutSetting] = stated[0]
	}
	s, err := configured(t, settings)
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return s
}

// allowPlainPut lets PutWithMetadata of s run where MD5 is not available: the
// SDK adds a Content-MD5 to it.
func allowPlainPut(t *testing.T, s *S3) {
	t.Helper()
	client, ok := s.svc.(*awss3.S3)
	if !ok {
		t.Fatalf("svc is a %T", s.svc)
	}
	client.Config.S3DisableContentMD5Validation = aws.Bool(fips140.Enforced())
}

func TestConfigureConditionalPutSetting(t *testing.T) {
	for _, endpoint := range []string{"", "http://localhost:9000"} {
		t.Run("endpoint="+endpoint, func(t *testing.T) {
			if _, err := configured(t, map[string]string{"endpoint": endpoint}); err != nil {
				t.Errorf("setting absent: %v", err)
			}
			for _, value := range []string{"true", "false", ""} {
				if _, err := configured(t, map[string]string{"endpoint": endpoint, ConditionalPutSetting: value}); err != nil {
					t.Errorf("value %q: %v", value, err)
				}
			}
			for _, value := range []string{"TRUE", "1", "yes"} {
				_, err := configured(t, map[string]string{"endpoint": endpoint, ConditionalPutSetting: value})
				if !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("value %q: %v, want %v", value, err, common.ErrInvalidArgument)
					continue
				}
				if !strings.Contains(err.Error(), "endpointConditionalPut") || !strings.Contains(err.Error(), value) {
					t.Errorf("value %q: %q does not name the setting and the value", value, err)
				}
			}
		})
	}
}

func TestPutIfAbsentCustomEndpointRefused(t *testing.T) {
	for name, stated := range map[string][]string{"Absent": nil, "False": {"false"}} {
		t.Run(name, func(t *testing.T) {
			srv := newObjectServer(t)
			store := endpointStore(t, srv, stated...)
			allowPlainPut(t, store)
			ctx := context.Background()

			err := store.PutIfAbsent(ctx, "key", conditionaltest.UnreadReader(t), nil)
			if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), "endpointConditionalPut") {
				t.Errorf("PutIfAbsent = %v, want %v and the name of the setting", err, common.ErrNotSupported)
			}
			if reqs := srv.requests(); len(reqs) != 0 {
				t.Fatalf("the refused create sent %d requests", len(reqs))
			}

			if err := store.PutWithMetadata(ctx, "key", strings.NewReader("body"), nil); err != nil {
				t.Fatalf("PutWithMetadata: %v", err)
			}
			reqs := srv.requests()
			if len(reqs) != 1 || reqs[0].method != http.MethodPut || reqs[0].body != "body" {
				t.Fatalf("the plain put sent %+v, want one PUT with the body", reqs)
			}
			if got := reqs[0].header.Get("If-None-Match"); got != "" {
				t.Errorf("the plain put sent If-None-Match %q", got)
			}
		})
	}
}

func TestPutIfAbsentHeaderIsSigned(t *testing.T) {
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	md := &common.Metadata{ContentType: "text/a", ContentEncoding: "gzip", Custom: map[string]string{"owner": "a"}}
	if err := store.PutIfAbsent(context.Background(), "key", strings.NewReader("body"), md); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}

	reqs := srv.requests()
	if len(reqs) != 1 || reqs[0].method != http.MethodPut || reqs[0].body != "body" {
		t.Fatalf("requests = %+v, want one PUT with the body", reqs)
	}
	for name, want := range map[string]string{
		"If-None-Match":        "*",
		"Content-Type":         "text/a",
		"Content-Encoding":     "gzip",
		"X-Amz-Meta-Owner":     "a",
		"X-Amz-Content-Sha256": sha256Hex([]byte("body")),
	} {
		if got := reqs[0].header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	_, rest, _ := strings.Cut(reqs[0].header.Get("Authorization"), "SignedHeaders=")
	signed, _, _ := strings.Cut(rest, ",")
	if !slices.Contains(strings.Split(signed, ";"), "if-none-match") {
		t.Errorf("SignedHeaders = %q, want if-none-match among them", signed)
	}
}

// TestPutIfAbsentThroughManager checks that the store of a bucket keeps the
// statement its manager was made with.
func TestPutIfAbsentThroughManager(t *testing.T) {
	managedStore := func(t *testing.T, srv *objectServer, extra map[string]string) common.ConditionalPutter {
		t.Helper()
		settings := map[string]string{"region": "us-east-1", "endpoint": srv.url, "forcePathStyle": "true"}
		maps.Copy(settings, extra)
		manager, err := NewManager(settings, common.Credentials{Key: credHandle(t, "AKIDEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		store, err := manager.Bucket(context.Background(), createBucket)
		if err != nil {
			t.Fatalf("Bucket: %v", err)
		}
		creator, ok := store.(common.ConditionalPutter)
		if !ok {
			t.Fatalf("%T has no atomic create", store)
		}
		return creator
	}
	puts := func(srv *objectServer) []objectRequest {
		return slices.DeleteFunc(srv.requests(), func(r objectRequest) bool { return r.method != http.MethodPut })
	}

	t.Run("Stated", func(t *testing.T) {
		srv := newObjectServer(t)
		store := managedStore(t, srv, map[string]string{ConditionalPutSetting: "true"})
		if err := store.PutIfAbsent(context.Background(), "key", strings.NewReader("body"), nil); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		if got := puts(srv); len(got) != 1 || got[0].body != "body" || got[0].header.Get("If-None-Match") != "*" {
			t.Errorf("puts = %+v, want one with the body and If-None-Match: *", got)
		}
		err := store.PutIfAbsent(context.Background(), "key", strings.NewReader("other"), nil)
		if !errors.Is(err, common.ErrAlreadyExists) {
			t.Errorf("second PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
		}
	})

	t.Run("Unstated", func(t *testing.T) {
		srv := newObjectServer(t)
		err := managedStore(t, srv, nil).PutIfAbsent(context.Background(), "key", conditionaltest.UnreadReader(t), nil)
		if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), ConditionalPutSetting) {
			t.Errorf("PutIfAbsent = %v, want %v and the name of the setting", err, common.ErrNotSupported)
		}
		if got := puts(srv); len(got) != 0 {
			t.Errorf("the refused create sent %+v", got)
		}
	})

	t.Run("NoEndpoint", func(t *testing.T) {
		manager, err := NewManager(map[string]string{"region": "us-east-1"}, common.Credentials{})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		fake := &optionsS3{}
		manager.svc = fake
		store, err := manager.Bucket(context.Background(), createBucket)
		if err != nil {
			t.Fatalf("Bucket: %v", err)
		}
		if err := store.(common.ConditionalPutter).PutIfAbsent(context.Background(), "key", strings.NewReader("body"), nil); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		if len(fake.puts) != 1 {
			t.Errorf("PutObjectWithContext ran %d times, want once", len(fake.puts))
		}
	})
}

// optionsS3 records the request options of each put and has every bucket.
type optionsS3 struct {
	s3iface.S3API
	puts [][]request.Option
}

func (o *optionsS3) PutObjectWithContext(_ aws.Context, _ *awss3.PutObjectInput, opts ...request.Option) (*awss3.PutObjectOutput, error) {
	o.puts = append(o.puts, opts)
	return &awss3.PutObjectOutput{}, nil
}

func (*optionsS3) HeadBucketWithContext(aws.Context, *awss3.HeadBucketInput, ...request.Option) (*awss3.HeadBucketOutput, error) {
	return &awss3.HeadBucketOutput{}, nil
}

func TestPutIfAbsentNoEndpointNeedsNoStatement(t *testing.T) {
	for name, extra := range map[string]map[string]string{"Absent": nil, "False": {ConditionalPutSetting: "false"}} {
		t.Run(name, func(t *testing.T) {
			store, err := configured(t, extra)
			if err != nil {
				t.Fatalf("Configure: %v", err)
			}
			client := store.svc
			fake := &optionsS3{}
			store.svc = fake
			if err := store.PutIfAbsent(context.Background(), "key", strings.NewReader("body"), nil); err != nil {
				t.Fatalf("PutIfAbsent: %v", err)
			}
			if len(fake.puts) != 1 {
				t.Fatalf("PutObjectWithContext ran %d times, want once", len(fake.puts))
			}

			req, _ := client.PutObjectRequest(&awss3.PutObjectInput{Bucket: aws.String(createBucket), Key: aws.String("key")})
			req.ApplyOptions(fake.puts[0]...)
			if err := req.Build(); err != nil {
				t.Fatalf("Build: %v", err)
			}
			if got := req.HTTPRequest.Header.Get("If-None-Match"); got != "*" {
				t.Errorf("If-None-Match = %q, want *", got)
			}
		})
	}
}

func TestPutIfAbsentMapsStatus(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusPreconditionFailed: common.ErrAlreadyExists,
		http.StatusConflict:           common.ErrUnavailable,
		http.StatusNotImplemented:     common.ErrNotSupported,
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := newObjectServer(t)
			srv.status = status
			err := endpointStore(t, srv, "true").PutIfAbsent(context.Background(), "key", strings.NewReader("body"), nil)
			if !errors.Is(err, want) {
				t.Errorf("PutIfAbsent = %v, want %v", err, want)
			}
			if reqs := srv.requests(); len(reqs) != 1 {
				t.Errorf("the create sent %d requests, want one", len(reqs))
			}
		})
	}
	t.Run("Other", func(t *testing.T) {
		srv := newObjectServer(t)
		srv.status = http.StatusForbidden
		err := endpointStore(t, srv, "true").PutIfAbsent(context.Background(), "key", strings.NewReader("body"), nil)
		if err == nil || errors.Is(err, common.ErrAlreadyExists) || errors.Is(err, common.ErrUnavailable) || errors.Is(err, common.ErrNotSupported) {
			t.Errorf("PutIfAbsent = %v, want the error of the service", err)
		}
	})
}

// TestPutIfAbsentSuite runs the shared suite through the real client. Its
// stopped creates have bodies that cannot be rewound, and the endpoint answers
// some of the creates at once with a conflict.
func TestPutIfAbsentSuite(t *testing.T) {
	conditionaltest.Run(t, func(t *testing.T) common.Storage {
		srv := newObjectServer(t)
		srv.conflicts = 20
		store := endpointStore(t, srv, "true")
		allowPlainPut(t, store)
		return store
	}, conditionaltest.RetryUnavailable())
}

// TestPutIfAbsentTemporaryFile checks that no copy of a body stays behind.
func TestPutIfAbsentTemporaryFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	ctx := context.Background()

	if err := store.PutIfAbsent(ctx, "key", iotest.OneByteReader(strings.NewReader("streamed")), nil); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	if reqs := srv.requests(); len(reqs) != 1 || reqs[0].body != "streamed" {
		t.Errorf("requests = %+v, want one with the whole body", reqs)
	}
	if err := store.PutIfAbsent(ctx, "other", conditionaltest.FailingReader(10), nil); !errors.Is(err, conditionaltest.ErrReader) {
		t.Errorf("PutIfAbsent = %v, want %v", err, conditionaltest.ErrReader)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%d temporary files remain", len(entries))
	}
}

// endless counts the bytes it gives, and has no end.
type endless struct{ n int64 }

func (e *endless) Read(p []byte) (int, error) {
	e.n += int64(len(p))
	return len(p), nil
}

// panicReader gives one byte and then panics.
type panicReader struct{ read bool }

func (r *panicReader) Read(p []byte) (int, error) {
	if r.read {
		panic("reader")
	}
	r.read = true
	return copy(p, "x"), nil
}

// TestRewindableBodyLimit checks the bound of a copied body, and that the copy
// is removed whatever ends it.
func TestRewindableBodyLimit(t *testing.T) {
	const limit = 100_000
	noCopy := func(t *testing.T, dir string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%d temporary files remain", len(entries))
		}
	}
	tempDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		t.Setenv("TMPDIR", dir)
		return dir
	}
	onlyReader := func(size int) io.Reader {
		return struct{ io.Reader }{strings.NewReader(strings.Repeat("x", size))}
	}

	t.Run("AtLimit", func(t *testing.T) {
		dir := tempDir(t)
		body, release, err := rewindableBody(context.Background(), onlyReader(limit), limit)
		if err != nil {
			t.Fatalf("rewindableBody: %v", err)
		}
		if body.size != limit {
			t.Errorf("size = %d, want %d", body.size, limit)
		}
		release()
		noCopy(t, dir)
	})
	t.Run("OnePastLimit", func(t *testing.T) {
		dir := tempDir(t)
		if _, _, err := rewindableBody(context.Background(), onlyReader(limit+1), limit); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("err = %v, want %v", err, common.ErrInvalidArgument)
		}
		noCopy(t, dir)
	})
	t.Run("Endless", func(t *testing.T) {
		dir := tempDir(t)
		data := &endless{}
		if _, _, err := rewindableBody(context.Background(), data, limit); !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("err = %v, want %v", err, common.ErrInvalidArgument)
		}
		if data.n != limit+1 {
			t.Errorf("%d bytes were read, want %d", data.n, limit+1)
		}
		noCopy(t, dir)
	})
	t.Run("Cancelled", func(t *testing.T) {
		dir := tempDir(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := rewindableBody(ctx, onlyReader(1), limit); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want %v", err, context.Canceled)
		}
		noCopy(t, dir)
	})
	t.Run("Panic", func(t *testing.T) {
		dir := tempDir(t)
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the panic of the reader is lost")
				}
			}()
			_, _, _ = rewindableBody(context.Background(), &panicReader{}, limit)
		}()
		noCopy(t, dir)
	})
}

// tooLarge can seek, and says that it is one byte larger than one put takes.
type tooLarge struct{ *strings.Reader }

func (tooLarge) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		return maxPutSize + 1, nil
	}
	return offset, nil
}

func TestPutIfAbsentTooLarge(t *testing.T) {
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	err := store.PutIfAbsent(context.Background(), "key", tooLarge{strings.NewReader("body")}, nil)
	if !errors.Is(err, common.ErrInvalidArgument) || !strings.Contains(err.Error(), fmt.Sprint(int64(maxPutSize))) {
		t.Errorf("PutIfAbsent = %v, want %v and the limit", err, common.ErrInvalidArgument)
	}
	if reqs := srv.requests(); len(reqs) != 0 {
		t.Errorf("requests = %+v, want none", reqs)
	}
}

// failingSeekable seeks like its strings.Reader and fails every Read.
type failingSeekable struct{ *strings.Reader }

func (failingSeekable) Read([]byte) (int, error) { return 0, conditionaltest.ErrReader }

// WriteTo hides the one of strings.Reader, which would not fail.
func (failingSeekable) WriteTo(io.Writer) (int64, error) { return 0, conditionaltest.ErrReader }

func TestPutIfAbsentSeekableReaderFails(t *testing.T) {
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	err := store.PutIfAbsent(context.Background(), "key", failingSeekable{strings.NewReader("body")}, nil)
	if !errors.Is(err, conditionaltest.ErrReader) {
		t.Errorf("PutIfAbsent = %v, want %v", err, conditionaltest.ErrReader)
	}
	if len(srv.objects) != 0 {
		t.Errorf("objects = %v, want none", srv.objects)
	}
}

// errSeekBack is the error of a stuckAtEnd.
var errSeekBack = errors.New("seek back failed")

// stuckAtEnd reports its offsets, and then does not leave its end: a body that
// was measured cannot be read from its start.
type stuckAtEnd struct{ *strings.Reader }

func (r stuckAtEnd) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		return 0, errSeekBack
	}
	return r.Reader.Seek(offset, whence)
}

// TestPutIfAbsentSeekBackFails checks that a body that cannot go back to its
// start is refused, and not sent as what is left of it.
func TestPutIfAbsentSeekBackFails(t *testing.T) {
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	err := store.PutIfAbsent(context.Background(), "key", stuckAtEnd{strings.NewReader("body")}, nil)
	if !errors.Is(err, errSeekBack) {
		t.Errorf("PutIfAbsent = %v, want %v", err, errSeekBack)
	}
	_, err = store.UploadPart(context.Background(), "key", "upload", 1, stuckAtEnd{strings.NewReader("body")}, 4)
	if !errors.Is(err, errSeekBack) {
		t.Errorf("UploadPart = %v, want %v", err, errSeekBack)
	}
	if reqs := srv.requests(); len(reqs) != 0 {
		t.Errorf("requests = %+v, want none", reqs)
	}
}

func TestPutIfAbsentCancelledDuringRequest(t *testing.T) {
	srv := newObjectServer(t)
	store := endpointStore(t, srv, "true")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.status = http.StatusServiceUnavailable
	srv.onPut = cancel
	err := store.PutIfAbsent(ctx, "key", strings.NewReader("body"), nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("PutIfAbsent = %v, want %v", err, context.Canceled)
	}
}
