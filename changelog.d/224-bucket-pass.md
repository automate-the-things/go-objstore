- `local.NewBuckets` with `runLifecycle` set to `"true"` runs one scheduled
  lifecycle pass over all buckets every `lifecycleInterval`, also over a bucket
  created later. Each bucket has its own policies. A bucket that does not open
  is logged and skipped. A `lifecycleInterval` that is not a positive duration
  is refused as an invalid argument. (#224)
- `Buckets.Bucket` of the `local` backend returns the same store on every call,
  so all callers share its key locks and its policies. Do not close that store.
  The new method `Buckets.Close` stops the pass and closes the stores, and
  `DeleteBucket` closes the store of the bucket it removes. A call on a closed
  store returns an error that wraps `os.ErrClosed`. (#224)
- `Local.Close` of a store configured with `bucketRoot` stops the scheduled pass
  over its buckets and closes their stores. A second `Configure` does the same
  for the buckets it replaces, and a refused `Configure` leaves no pass behind.
  (#224)
