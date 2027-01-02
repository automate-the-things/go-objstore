//go:build unix

package keyfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadPassphrase(t *testing.T) {
	long := strings.Repeat("h", MaxPassphraseFileSize)
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{name: "no line ending", content: "correct horse", want: "correct horse"},
		{name: "newline", content: "correct horse\n", want: "correct horse"},
		{name: "carriage return and newline", content: "correct horse\r\n", want: "correct horse"},
		{name: "one line ending only", content: " correct\nhorse \n\n", want: " correct\nhorse \n"},
		{name: "largest file", content: long, want: long},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "passphrase")
			writeFile(t, path, []byte(tt.content))
			p, err := ReadPassphrase(path)
			if err != nil {
				t.Fatalf("ReadPassphrase: %v", err)
			}
			if got := reveal(t, p); got != tt.want {
				t.Errorf("passphrase = %q, want %q", got, tt.want)
			}
			if err := p.Destroy(); err != nil {
				t.Errorf("Destroy: %v", err)
			}
		})
	}
}

func TestReadPassphraseRefuses(t *testing.T) {
	tests := []struct {
		name    string
		prepare prepareFunc
		want    error
	}{
		{name: "missing file", want: fs.ErrNotExist, prepare: func(_ *testing.T, path string) string {
			return path + ".missing"
		}},
		{name: "symbolic link", want: ErrNotRegular, prepare: func(t *testing.T, path string) string {
			link := path + ".link"
			if err := os.Symlink(path, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{name: "directory", want: ErrNotRegular, prepare: func(_ *testing.T, path string) string {
			return filepath.Dir(path)
		}},
		{name: "group can read", want: ErrPermissions, prepare: chmod(0o640)},
		{name: "empty file", want: ErrPassphraseEmpty, prepare: content("")},
		{name: "line ending only", want: ErrPassphraseEmpty, prepare: content("\r\n")},
		{name: "too large", want: ErrPassphraseTooLarge, prepare: content(strings.Repeat("horse", MaxPassphraseFileSize/5+1))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "passphrase")
			writeFile(t, path, []byte("correct horse"))
			path = tt.prepare(t, path)
			p, err := ReadPassphrase(path)
			if !errors.Is(err, tt.want) || p != nil {
				t.Fatalf("ReadPassphrase = %v, %v, want %v", p, err, tt.want)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the file", err)
			}
			if strings.Contains(err.Error(), "horse") {
				t.Errorf("error %q holds content of the file", err)
			}
		})
	}
}

func TestProviderName(t *testing.T) {
	path, _, _ := newFile(t, newKEKProvider(t), 0)
	for _, want := range []string{ProviderPassphrase, ProviderXKMS} {
		edit(t, path, func(d *document) { d.Provider = want })
		if got, err := ProviderName(path); got != want || err != nil {
			t.Errorf("ProviderName = %q, %v, want %q", got, err, want)
		}
	}
	edit(t, path, func(d *document) { d.Provider = "horse" })
	if got, err := ProviderName(path); got != "" || !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("ProviderName = %q, %v, want ErrUnknownProvider", got, err)
	}
}
