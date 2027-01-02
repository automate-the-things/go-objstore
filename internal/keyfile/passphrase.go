package keyfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	enclave "github.com/jeremyhahn/go-enclave"
)

// MaxPassphraseFileSize is the largest passphrase file in bytes that is read.
const MaxPassphraseFileSize = 4096

var (
	// ErrPassphraseEmpty reports a passphrase file with no passphrase.
	ErrPassphraseEmpty = errors.New("no passphrase in the file")

	// ErrPassphraseTooLarge reports a file above MaxPassphraseFileSize.
	ErrPassphraseTooLarge = errors.New("larger than 4096 bytes")
)

// ReadPassphrase reads the passphrase in the file at path into locked memory.
// The file passes the same checks as a key file. One line ending at the end of
// the file is not part of the passphrase. The passphrase is never outside
// locked memory, and no error holds any of it. The caller destroys it.
func ReadPassphrase(path string) (enclave.ByteAccess, error) {
	f, err := openChecked(path)
	if err != nil {
		return nil, passphraseError(path, err)
	}
	passphrase, err := readPassphrase(f)
	if err = errors.Join(err, f.Close()); err != nil {
		if passphrase != nil {
			err = errors.Join(err, passphrase.Destroy())
		}
		return nil, passphraseError(path, err)
	}
	return passphrase, nil
}

func readPassphrase(f *os.File) (enclave.ByteAccess, error) {
	// One byte more than the limit, to tell a file that is too large.
	content, err := enclave.NewMemorySized(MaxPassphraseFileSize + 1)
	if err != nil {
		return nil, err
	}
	var passphrase enclave.ByteAccess
	err = content.WithBytes(func(b []byte) error {
		n, err := io.ReadFull(f, b)
		switch {
		case err == nil:
			return ErrPassphraseTooLarge
		case !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF):
			return err
		}
		line := bytes.TrimSuffix(b[:n], []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			return ErrPassphraseEmpty
		}
		passphrase, err = newLocked(len(line), func(p []byte) error {
			copy(p, line)
			return nil
		})
		return err
	})
	return passphrase, errors.Join(err, content.Destroy())
}

// passphraseError adds the path of the passphrase file to err.
func passphraseError(path string, err error) error {
	return fmt.Errorf("passphrase file: %s: %w", path, err)
}
