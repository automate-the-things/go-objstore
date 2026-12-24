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

package common

import (
	"context"
	"errors"
	"testing"
	"time"
)

// conditionalStorage records the condition each delete carried.
type conditionalStorage struct {
	Storage
	key, etag string
	modified  time.Time
}

func (c *conditionalStorage) DeleteIfUnmodified(_ context.Context, key string, lastModified time.Time) error {
	c.key, c.modified = key, lastModified
	return ErrObjectChanged
}

func (c *conditionalStorage) DeleteIfMatch(_ context.Context, key, etag string) error {
	c.key, c.etag = key, etag
	return ErrObjectChanged
}

// TestEncryptedStorage_ConditionalDelete: the wrapper passes a conditional
// delete to the storage it wraps, and refuses it where that storage has none.
func TestEncryptedStorage_ConditionalDelete(t *testing.T) {
	ctx := context.Background()
	modified := time.Unix(1700000000, 0)
	wrap := func(s Storage) *encryptedStorage {
		e, ok := NewEncryptedStorage(s, newKeyedFactory("keyA")).(*encryptedStorage)
		if !ok {
			t.Fatal("NewEncryptedStorage is not an *encryptedStorage")
		}
		return e
	}

	inner := &conditionalStorage{Storage: newMockUnderlyingStorage()}
	if err := wrap(inner).DeleteIfUnmodified(ctx, "a", modified); !errors.Is(err, ErrObjectChanged) || inner.key != "a" || !inner.modified.Equal(modified) {
		t.Errorf("DeleteIfUnmodified = %v, underlying got %q %v", err, inner.key, inner.modified)
	}
	if err := wrap(inner).DeleteIfMatch(ctx, "b", `"e"`); !errors.Is(err, ErrObjectChanged) || inner.key != "b" || inner.etag != `"e"` {
		t.Errorf("DeleteIfMatch = %v, underlying got %q %q", err, inner.key, inner.etag)
	}

	plain := wrap(newMockUnderlyingStorage())
	if err := plain.DeleteIfUnmodified(ctx, "a", modified); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("DeleteIfUnmodified without support = %v, want ErrUnsupported", err)
	}
	if err := plain.DeleteIfMatch(ctx, "a", `"e"`); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("DeleteIfMatch without support = %v, want ErrUnsupported", err)
	}
}
