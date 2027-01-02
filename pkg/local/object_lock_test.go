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

package local_test

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestMetadataIsOfCurrentObject checks that metadata which is the same before
// and after an object is opened describes that object, while the object is
// replaced all the time by a put and by a multipart upload.
func TestMetadataIsOfCurrentObject(t *testing.T) {
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatal(err)
	}
	uploader, ok := store.(common.MultipartUploader)
	if !ok {
		t.Fatal("the store takes no multipart upload")
	}
	put := func(body string) error {
		return store.PutWithMetadata(t.Context(), "key", strings.NewReader(body),
			&common.Metadata{Custom: map[string]string{"body": body}})
	}
	upload := func(body string) error {
		id, err := uploader.InitiateMultipartUpload(t.Context(), "key", &common.Metadata{Custom: map[string]string{"body": body}})
		if err != nil {
			return err
		}
		part, err := uploader.UploadPart(t.Context(), "key", id, 1, strings.NewReader(body), int64(len(body)))
		if err != nil {
			return err
		}
		return uploader.CompleteMultipartUpload(t.Context(), "key", id,
			[]common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
	}
	for name, write := range map[string]func(string) error{"put": put, "upload": upload} {
		t.Run(name, func(t *testing.T) {
			if err := write("body"); err != nil {
				t.Fatal(err)
			}
			var writer sync.WaitGroup
			done := make(chan struct{})
			writer.Go(func() {
				defer close(done)
				for i := range 100 {
					if err := write(fmt.Sprintf("body %d", i)); err != nil {
						t.Errorf("write: %v", err)
						return
					}
				}
			})
			for running := true; running; {
				select {
				case <-done:
					running = false
				default:
				}
				before, body, after, err := readVersion(t, store)
				if err != nil {
					t.Error(err)
					break
				}
				if before.ETag == after.ETag && body != before.Custom["body"] {
					t.Errorf("the metadata of %q describes an object with %q", before.Custom["body"], body)
					break
				}
			}
			writer.Wait()
		})
	}
}

// readVersion reads the metadata, the object and the metadata again.
func readVersion(t *testing.T, store common.Storage) (before *common.Metadata, body string, after *common.Metadata, err error) {
	t.Helper()
	if before, err = store.GetMetadata(t.Context(), "key"); err != nil {
		return nil, "", nil, err
	}
	object, err := store.GetWithContext(t.Context(), "key")
	if err != nil {
		return nil, "", nil, err
	}
	data, err := io.ReadAll(object)
	_ = object.Close()
	if err != nil {
		return nil, "", nil, err
	}
	after, err = store.GetMetadata(t.Context(), "key")
	return before, string(data), after, err
}

// readingBody uses the object while a put reads it.
type readingBody struct {
	io.Reader
	use func()
}

func (b *readingBody) Read(p []byte) (int, error) {
	b.use()
	return b.Reader.Read(p)
}

// TestPutDoesNotBlockWhileItReads checks that a put whose body is not there yet
// holds up no other use of its key.
func TestPutDoesNotBlockWhileItReads(t *testing.T) {
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatal(err)
	}
	if err := store.Put("key", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	body := &readingBody{Reader: strings.NewReader("new"), use: func() {
		if _, err := store.GetMetadata(t.Context(), "key"); err != nil {
			t.Errorf("GetMetadata: %v", err)
		}
		if err := store.UpdateMetadata(t.Context(), "key", nil); err != nil {
			t.Errorf("UpdateMetadata: %v", err)
		}
	}}
	if err := store.Put("key", body); err != nil {
		t.Fatal(err)
	}
}
