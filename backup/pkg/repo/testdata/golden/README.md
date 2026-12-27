# Golden backup repository, written by v0.9.2-alpha

These files come from the code of the release tag `v0.9.2-alpha`, commit
`aed613658de595633b85780dbeb62fa07b27d142`.

`store/` holds each object of a small repository as one file: the config, one
wrapped data key, one pack with two chunks, one index, one snapshot and one
prune mark that names the pack. The passphrase is in `golden_test.go`. It is public test data and protects nothing.
The key derivation uses 600,000 iterations, the lowest count that the code
accepts.

The release writes every one of these forms, the prune mark too.

`TestGoldenObjects` reads the files with the current code. Do not change them
to make the test pass: a failure means that existing backups can no longer be
read.

`scripts/golden-objects.sh v0.9.2-alpha` writes a repository with the same
content in a temporary directory, in its `backup/pkg/repo`. The names and the
bytes differ each time, because every repository has a new key.
