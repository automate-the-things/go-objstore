- The `s3`, `gcs` and `azure` backends round the retention of a lifecycle policy
  up to whole days. `s3` and `gcs` cut it off before, so 36 hours became one
  day. `azure` wrote a part of a day. (#224)
- An Azure rule whose age has a part of a day is left to Azure. A manual pass
  does not apply it, and `AddPolicy` with its ID returns
  `common.ErrProviderOnlyPolicy`. Remove the rule and add the policy again.
  (#224)
- A manual pass on `gcs` and `azure` applies `delete` policies. It deletes an
  object only if it is still the revision it listed: `gcs` sends the generation
  and the metageneration, `azure` sends the ETag. (#224)
- A manual pass leaves an object alone if its listing gives no modification
  time, and ends with an error that wraps `common.ErrNotSupported` and gives the
  number of these objects. Before, the pass reported success. (#224)
- `azure.BlobAPI` has the new method `DeleteIfMatch`. (#224)
