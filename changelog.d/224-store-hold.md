- A server holds its `local` store while it runs. On that directory
  `objstore policy add` and `objstore policy remove` without `--server` are
  refused as unavailable and change nothing: make the change through the
  server. `policy list` and `policy apply` are not refused. A killed server
  leaves nothing to clean. On platforms without `flock` locks, such as Windows,
  the server logs a warning and the change is made as before. (#224)
- The `local` backend has the setting `holdStore`. An application that serves
  a store to others sets it to `"true"`, and `AddPolicy` and `RemovePolicy` of
  every store opened without it on the directory return
  `common.ErrUnavailable` until `Close`. (#224)
