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

// storeEntry is the place of one bucket in the cache.
type storeEntry struct {
	// opening is held while the store is opened, so a bucket is opened once
	// however many requests wait.
	opening sync.Mutex

	// The mutex of the cache guards these. store is set with opening held too.
	store    common.Storage
	leases   int           // requests that use the store
	deleting bool          // a delete of the bucket holds the entry for itself
	gone     bool          // out of the cache; the last holder closes the store
	idle     chan struct{} // closed when nobody holds the entry; nil if nobody waits
}

// storeCache keeps one Storage per manager and bucket. A provider may open a
// directory on each call of Bucket, and an upload belongs to the Storage that
// began it.
//
// A request holds a lease on the entry of its bucket until it is done. A delete
// of the bucket holds the entry alone: an object that is still being stored
// must count when the manager looks whether the bucket is empty.
type storeCache struct {
	mu      sync.Mutex
	entries map[storeKey]*storeEntry
	closed  bool
}

// hold takes the entry of key: for a request, or alone for a delete. It waits
// until the entry is free for that, and ends with ctx. A waiting delete does
// not hold up other requests. Call release when done.
func (c *storeCache) hold(ctx context.Context, key storeKey, alone bool) (*storeEntry, error) {
	for {
		e, idle, err := c.tryHold(key, alone)
		if err != nil || idle == nil {
			return e, err
		}
		select {
		case <-idle:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// tryHold takes the entry of key, or returns what to wait for.
func (c *storeCache) tryHold(key storeKey, alone bool) (*storeEntry, <-chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, nil, errHandlerClosed
	}
	e, ok := c.entries[key]
	if !ok {
		e = &storeEntry{}
		if c.entries == nil {
			c.entries = make(map[storeKey]*storeEntry)
		}
		c.entries[key] = e
	}
	switch {
	case e.deleting, alone && e.leases > 0:
		if e.idle == nil {
			e.idle = make(chan struct{})
		}
		return nil, e.idle, nil
	case alone:
		e.deleting = true
	default:
		e.leases++
	}
	return e, nil, nil
}

// release ends one hold on e. gone says that the bucket no longer exists.
func (c *storeCache) release(key storeKey, e *storeEntry, gone bool) error {
	c.mu.Lock()
	if e.deleting {
		e.deleting = false
	} else {
		e.leases--
	}
	var store common.Storage
	if e.leases == 0 {
		if e.idle != nil {
			close(e.idle)
			e.idle = nil
		}
		gone = gone || e.store == nil // it never opened
		store = e.store
	}
	if gone {
		c.remove(key, e)
	}
	if !e.gone {
		store = nil
	}
	c.mu.Unlock()
	return closeStore(store)
}

// remove takes e out of the cache. The caller holds the mutex.
func (c *storeCache) remove(key storeKey, e *storeEntry) {
	e.gone = true
	if c.entries[key] == e {
		delete(c.entries, key)
	}
}

// drop takes e out of the cache. Its store is closed once nobody uses it.
func (c *storeCache) drop(key storeKey, e *storeEntry) error {
	c.mu.Lock()
	var store common.Storage
	if !e.gone && e.leases == 0 && !e.deleting {
		store = e.store
	}
	c.remove(key, e)
	c.mu.Unlock()
	return closeStore(store)
}

// open returns the store of e, which the caller holds.
func (c *storeCache) open(ctx context.Context, key storeKey, e *storeEntry) (common.Storage, error) {
	e.opening.Lock()
	defer e.opening.Unlock()
	if e.store != nil {
		return e.store, nil
	}
	store, err := key.manager.Bucket(ctx, key.bucket)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e.store = store
	return store, nil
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
	e.opening.Lock()
	defer e.opening.Unlock()
	if e.store == nil {
		return nil
	}
	return e
}

func closeStore(store common.Storage) error {
	switch s := store.(type) {
	case io.Closer:
		return s.Close()
	case interface{ Close() }: // *local.Local
		s.Close()
	}
	return nil
}

// close empties the cache. A store that is still in use is closed by the
// request that uses it.
func (c *storeCache) close() error {
	c.mu.Lock()
	entries := c.entries
	c.entries, c.closed = nil, true
	c.mu.Unlock()
	var errs []error
	for key, e := range entries {
		errs = append(errs, c.drop(key, e))
	}
	return errors.Join(errs...)
}

// expectedOwnerHeader names the account that must own the bucket.
const expectedOwnerHeader = amzPrefix + "Expected-Bucket-Owner"

// manager returns the bucket manager of the principal, which every call needs.
// It refuses a request that states who must own the bucket: nothing here checks
// that, and without the check the call could change the wrong bucket.
func (h *Handler) manager(req *request) (common.BucketManager, error) {
	if _, ok := req.r.Header[expectedOwnerHeader]; ok {
		return nil, errNotImplemented
	}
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
// bucket turns out to be gone is dropped. The bucket is not deleted through this
// handler before fn returns.
func (h *Handler) withStore(req *request, fn func(common.Storage) error) (err error) {
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	if err = common.ValidateBucketName(req.bucket); err != nil {
		return err
	}
	key := storeKey{m, req.bucket}
	ctx := req.r.Context()
	e, err := h.stores.hold(ctx, key, false)
	if err != nil {
		return err
	}
	// Deferred, since a response that breaks off panics.
	defer func() {
		h.logClose(ctx, key, h.stores.release(key, e, errors.Is(err, common.ErrBucketNotFound)))
	}()
	store, err := h.stores.open(ctx, key, e)
	if err != nil {
		return err
	}
	return fn(store)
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

// checkBucketConfig reads the body of CreateBucket, and verifies the checksum
// the request states for it.
func (h *Handler) checkBucketConfig(req *request) error {
	body, err := newVerifiedBody(req)
	if err != nil {
		return err
	}
	if req.length > maxBucketConfig {
		return errMalformedXML
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	var cfg bucketConfig
	if err := decodeXML(data, &cfg); err != nil {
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
	if err := h.checkBucketConfig(req); err != nil {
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
		h.logClose(req.r.Context(), key, h.stores.drop(key, stale))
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

func (h *Handler) deleteBucket(req *request) (err error) {
	m, err := h.manager(req)
	if err != nil {
		return err
	}
	key := storeKey{m, req.bucket}
	ctx := req.r.Context()
	e, err := h.stores.hold(ctx, key, true)
	if err != nil {
		return err
	}
	defer func() {
		gone := err == nil || errors.Is(err, common.ErrBucketNotFound)
		h.logClose(ctx, key, h.stores.release(key, e, gone))
	}()
	if err = m.DeleteBucket(ctx, req.bucket); err != nil {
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

// ownerOf returns the owner of the buckets that the principal of req works on.
func (h *Handler) ownerOf(req *request) (*ownerBody, error) {
	if h.owner == nil {
		return &ownerBody{DefaultOwner, DefaultOwner}, nil
	}
	owner, err := h.owner(req.r.Context(), req.principal)
	if err != nil {
		return nil, err
	}
	return &ownerBody{owner.ID, owner.DisplayName}, nil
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
	owner, err := h.ownerOf(req)
	if err != nil {
		return err
	}
	body := listBucketsBody{Xmlns: s3Namespace, Owner: *owner}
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
