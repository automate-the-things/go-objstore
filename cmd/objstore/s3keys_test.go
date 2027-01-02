//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	enclave "github.com/jeremyhahn/go-enclave"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/jeremyhahn/go-objstore/internal/keyfile"
	"github.com/jeremyhahn/go-objstore/pkg/keyseam"
)

const testPassphrase = "correct horse battery staple"

// objstore runs the command line args as main does.
func objstore(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	// The commands are package variables: a flag of the run before stays set.
	reset := func(f *pflag.Flag) {
		if f.Changed {
			if err := f.Value.Set(f.DefValue); err != nil {
				t.Fatal(err)
			}
			f.Changed = false
		}
	}
	for _, cmd := range append([]*cobra.Command{rootCmd, s3keysCmd}, s3keysCmd.Commands()...) {
		cmd.Flags().VisitAll(reset)
		cmd.PersistentFlags().VisitAll(reset)
	}
	var out, errOut bytes.Buffer
	rootCmd.SetArgs(args)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	defer func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	}()
	code = run(rootCmd.Execute, func() error { return globalConfig.Destroy() }, &errOut)
	return code, out.String(), errOut.String()
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// keyFiles returns the path of a key file that does not exist yet and a
// passphrase file, in a new home directory.
func keyFiles(t *testing.T) (keyFile, passphraseFile string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	passphraseFile = filepath.Join(dir, "passphrase")
	if err := os.WriteFile(passphraseFile, []byte(testPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "keys.json"), passphraseFile
}

func TestS3KeysCommand(t *testing.T) {
	keyFile, passphraseFile := keyFiles(t)

	code, _, stderr := objstore(t, "s3keys", "init", "--key-file", keyFile, "--passphrase-file", passphraseFile)
	if code != 0 {
		t.Fatalf("init: exit code %d: %s", code, stderr)
	}
	var ids, secrets []string
	for range 2 {
		code, stdout, stderr := objstore(t, "s3keys", "add", "-o", "json",
			"--key-file", keyFile, "--passphrase-file", passphraseFile)
		if code != 0 || stderr != "" {
			t.Fatalf("add: exit code %d: %s", code, stderr)
		}
		var key map[string]string
		if err := json.Unmarshal([]byte(stdout), &key); err != nil {
			t.Fatalf("add: %v", err)
		}
		if n := strings.Count(stdout, key["secret_access_key"]); n != 1 {
			t.Errorf("add shows the secret %d times", n)
		}
		ids, secrets = append(ids, key["access_key_id"]), append(secrets, key["secret_access_key"])
	}

	code, listed, stderr := objstore(t, "s3keys", "list", "--key-file", keyFile, "--passphrase-file", passphraseFile)
	if want := ids[0] + "\n" + ids[1] + "\n"; code != 0 || listed != want {
		t.Errorf("list: exit code %d, output %q, want %q: %s", code, listed, want, stderr)
	}
	code, removed, stderr := objstore(t, "s3keys", "remove", ids[0], "--key-file", keyFile, "--passphrase-file", passphraseFile)
	if code != 0 {
		t.Fatalf("remove: exit code %d: %s", code, stderr)
	}
	code, left, stderr := objstore(t, "s3keys", "list", "--key-file", keyFile, "--passphrase-file", passphraseFile)
	if code != 0 || left != ids[1]+"\n" {
		t.Errorf("list after remove: exit code %d, output %q, want %q: %s", code, left, ids[1], stderr)
	}
	for _, out := range []string{listed, removed, left} {
		if strings.Contains(out, secrets[0]) || strings.Contains(out, secrets[1]) {
			t.Errorf("output %q holds a secret", out)
		}
	}

	fi, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode())
	}
	passphrase, err := enclave.NewMemory([]byte(testPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	p, err := keyseam.NewPassphraseProvider(passphrase, 0)
	if err != nil {
		t.Fatal(err)
	}
	store, err := keyfile.Open(t.Context(), keyFile, p)
	if err := errors.Join(err, p.Close()); err != nil {
		t.Fatalf("keyfile.Open: %v", err)
	}
	defer func() { _ = store.Close() }()
	_, secret, err := store.ResolveAccessKey(t.Context(), ids[1])
	if err != nil {
		t.Fatalf("ResolveAccessKey: %v", err)
	}
	err = secret.WithBytes(func(b []byte) error {
		if string(b) != secrets[1] {
			t.Error("the secret in the file is not the one that add showed")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestS3KeysCommandRefuses(t *testing.T) {
	keyFile, passphraseFile := keyFiles(t)
	// No environment variable stands in for a flag.
	t.Setenv("OBJECTSTORE_PASSPHRASE_FILE", passphraseFile)
	t.Setenv("OBJECTSTORE_PASSPHRASE-FILE", passphraseFile)
	code, _, stderr := objstore(t, "s3keys", "init", "--key-file", keyFile, "--passphrase-file", passphraseFile)
	if code != 0 {
		t.Fatalf("init: exit code %d: %s", code, stderr)
	}
	wrong := passphraseFile + ".wrong"
	if err := os.WriteFile(wrong, []byte("wrong horse"), 0o600); err != nil {
		t.Fatal(err)
	}
	xkms := keyFile + ".xkms"
	data := bytes.Replace(readFile(t, keyFile), []byte(`"passphrase"`), []byte(`"xkms"`), 1)
	if err := os.WriteFile(xkms, data, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "no key file", args: []string{"list", "--passphrase-file", passphraseFile}, want: `"key-file" not set`},
		{name: "init with no passphrase file", args: []string{"init", "--key-file", keyFile}, want: `"passphrase-file" not set`},
		{name: "add with no passphrase file", args: []string{"add", "--key-file", keyFile}, want: `"passphrase-file" not set`},
		{name: "list with no passphrase file", args: []string{"list", "--key-file", keyFile}, want: `"passphrase-file" not set`},
		{
			name: "remove with no passphrase file", want: `"passphrase-file" not set`,
			args: []string{"remove", "AAAABBBBCCCCDDDDEEEE", "--key-file", keyFile},
		},
		{
			name: "passphrase as an argument", want: "accepts 0 arg(s)",
			args: []string{"add", "horse", "--key-file", keyFile, "--passphrase-file", passphraseFile},
		},
		{
			name: "init over a file", want: "file exists",
			args: []string{"init", "--key-file", keyFile, "--passphrase-file", passphraseFile},
		},
		{
			name: "wrong passphrase", want: keyFile,
			args: []string{"add", "--key-file", keyFile, "--passphrase-file", wrong},
		},
		{
			name: "unknown access key", want: keyfile.ErrKeyNotFound.Error(),
			args: []string{"remove", "horse", "--key-file", keyFile, "--passphrase-file", passphraseFile},
		},
		{
			name: "add under xkms", want: `provider "xkms"`,
			args: []string{"add", "--key-file", xkms, "--passphrase-file", passphraseFile},
		},
		{
			name: "list under xkms", want: `provider "xkms"`,
			args: []string{"list", "--key-file", xkms, "--passphrase-file", passphraseFile},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := readFile(t, keyFile)
			code, stdout, stderr := objstore(t, append([]string{"s3keys"}, tt.args...)...)
			if code != 1 || !strings.Contains(stderr, tt.want) {
				t.Errorf("exit code %d, want 1 and %q in %q", code, tt.want, stderr)
			}
			if strings.Contains(stdout+stderr, "horse") {
				t.Errorf("the output holds a passphrase: %q %q", stdout, stderr)
			}
			if !bytes.Equal(readFile(t, keyFile), before) {
				t.Error("the failed command changed the file")
			}
		})
	}
}

func TestS3KeysCommandHardensFirst(t *testing.T) {
	keyFile, passphraseFile := keyFiles(t)
	errHarden := errors.New("hardening refused")
	harden := hardenProcess
	t.Cleanup(func() { hardenProcess = harden })
	hardenProcess = func() (enclave.ProcessHardening, error) { return enclave.ProcessHardening{}, errHarden }

	for _, args := range [][]string{
		{"init"},
		{"add"},
		{"remove", "AAAABBBBCCCCDDDDEEEE"},
		{"list"},
	} {
		code, _, stderr := objstore(t, append([]string{"s3keys", "--key-file", keyFile, "--passphrase-file", passphraseFile}, args...)...)
		if code != 1 || !strings.Contains(stderr, errHarden.Error()) {
			t.Errorf("%s: exit code %d, %q, want the refusal", args[0], code, stderr)
		}
		if _, err := os.Lstat(keyFile); err == nil {
			t.Fatalf("%s created the key file without hardening", args[0])
		}
	}
}
