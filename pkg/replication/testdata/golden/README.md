# Golden replication changelog, written by commit 52954b27a5e8 (no release tag)

The clone that made this file had no release tag, so it comes from commit
`52954b27a5e8eea78fc1eca251656803e5f4372f`, version 0.9.0-alpha.

`changelog.jsonl` holds one record of each operation: a `put` that one policy
has processed, and a `delete` that no policy has processed. The format has no
version field and counts as version 1.

`TestGoldenObjects` reads the file with the current code. Do not change it to
make the test pass: a failure means that stored changelogs can no longer be
read.

`scripts/golden-objects.sh <tag or commit>` writes the file again in a
temporary directory; it is in its `pkg/replication`. The content is the same
each time.
