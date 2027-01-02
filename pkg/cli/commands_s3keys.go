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

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/keyfile"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
)

// ErrS3KeyProvider reports a key file whose file key is wrapped by a provider
// that the objstore command does not have.
var ErrS3KeyProvider = errors.New("this command has no such key provider")

// The functions of this file make and change the key file of the S3 API. They
// open no storage backend. The caller hardens the process
// (enclave.HardenProcess) before it calls one of them.

// InitS3KeysCommand creates the key file, mode 0600, with no access key. Its
// file key is wrapped under the passphrase in passphraseFile. An existing file
// is left as it is.
func InitS3KeysCommand(ctx context.Context, keyFile, passphraseFile string) error {
	return withPassphrase(passphraseFile, func(p keyfile.Provider) error {
		return keyfile.Create(ctx, keyFile, keyfile.ProviderPassphrase, p)
	})
}

// AddS3KeyCommand adds a new access key to the key file and writes its ID and
// its secret to w. Nothing shows the secret again. When the secret cannot be
// written, the access key is removed from the file. An access key that is in the
// file but not durable is shown, and the error matches keyfile.ErrNotDurable.
func AddS3KeyCommand(ctx context.Context, w io.Writer, keyFile, passphraseFile string, format OutputFormat) error {
	if err := checkS3KeyProvider(keyFile); err != nil {
		return err
	}
	var (
		id         string
		secret     enclave.ByteAccess
		notDurable error
	)
	err := withPassphrase(passphraseFile, func(p keyfile.Provider) (err error) {
		id, secret, err = keyfile.Add(ctx, keyFile, p)
		if secret != nil {
			notDurable, err = err, nil
		}
		return err
	})
	if secret == nil {
		return err
	}
	if err == nil {
		err = writeS3Key(w, id, secret, format)
	}
	if err = errors.Join(err, secret.Destroy()); err == nil {
		return notDurable
	}
	rerr := keyfile.Remove(keyFile, id)
	switch {
	case errors.Is(rerr, keyfile.ErrNotDurable):
		return errors.Join(err, fmt.Errorf("remove access key %s again: %w", id, rerr))
	case rerr != nil:
		return errors.Join(err, fmt.Errorf("access key %s stays in the file: %w", id, rerr))
	}
	return err
}

// RemoveS3KeyCommand removes an access key from the key file. The passphrase in
// passphraseFile must open the file.
func RemoveS3KeyCommand(ctx context.Context, keyFile, passphraseFile, accessKeyID string) error {
	if err := verifyS3KeyFile(ctx, keyFile, passphraseFile); err != nil {
		return err
	}
	return keyfile.Remove(keyFile, accessKeyID)
}

// ListS3KeysCommand returns the access key IDs in the key file. The passphrase
// in passphraseFile must open the file. No secret is opened.
func ListS3KeysCommand(ctx context.Context, keyFile, passphraseFile string) ([]string, error) {
	if err := verifyS3KeyFile(ctx, keyFile, passphraseFile); err != nil {
		return nil, err
	}
	return keyfile.List(keyFile)
}

// FormatS3KeysResult formats access key IDs in the specified format.
func FormatS3KeysResult(accessKeyIDs []string, format OutputFormat) string {
	if format == FormatJSON {
		return formatJSON(map[string]any{"access_key_ids": accessKeyIDs})
	}
	if len(accessKeyIDs) == 0 {
		return "No access keys in the key file\n"
	}
	var output strings.Builder
	if format == FormatTable {
		output.WriteString("ACCESS KEY ID\n")
	}
	for _, id := range accessKeyIDs {
		output.WriteString(id + "\n")
	}
	return output.String()
}

// verifyS3KeyFile refuses a key file that the passphrase in passphraseFile does
// not open.
func verifyS3KeyFile(ctx context.Context, keyFile, passphraseFile string) error {
	if err := checkS3KeyProvider(keyFile); err != nil {
		return err
	}
	return withPassphrase(passphraseFile, func(p keyfile.Provider) error {
		return keyfile.Verify(ctx, keyFile, p)
	})
}

// checkS3KeyProvider refuses a key file that the passphrase provider does not
// open.
func checkS3KeyProvider(keyFile string) error {
	name, err := keyfile.ProviderName(keyFile)
	if err != nil {
		return err
	}
	if name != keyfile.ProviderPassphrase {
		return fmt.Errorf("key file %s: provider %q: %w", keyFile, name, ErrS3KeyProvider)
	}
	return nil
}

// withPassphrase calls fn with a provider over the passphrase in the file at
// path, and destroys the passphrase when fn returns.
func withPassphrase(path string, fn func(keyfile.Provider) error) error {
	passphrase, err := keyfile.ReadPassphrase(path)
	if err != nil {
		return err
	}
	p, err := keyseam.NewPassphraseProvider(passphrase, 0)
	if err != nil {
		return errors.Join(err, passphrase.Destroy())
	}
	return errors.Join(fn(p), p.Close())
}

// writeS3Key writes an access key to w. The secret goes from locked memory to
// w as it is, so no copy of it stays on the heap. Neither value has a character
// that JSON escapes.
func writeS3Key(w io.Writer, id string, secret enclave.ByteAccess, format OutputFormat) error {
	before, after := "Access key ID:     "+id+"\nSecret access key: ", "\n"
	if format == FormatJSON {
		before, after = "{\n  \"access_key_id\": \""+id+"\",\n  \"secret_access_key\": \"", "\"\n}\n"
	}
	if _, err := io.WriteString(w, before); err != nil {
		return fmt.Errorf("show the access key: %w", err)
	}
	err := secret.WithBytes(func(b []byte) error {
		_, err := w.Write(b)
		return err
	})
	if err == nil {
		_, err = io.WriteString(w, after)
	}
	if err != nil {
		return fmt.Errorf("show the secret: %w", err)
	}
	return nil
}
