# Golden backup repository, written by commit 52954b27a5e8 (no release tag)

The clone that made these files had no release tag, so they come from commit
`52954b27a5e8eea78fc1eca251656803e5f4372f`, version 0.9.0-alpha.

`store/` holds each object of a small repository as one file: the config, one
wrapped data key, one pack with two chunks, one index, one snapshot and one
prune mark that names the pack. The passphrase is in `golden_test.go`. It is public test data and protects nothing.
The key derivation uses 600,000 iterations, the lowest count that the code
accepts.

No release wrote the prune mark in `store/repo/marks`. The code that added
the mark check to `golden_test.go` wrote it into the repository, version
0.9.0-alpha. Until the next release writes a repository, the mark stands for
the present form only.

`TestGoldenObjects` reads the files with the current code. Do not change them
to make the test pass: a failure means that existing backups can no longer be
read.

`scripts/golden-objects.sh <tag or commit>` writes a repository with the same
content in a temporary directory, in its `backup/pkg/repo`. The names and the
bytes differ each time, because every repository has a new key.
