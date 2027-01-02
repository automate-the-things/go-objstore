# Golden encrypted object, written by v0.9.2-alpha

These files come from the code of the release tag `v0.9.2-alpha`, commit
`aed613658de595633b85780dbeb62fa07b27d142`.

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

`scripts/golden-objects.sh v0.9.2-alpha` writes the files again in a
temporary directory; the files of this directory are in its `pkg/common`. The
decrypted content and the key markers in the metadata are the same each time.
The stored bytes are not, because each encryption uses a random nonce, and
neither are the time and the ETag in the metadata.
