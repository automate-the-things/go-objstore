# Repository fixtures

## main-b92b917f

A repository that the backup agent wrote at commit
`b92b917f0c7bb07f1406ab62ea1948c3f63eb70b` of main, before the agent compressed
chunks. Each file is one object of the store, under the object's name.
`TestMixedRepository` restores and verifies it with the current code, and then
adds a compressed backup to a copy of it.

Do not write these files again with newer code: the test is about the bytes that
the older agent stored.

The program below wrote it. It ran in a clean checkout of that commit, as
`backup/cmd/fixture/main.go`, with the command
`go run ./cmd/fixture <directory>` in `backup`. The passphrase is a public test
value, and the files hold only the text that the program makes.

```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	enclave "github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/backup/pkg/backup"
	"github.com/jeremyhahn/go-objstore/backup/pkg/chunker"
	"github.com/jeremyhahn/go-objstore/backup/pkg/keyseam"
	"github.com/jeremyhahn/go-objstore/backup/pkg/repo"
	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	ctx := context.Background()
	src, err := os.MkdirTemp("", "fixture")
	check(err)
	var text []byte
	for i := range 40 {
		text = fmt.Appendf(text, "line %d of the old text. ", i)
	}
	check(os.WriteFile(filepath.Join(src, "text"), text, 0o644))
	check(os.WriteFile(filepath.Join(src, "repeated"), bytes.Repeat([]byte("old. "), 100), 0o644))
	check(os.WriteFile(filepath.Join(src, "empty"), nil, 0o644))

	phrase, err := enclave.NewMemory([]byte("correct horse"))
	check(err)
	p, err := keyseam.NewPassphraseProvider(phrase, 0)
	check(err)
	st := store.NewMemory()
	r, err := repo.Init(ctx, st, "", p, repo.Options{
		Chunker: chunker.Params{Min: 64, Avg: 256, Max: 1024}, PackSize: repo.MinPackSize,
	})
	check(err)
	res, err := backup.Run(ctx, r, src, backup.Options{
		Host: "h", Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
	})
	check(err)
	log.Printf("%+v", res.Stats)
	st.Each(func(name string, data []byte) {
		path := filepath.Join(os.Args[1], filepath.FromSlash(name))
		check(os.MkdirAll(filepath.Dir(path), 0o755))
		check(os.WriteFile(path, data, 0o644))
	})
	check(r.Close())
	check(os.RemoveAll(src))
}
```
