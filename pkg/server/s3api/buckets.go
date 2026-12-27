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

package s3api

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	s3Namespace = "http://s3.amazonaws.com/doc/2006-03-01/"

	// maxBucketConfig bounds the body of CreateBucket.
	maxBucketConfig = 64 << 10

	// timeFormat is how S3 writes a time in XML.
	timeFormat = "2006-01-02T15:04:05.000Z"
)

var (
	errBadManager    = errors.New("s3api: Config.Buckets returned no manager, or one that is not comparable")
	errHandlerClosed = errors.New("s3api: handler is closed")
)

// storeKey names one bucket of one manager.
type storeKey struct {
	manager common.BucketManager
	bucket  string
}

// storeEntry is the place of one store in the cache. mu is held while the
// store is opened, so a bucket is opened once however many requests wait.
type storeEntry struct {
	mu    sync.Mutex
	store common.Storage
	dead  bool // out of the cache; look the key up again
}

// storeCache keeps one Storage per manager and bucket. A provider may open a
// directory on each call of Bucket, and an upload belongs to the Storage that
// began it.
type storeCache struct {
	mu      sync.Mutex
	entries map[storeKey]*storeEntry
	closed  bool
}

func (c *storeCache) entry(key storeKey) (*storeEntry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errHandlerClosed
	}
	e, ok := c.entries[key]
	if !ok {
		e = &storeEntry{}
		if c.entries == nil {
			c.entries = make(map[storeKey]*storeEntry)
		}
		c.entries[key] = e
	}
	return e, nil
}

func (c *storeCache) get(ctx context.Context, key storeKey) (common.Storage, error) {
	for {
		e, err := c.entry(key)
		if err != nil {
			return nil, err
		}
		store, ok, err := e.open(ctx, key)
		if err != nil {
			c.forget(key, e)
			return nil, err
		}
		if ok {
			return store, nil
		}
	}
}

// open returns the store of e, opening it for the first caller. It reports
// false when e left the cache in the meantime.
func (e *storeEntry) open(ctx context.Context, key storeKey) (common.Storage, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dead {
		return nil, false, nil
	}
	if e.store == nil {
		store, err := key.manager.Bucket(ctx, key.bucket)
		if err != nil {
			e.dead = true
			return nil, false, err
		}
		e.store = store
	}
	return e.store, true, nil
}

// forget removes e, unless its place was taken already.
func (c *storeCache) forget(key storeKey, e *storeEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == e {
		delete(c.entries, key)
	}
}

// opened returns the entry of key if its store is open. It waits for one that
// is being opened.
func (c *storeCache) opened(key storeKey) *storeEntry {
	c.mu.Lock()
	e := c.entries[key]
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.store == nil {
		return nil
	}
	return e
}

// drop removes and closes the store of key. It waits for one that is being
// opened, so no store opened before a bucket was deleted stays behind.
func (c *storeCache) drop(key storeKey) error {
	c.mu.Lock()
	e := c.entries[key]
	delete(c.entries, key)
	c.mu.Unlock()
	if e == nil {
		return nil
	}
	return e.close()
}

func (e *storeEntry) close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dead = true
	store := e.store
	e.store = nil
	switch s := store.(type) {
	case io.Closer:
		return s.Close()
	case interface{ Close() }: // *local.Local
		s.Close()
	}
	return nil
}

func (c *storeCache) close() error {
	c.mu.Lock()
	entries := c.entries
	c.entries, c.closed = nil, true
	c.mu.Unlock()
	var errs []error
	for _, e := range entries {
		errs = append(errs, e.close())
	}
	return errors.Join(errs...)
}

// manager returns the bucket manager of the principal.
func (h *Handler) manager(req *request) (common.BucketManager, error) {
	m, err := h.buckets(req.r.Context(), req.principal)
	if err != nil {
		return nil, err
	}
	// The manager is a map key in the cache.
	if m == nil || !reflect.ValueOf(m).Comparable() {
		return nil, errBadManager
	}
	return m, nil
}

// withStore runs fn on the store of the bucket that req names. A store whose
// bucket turns out to be gone is dropped.
func (h *Handler) withStore(req *request, fn func(common.Storage) error) error {
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	if err = common.ValidateBucketName(req.bucket); err != nil {
		return err
	}
	key := storeKey{m, req.bucket}
	store, err := h.stores.get(req.r.Context(), key)
	if err != nil {
		return err
	}
	if err = fn(store); errors.Is(err, common.ErrBucketNotFound) {
		h.dropStore(req.r.Context(), key)
	}
	return err
}

func (h *Handler) dropStore(ctx context.Context, key storeKey) {
	h.logClose(ctx, key, h.stores.drop(key))
}

func (h *Handler) logClose(ctx context.Context, key storeKey, err error) {
	if err != nil {
		h.logger.Warn(ctx, "s3api: close bucket store",
			adapters.Field{Key: "bucket", Value: key.bucket},
			errorField(err))
	}
}

type bucketConfig struct {
	XMLName  xml.Name   `xml:"CreateBucketConfiguration"`
	Location string     `xml:"LocationConstraint"`
	Other    []struct{} `xml:",any"`
}

// checkBucketConfig reads the body of CreateBucket.
func (h *Handler) checkBucketConfig(body io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(body, maxBucketConfig+1))
	if err != nil {
		return err
	}
	if len(data) > maxBucketConfig {
		return errMalformedXML
	}
	if len(data) == 0 {
		return nil
	}
	var cfg bucketConfig
	if err := xml.Unmarshal(data, &cfg); err != nil {
		return errMalformedXML
	}
	if len(cfg.Other) > 0 {
		return errNotImplemented
	}
	if location := strings.TrimSpace(cfg.Location); location != "" && location != h.region {
		return errInvalidLocation
	}
	return nil
}

func (h *Handler) createBucket(req *request) error {
	if err := refuseWeakChecksum(req.r.Header); err != nil {
		return err
	}
	if strings.EqualFold(req.r.Header.Get("X-Amz-Bucket-Object-Lock-Enabled"), "true") {
		return errNotImplemented
	}
	if err := h.checkBucketConfig(req.body); err != nil {
		return err
	}
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	// A store that is open before the bucket is created belongs to an earlier
	// bucket of this name, which was deleted elsewhere. One that another request
	// opens once the bucket is there stays.
	key := storeKey{m, req.bucket}
	stale := h.stores.opened(key)
	if err := m.CreateBucket(req.r.Context(), req.bucket); err != nil {
		return err
	}
	if stale != nil {
		h.stores.forget(key, stale)
		h.logClose(req.r.Context(), key, stale.close())
	}
	req.w.Header().Set("Location", "/"+req.bucket)
	req.w.Header().Set("Content-Length", "0")
	req.w.WriteHeader(http.StatusOK)
	return nil
}

func (h *Handler) headBucket(req *request) error {
	return h.withStore(req, func(common.Storage) error {
		req.w.Header().Set("X-Amz-Bucket-Region", h.region)
		req.w.WriteHeader(http.StatusOK)
		return nil
	})
}

type locationBody struct {
	XMLName xml.Name `xml:"LocationConstraint"`
	Xmlns   string   `xml:"xmlns,attr"`
	Region  string   `xml:",chardata"`
}

func (h *Handler) bucketLocation(req *request) error {
	return h.withStore(req, func(common.Storage) error {
		body := locationBody{Xmlns: s3Namespace, Region: h.region}
		if h.region == "us-east-1" { // S3 answers the empty element for it
			body.Region = ""
		}
		h.writeXML(req.w, req.r, http.StatusOK, body)
		return nil
	})
}

func (h *Handler) deleteBucket(req *request) error {
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	err = m.DeleteBucket(req.r.Context(), req.bucket)
	if err == nil || errors.Is(err, common.ErrBucketNotFound) {
		h.dropStore(req.r.Context(), storeKey{m, req.bucket})
	}
	if err != nil {
		return err
	}
	req.w.WriteHeader(http.StatusNoContent)
	return nil
}

type listBucketsBody struct {
	XMLName xml.Name     `xml:"ListAllMyBucketsResult"`
	Xmlns   string       `xml:"xmlns,attr"`
	Owner   ownerBody    `xml:"Owner"`
	Buckets []bucketBody `xml:"Buckets>Bucket"`
}

type ownerBody struct {
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName"`
}

type bucketBody struct {
	Name    string `xml:"Name"`
	Created string `xml:"CreationDate,omitempty"`
}

func (h *Handler) listBuckets(req *request) error {
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	infos, err := m.ListBuckets(req.r.Context())
	if err != nil {
		return err
	}
	body := listBucketsBody{Xmlns: s3Namespace, Owner: ownerBody{req.principal.ID, req.principal.Name}}
	for _, info := range infos {
		b := bucketBody{Name: info.Name}
		if !info.Created.IsZero() {
			b.Created = formatTime(info.Created)
		}
		body.Buckets = append(body.Buckets, b)
	}
	h.writeXML(req.w, req.r, http.StatusOK, body)
	return nil
}

func formatTime(t time.Time) string { return t.UTC().Format(timeFormat) }
