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

package sigv4

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// errKeyCleared reports a body read after its request ended.
var errKeyCleared = errors.New("sigv4: request has ended")

// signingKey is the key derived from a secret for one scope. It can be cleared
// while another goroutine still reads the body, so a mutex guards it.
type signingKey struct {
	mu      sync.Mutex
	key     [sha256.Size]byte
	cleared bool
}

// sign returns the HMAC of s.
func (k *signingKey) sign(s string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cleared {
		return nil, errKeyCleared
	}
	return hmacSHA256(k.key[:], s), nil
}

// clear wipes the key. It may be called more than once.
func (k *signingKey) clear() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.key[:])
	k.cleared = true
}

// deriveKey resolves the access key and derives the signing key of the scope.
// The secret is read inside WithBytes only, and no error carries it.
func (v *Verifier) deriveKey(ctx context.Context, auth *authentication) (*adapters.Principal, *signingKey, error) {
	principal, secret, err := v.Keys.ResolveAccessKey(ctx, auth.accessKeyID)
	if err != nil {
		return nil, nil, fmt.Errorf("sigv4: resolve access key: %w", err)
	}
	if principal == nil || secret == nil {
		return nil, nil, ErrUnknownAccessKey
	}
	key := &signingKey{}
	err = secret.WithBytes(func(b []byte) error {
		if len(b) == 0 {
			return ErrUnknownAccessKey
		}
		step := make([]byte, 0, len("AWS4")+len(b))
		step = append(append(step, "AWS4"...), b...)
		for _, part := range []string{auth.scopeDate, auth.scopeRegion, auth.scopeService, auth.scopeTerminator} {
			next := hmacSHA256(step, part)
			clear(step)
			step = next
		}
		copy(key.key[:], step)
		clear(step)
		return nil
	})
	if err != nil {
		key.clear()
		return nil, nil, fmt.Errorf("sigv4: read secret key: %w", err)
	}
	return principal, key, nil
}

func hmacSHA256(key []byte, s string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(s))
	return mac.Sum(nil)
}
