//go:build unix

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/internal/keyfile"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
)

const s3TestPassphrase = "correct horse battery staple"

var errS3TestWrite = errors.New("write failed")

// limitedWriter fails after a number of writes and keeps what was written.
type limitedWriter struct {
	out    bytes.Buffer
	writes int
}

func (w *limitedWriter) Write(b []byte) (int, error) {
	if w.writes == 0 {
		return 0, errS3TestWrite
	}
	w.writes--
	return w.out.Write(b)
}

func writeS3TestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readS3TestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// openS3TestFile returns the secrets of the access keys ids, as a server that
// opens the key file gets them.
func openS3TestFile(t *testing.T, path string, ids []string) []string {
	t.Helper()
	passphrase, err := enclave.NewMemory([]byte(s3TestPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	p, err := keyseam.NewPassphraseProvider(passphrase, 0)
	if err != nil {
		t.Fatal(err)
	}
	store, err := keyfile.Open(t.Context(), path, p)
	if err := errors.Join(err, p.Close()); err != nil {
		t.Fatalf("keyfile.Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	var secrets []string
	for _, id := range ids {
		_, secret, err := store.ResolveAccessKey(t.Context(), id)
		if err != nil {
			t.Fatalf("ResolveAccessKey(%s): %v", id, err)
		}
		if err := secret.WithBytes(func(b []byte) error { secrets = append(secrets, string(b)); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	return secrets
}

func TestS3KeysCommands(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys.json")
	passphraseFile := writeS3TestFile(t, filepath.Join(dir, "passphrase"), s3TestPassphrase+"\n")

	if err := InitS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil {
		t.Fatalf("InitS3KeysCommand: %v", err)
	}
	if ids, err := ListS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil || len(ids) != 0 {
		t.Errorf("list of a new file = %v, %v", ids, err)
	}

	var text bytes.Buffer
	if err := AddS3KeyCommand(t.Context(), &text, keyFile, passphraseFile, FormatText); err != nil {
		t.Fatalf("AddS3KeyCommand: %v", err)
	}
	m := regexp.MustCompile(`^Access key ID:     ([A-Z2-7]{20})\nSecret access key: ([A-Za-z0-9_-]{40})\n$`).
		FindStringSubmatch(text.String())
	if m == nil {
		t.Fatalf("add shows %q", text.String())
	}

	var out bytes.Buffer
	if err := AddS3KeyCommand(t.Context(), &out, keyFile, passphraseFile, FormatJSON); err != nil {
		t.Fatalf("AddS3KeyCommand: %v", err)
	}
	var key struct {
		ID     string `json:"access_key_id"`
		Secret string `json:"secret_access_key"`
	}
	dec := json.NewDecoder(&out)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&key); err != nil {
		t.Fatalf("add shows JSON that does not parse: %v", err)
	}

	ids, secrets := []string{m[1], key.ID}, []string{m[2], key.Secret}
	if got := openS3TestFile(t, keyFile, ids); !slices.Equal(got, secrets) {
		t.Error("the secrets in the file are not those that add showed")
	}
	if got, err := ListS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil || !slices.Equal(got, ids) {
		t.Errorf("list = %v, %v, want %v", got, err, ids)
	}
	if err := RemoveS3KeyCommand(t.Context(), keyFile, passphraseFile, ids[0]); err != nil {
		t.Fatalf("RemoveS3KeyCommand: %v", err)
	}
	if got, err := ListS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil || !slices.Equal(got, ids[1:]) {
		t.Errorf("list after remove = %v, %v, want %v", got, err, ids[1:])
	}
	if got := openS3TestFile(t, keyFile, ids[1:]); !slices.Equal(got, secrets[1:]) {
		t.Error("remove changed the other access key")
	}
	fi, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode())
	}
}

func TestS3KeysCommandsRefuse(t *testing.T) {
	dir := t.TempDir()
	passphraseFile := writeS3TestFile(t, filepath.Join(dir, "passphrase"), s3TestPassphrase)
	wrong := writeS3TestFile(t, filepath.Join(dir, "wrong"), "wrong horse")
	open := writeS3TestFile(t, filepath.Join(dir, "open"), s3TestPassphrase)
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "keys.json")
	if err := InitS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil {
		t.Fatalf("InitS3KeysCommand: %v", err)
	}
	var shown bytes.Buffer
	if err := AddS3KeyCommand(t.Context(), &shown, keyFile, passphraseFile, FormatText); err != nil {
		t.Fatalf("AddS3KeyCommand: %v", err)
	}
	ids, err := ListS3KeysCommand(t.Context(), keyFile, passphraseFile)
	if err != nil {
		t.Fatalf("ListS3KeysCommand: %v", err)
	}
	secret := openS3TestFile(t, keyFile, ids)[0]
	xkms := writeS3TestFile(t, filepath.Join(dir, "xkms.json"),
		strings.Replace(string(readS3TestFile(t, keyFile)), `"passphrase"`, `"xkms"`, 1))

	add := func(passphraseFile string, writes int) func(*testing.T, string) (string, error) {
		return func(t *testing.T, path string) (string, error) {
			w := &limitedWriter{writes: writes}
			err := AddS3KeyCommand(t.Context(), w, path, passphraseFile, FormatText)
			return w.out.String(), err
		}
	}
	initFile := func(passphraseFile string) func(*testing.T, string) (string, error) {
		return func(t *testing.T, path string) (string, error) {
			return "", InitS3KeysCommand(t.Context(), path, passphraseFile)
		}
	}
	remove := func(passphraseFile, id string) func(*testing.T, string) (string, error) {
		return func(t *testing.T, path string) (string, error) {
			return "", RemoveS3KeyCommand(t.Context(), path, passphraseFile, id)
		}
	}
	list := func(passphraseFile string) func(*testing.T, string) (string, error) {
		return func(t *testing.T, path string) (string, error) {
			ids, err := ListS3KeysCommand(t.Context(), path, passphraseFile)
			return strings.Join(ids, " "), err
		}
	}
	tests := []struct {
		name    string
		file    string
		command func(*testing.T, string) (string, error)
		want    error
		wantMsg string
	}{
		{name: "init over a file", file: keyFile, command: initFile(passphraseFile), want: fs.ErrExist},
		{name: "init with an open passphrase file", file: keyFile, command: initFile(open), want: keyfile.ErrPermissions},
		{name: "add with a wrong passphrase", file: keyFile, command: add(wrong, 3), want: keyseam.ErrUnwrap},
		{name: "add with an open passphrase file", file: keyFile, command: add(open, 3), want: keyfile.ErrPermissions},
		{name: "add with no passphrase file", file: keyFile, command: add(wrong+".missing", 3), want: fs.ErrNotExist},
		{name: "add that shows no secret", file: keyFile, command: add(passphraseFile, 1), want: errS3TestWrite},
		{name: "add with a cut line", file: keyFile, command: add(passphraseFile, 2), want: errS3TestWrite},
		{name: "remove an unknown access key", file: keyFile, command: remove(passphraseFile, "NOSUCHACCESSKEYID"), want: keyfile.ErrKeyNotFound},
		{name: "remove with a wrong passphrase", file: keyFile, command: remove(wrong, ids[0]), want: keyseam.ErrUnwrap},
		{name: "remove with an open passphrase file", file: keyFile, command: remove(open, ids[0]), want: keyfile.ErrPermissions},
		{name: "list with a wrong passphrase", file: keyFile, command: list(wrong), want: keyseam.ErrUnwrap},
		{name: "add under xkms", file: xkms, command: add(passphraseFile, 3), want: ErrS3KeyProvider, wantMsg: `"xkms"`},
		{name: "remove under xkms", file: xkms, command: remove(passphraseFile, ids[0]), want: ErrS3KeyProvider, wantMsg: `"xkms"`},
		{name: "list under xkms", file: xkms, command: list(passphraseFile), want: ErrS3KeyProvider, wantMsg: `"xkms"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := readS3TestFile(t, tt.file)
			out, err := tt.command(t, tt.file)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not name %s", err, tt.wantMsg)
			}
			if !bytes.Equal(readS3TestFile(t, tt.file), before) {
				t.Error("the failed command changed the file")
			}
			if _, err := os.Lstat(tt.file + ".new"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the failed command left a temporary file: %v", err)
			}
			// What a cut add showed of its own secret is in out.
			_, lost, _ := strings.Cut(out, "Secret access key: ")
			for _, word := range []string{secret, lost, "horse"} {
				if word != "" && strings.Contains(err.Error(), word) {
					t.Errorf("error %q holds a secret", err)
				}
			}
		})
	}
}

func TestAddS3KeyCommandNamesKeyThatStays(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys.json")
	passphraseFile := writeS3TestFile(t, filepath.Join(dir, "passphrase"), s3TestPassphrase)
	if err := InitS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil {
		t.Fatalf("InitS3KeysCommand: %v", err)
	}
	// The lock of another change appears before the access key is removed again.
	w := writerFunc(func([]byte) (int, error) {
		writeS3TestFile(t, keyFile+".new", "")
		return 0, errS3TestWrite
	})
	err := AddS3KeyCommand(t.Context(), w, keyFile, passphraseFile, FormatText)
	if !errors.Is(err, errS3TestWrite) || !errors.Is(err, keyfile.ErrBusy) {
		t.Fatalf("error = %v, want the failed write and ErrBusy", err)
	}
	ids, lerr := ListS3KeysCommand(t.Context(), keyFile, passphraseFile)
	if lerr != nil || len(ids) != 1 {
		t.Fatalf("list = %v, %v, want one access key", ids, lerr)
	}
	if !strings.Contains(err.Error(), ids[0]) {
		t.Errorf("error %q does not name the access key %s", err, ids[0])
	}
}

// An access key that is in the file is shown, also when the directory could not
// be synced. One that cannot be shown is removed again.
func TestAddS3KeyCommandNotDurable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every directory")
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys.json")
	passphraseFile := writeS3TestFile(t, filepath.Join(dir, "passphrase"), s3TestPassphrase)
	if err := InitS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil {
		t.Fatalf("InitS3KeysCommand: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}

	var shown bytes.Buffer
	err := AddS3KeyCommand(t.Context(), &shown, keyFile, passphraseFile, FormatText)
	if !errors.Is(err, keyfile.ErrNotDurable) {
		t.Fatalf("error = %v, want ErrNotDurable", err)
	}
	ids, lerr := ListS3KeysCommand(t.Context(), keyFile, passphraseFile)
	if lerr != nil || len(ids) != 1 {
		t.Fatalf("list = %v, %v, want one access key", ids, lerr)
	}
	secret := openS3TestFile(t, keyFile, ids)[0]
	if !strings.Contains(shown.String(), ids[0]) || !strings.Contains(shown.String(), secret) {
		t.Error("add does not show the access key that is in the file")
	}
	if !strings.Contains(err.Error(), ids[0]) || strings.Contains(err.Error(), secret) {
		t.Error("the error does not name the access key, or holds its secret")
	}

	err = AddS3KeyCommand(t.Context(), &limitedWriter{writes: 1}, keyFile, passphraseFile, FormatText)
	if !errors.Is(err, errS3TestWrite) || !errors.Is(err, keyfile.ErrNotDurable) || strings.Contains(err.Error(), "stays") {
		t.Errorf("error = %v, want the failed write and a removal that is not durable", err)
	}
	if left, err := ListS3KeysCommand(t.Context(), keyFile, passphraseFile); err != nil || !slices.Equal(left, ids) {
		t.Errorf("list = %v, %v, want %v", left, err, ids)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestFormatS3KeysResult(t *testing.T) {
	ids := []string{"AAAABBBBCCCCDDDDEEEE", "FFFFGGGGHHHHIIIIJJJJ"}
	tests := []struct {
		name   string
		ids    []string
		format OutputFormat
		want   string
	}{
		{name: "text", ids: ids, format: FormatText, want: ids[0] + "\n" + ids[1] + "\n"},
		{name: "table", ids: ids, format: FormatTable, want: "ACCESS KEY ID\n" + ids[0] + "\n" + ids[1] + "\n"},
		{name: "json", ids: ids[:1], format: FormatJSON, want: "{\n  \"access_key_ids\": [\n    \"" + ids[0] + "\"\n  ]\n}\n"},
		{name: "no key", ids: []string{}, format: FormatText, want: "No access keys in the key file\n"},
		{name: "no key as json", ids: []string{}, format: FormatJSON, want: "{\n  \"access_key_ids\": []\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatS3KeysResult(tt.ids, tt.format); got != tt.want {
				t.Errorf("FormatS3KeysResult = %q, want %q", got, tt.want)
			}
		})
	}
}
