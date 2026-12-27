# Golden encrypted object, written by commit 52954b27a5e8 (no release tag)

The clone that made these files had no release tag, so they come from commit
`52954b27a5e8eea78fc1eca251656803e5f4372f`, version 0.9.0-alpha.

`store/` is the directory of a local store. It holds one object that was
written through `EncryptedStorage` over a local store with at-rest encryption,
and the object's metadata with the fields `encryption_algorithm`,
`encryption_key_id`, `at_rest_encryption_algorithm` and
`at_rest_encryption_key_id`. The encrypter is the test encrypter in
`golden_test.go`. Its keys are made from the public key IDs and protect
nothing.

`TestGoldenObjects` reads the files with the current code. Do not change them
to make the test pass: a failure means that stored objects can no longer be
read.

`scripts/golden-objects.sh <tag or commit>` writes the files again in a
temporary directory; the files of this directory are in its `pkg/common`. The
body is the same each time. The time and the ETag in the metadata are not.
