# Golden replication changelog, written by v0.9.2-alpha

This file comes from the code of the release tag `v0.9.2-alpha`, commit
`aed613658de595633b85780dbeb62fa07b27d142`.

`changelog.jsonl` holds one record of each operation: a `put` that one policy
has processed, and a `delete` that no policy has processed. The format has no
version field and counts as version 1.

`TestGoldenObjects` reads the file with the current code. Do not change it to
make the test pass: a failure means that stored changelogs can no longer be
read.

`scripts/golden-objects.sh v0.9.2-alpha` writes the file again in a
temporary directory; it is in its `pkg/replication`. The content is the same
each time.
