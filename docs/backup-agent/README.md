# backup-agent

> **Status: SHIPPED** · Scope: go-objstore backup-agent · Last verified: 2026-10-26
> The owner ruled the direction (CA m953, rulings 112/113) and the SPEC row is `shipped`, with all six slices in. The agent is built in its own module, `backup/`; restore and verify (`backup/pkg/restore`) and prune (`backup/pkg/prune`) are libraries there, and the `objstore-backup` command drives them (see Usage). `objstore-backup service` runs them on a schedule as a Linux, macOS or Windows service (see Service), and both can read the sources from a snapshot of each volume for crash consistency (see Source snapshots). Keys come from the standalone passphrase provider or, through the key seam, from the go-xkms provider that go-xkms implements in its own repository.

## Requirement

Owner order (Company Agent m910 (3), 2026-10-21): a backup agent as a go-objstore deliverable, deployable to any system, that backs the system up to a bucket, compressed, encrypted and incremental.

## Decision

Owner rulings (CA m953, items 112/113, 2026-10-23; ruling 175, 2026-10-25, which supersedes 112/113 on where the agent is built and where the seam lives):

- The backup agent is a go-objstore deliverable: one binary, `objstore-backup`, built from its own Go module inside this repository, `backup/` (module `github.com/jeremyhahn/go-objstore/backup`, its own go.mod), on the xkey pattern: a product-surface module in a subdirectory that consumes the project's SDK. It is not a separate repository.
- The `backup/` module consumes the Go client SDK module (`api/sdks/go`) and talks to an objstore server through it. Its only first-party dependencies are that SDK module and go-enclave; it never imports go-xkms.
- Keys come from go-xkms and reach the agent through the key seam below, whose interface is defined in `backup/`. go-xkms implements it downward, in its own repository. go-objstore's root module keeps go-enclave as its only first-party dependency.
- The agent is a client only: it adds no endpoint and no change to `common.Storage`. The server gains only configurable gRPC message limits (`grpc.max_recv_msg_size`, `grpc.max_send_msg_size`).
- No code until the SPEC row is approved.

The agent stores a snapshot repository of immutable packs, an index and snapshot manifests as objects on the server it is pointed at. Because it uses only the SDK's object operations, it works on every backend the server fronts.

## Architecture

- **Chunking.** FastCDC splits each file into content-defined chunks, so an edit inside a large file re-uploads only the changed chunks.
- **Chunk identity.** Each chunk ID is HMAC-SHA-256 of the chunk under a repository secret. The agent uploads only chunks the index does not already hold.
- **Packing.** Chunks are compressed with zstd, then encrypted, then grouped into immutable pack objects written once. The sealed header records each chunk's compression algorithm. `none` stays readable, and an algorithm this version does not know is refused by name. A chunk that would be over 256 MiB once decompressed is refused.
- **Encryption.** Each pack, index, snapshot and config object is sealed with AES-256-GCM under a subkey derived with HKDF-SHA-256 from the repository data key.
- **Snapshot format.** Immutable packs; an index object per backup run that stores new chunks, mapping chunk IDs to packs, with all of them merged on load; and one snapshot manifest per backup run (tree, file metadata, chunk lists), written last. Pack trailers and indexes record each chunk's plain size. Objects are written once under `config`, `keys/`, `packs/<id[:2]>/`, `index/`, `snapshots/` and `marks/`, each named by a keyed ID of its content; time and host are only inside the sealed manifest.
- **Compatibility.** This version reads older repositories, whose chunks are not compressed, and adds compressed packs to them without a rewrite. An older agent cannot read an index or a pack written by this version. Update every agent that uses a repository, restore, verify and prune included, before the first backup or prune with this version. A prune that is not a dry run can write a merged index in the new format and remove the old ones, so it too can lock out older agents.
- **Interrupted backups and the upgrade.** A backup by an older version that stopped before it wrote its index leaves packs behind. Its own version finds them again when the backup is repeated, but this version does not in general: compressed chunks fill a pack later, so its packs hold other chunks and have other names. The new backup is complete and stores the chunks again. The old packs stay in the store without use, and `objstore-backup verify` reports each one as `pack is in no index` and exits with status 3. To avoid this, repeat an interrupted backup with the old version, until it finishes, before the upgrade. To clean up afterwards, run `objstore-backup prune` with the retention policy you use, wait for the grace period (`--grace`, 24 hours by default), and run it again: the first run marks the packs that no kept snapshot uses, and the second removes them. No command removes only these packs: the same prune also forgets the snapshots that its policy does not keep.
- **Stored packs and damage.** A snapshot refers to a stored chunk only after its backup has read the pack that holds the chunk and opened every chunk in that pack. If the pack is missing or damaged, or does not match the index, the backup ends with the error `corrupt repository object`, which names the pack, and writes no snapshot. A pack that a mark names is the exception: the backup does not read it and stores the chunks that it needs again in a new pack. A backup writes no mark, only prune does, so the backup identity needs to list and read `marks/` but not to write there. When a chunk is in several packs, backup and restore first use a pack that no mark names. A backup checks only that copy and stops if it is damaged. If the copy that restore chose is missing or damaged, with or without a mark, restore reads the other copies that the indexes name, and fails only when no copy opens. If the indexes give different sizes for a chunk, restore first opens the copies and takes the size from one that opens. A store or key failure starts no such search and ends the restore. The indexes name the other copies only until a prune replaces them: once a copy of a chunk is in a pack that is good as a whole, or the run finds every pack of the chunk in the store, only the copy that prune chose is listed, and a restore cannot find another one. Restore does not report the damage it passed over. Run `verify` to find it. `verify` also reports each mark that it cannot open, and each object under `marks/` whose name is not the name of a mark, and still checks the other data. Restore passes over both, but the next backup and the next prune stop on them. `verify` checks each file with the copy that a restore reads, also when that is not the first one, and reports a damaged pack, even when another copy is good, for as long as the pack is stored or an index names it.
- **When a backup stops on a damaged pack.** Run `objstore-backup verify`. It names every missing or damaged pack that an index names in a `problem:` line and exits with status 3; the backup names only the first one it meets. A pack that a stopped backup left without an index is reported as `pack is in no index`, damaged or not, and prune treats it like any other pack that no snapshot uses. What to do next depends on the pack:
  - *Damaged, and no kept snapshot uses it.* Run `objstore-backup prune` once with the retention policy you use, without `--dry-run`, and repeat the backup. Prune marks the pack, so the backup stores the chunks again. A prune after the grace period removes the pack. The same prune also forgets the snapshots that the policy does not keep.
  - *The repository has no snapshot.* Prune refuses to run and changes nothing. First make a snapshot that does not need the pack, for example of another directory, and then prune.
  - *Another pack, good as a whole, holds a copy of the chunks.* One prune writes an index that names the good copy, and the next backup uses it. A later prune marks the damaged pack once the index names it for no chunk that a kept snapshot uses, and one after the grace period removes it.
  - *Damaged, and a kept snapshot uses the only copy.* This is a known limit. Prune does not mark the pack, so each backup that needs it fails until a prune forgets the last snapshot that uses it. Every policy keeps the newest snapshot of each host and source directory. If that snapshot uses the pack and the source still has the same data, no backup can replace it, and retention does not solve the problem. Then put a good copy of the pack object back under the same name, for example from a bucket version or a replica, or start a new repository under another `--repo` prefix.
  - *Missing.* If you can, put the pack object back under the same name: only that restores the data for certain. If you cannot, run `objstore-backup prune` once with the retention policy you use, without `--dry-run`, and repeat the backup. Prune marks the missing pack, so the backup stores the chunks that its source still has again.
    - If no kept snapshot uses the pack, nothing else is lost. The same prune also forgets the snapshots that the policy does not keep. `verify` names the pack until a prune drops its index entries, which is a prune after the grace period, or an earlier one for a chunk that a backup has stored again.
    - If a kept snapshot needs a chunk of the pack and the store holds no other pack with it, prune writes the mark, names the pack, exits with status 1 and removes nothing: an older snapshot can be the only one that still restores. `verify` goes on reporting the loss with the name of the pack. A backup that stores such a chunk again repairs the older snapshots that need it, and prune then runs as before. A chunk that no source holds any more stays lost, and the files that need it cannot be restored from any snapshot. Prune then removes nothing until its policy keeps no snapshot that needs the chunk.
- **Cost of the check.** Each backup splits every file into chunks again, also a file that did not change, and downloads each stored pack that it refers to, whole and once per run. A run that finds nothing new therefore still reads all the packs that hold the data of its source. Each source directory is a run of its own, so a pack that two sources use is read twice. The upload stays incremental.
- **Key seam.** The data key is wrapped by a KEK that a key provider supplies. The interface is `keyseam.Provider` in the `backup/` module (`backup/pkg/keyseam`): `WrapKey(ctx, dataKey)` and `UnwrapKey(ctx, wrapped)`, with typed errors that carry no key material. The provider is a go-xkms client that implements the interface downward, in go-xkms; neither go-objstore module imports go-xkms. The unwrapped data key lives in go-enclave locked memory and is destroyed when the repository closes; only its wrapped form is persisted. Standalone mode, with no KMS, derives the KEK from a passphrase with PBKDF2-HMAC-SHA-256 (a random 16-byte salt stored beside the wrapped key, at least 600000 iterations) and holds it in go-enclave locked memory.
- **Restore.** Restore reads a snapshot manifest, fetches and decrypts the chunks it lists, rebuilds files and metadata, and verifies every chunk ID and file digest end to end. `verify` runs the same check on a repository without writing files.
- **Prune.** Retention prunes snapshots from a separate, privileged identity. The backup identity needs no delete right, so the repository works on a WORM bucket. In code, removal is a `store.PruneStore` that only `backup/pkg/prune` holds; a repository never hands it on. A policy keeps the last N snapshots, those within a duration, and the newest of each of the last N days, ISO weeks, months and years, by the time sealed in each manifest; it keeps the union. The policy applies to each group of snapshots with the same host and source directory on its own, so with several sources (or hosts) each keeps its own newest snapshots; the report lists each group's kept and forgotten snapshots (`groups` in `--json` output). A policy that would keep no snapshot of a group, such as `--keep-within` alone for a source whose backups stopped, is refused, as is one that keeps nothing. Prune takes no lock, which the backup identity could not remove; it marks and sweeps. Each run writes a sealed mark under `marks/` naming the packs no kept snapshot uses, each with the time a run first marked it. It also names each pack that the index names and the store does not list or no longer holds, whether a snapshot uses it or not. A pack that a mark names and a snapshot uses loses its mark if every chunk in it opens and the pack lists its chunks as the index does, and keeps it if not. A backup writes no mark. It reads every mark before it loads the index, and neither dedups against a marked pack nor writes one under a marked name: it stores those chunks again under another name. A run removes a pack only if it is still unused and the stored marks have named it for a grace period (24 hours by default) that must exceed the longest backup, so a backup that started before the mark has written its snapshot by then and its chunks keep their packs. The index entries of a missing pack follow the same rule: a run drops those that no kept snapshot needs only after the grace period, because the pack can be one that a running backup has just written and the listing does not show yet. An error from a listing ends the run and changes nothing. Before a run removes anything, the store must hold a pack for every chunk that a kept snapshot uses, whether the indexes name one pack for the chunk or several. The listing alone does not count: it can leave out a stored pack, and it can name a pack that is gone. The run asks the store once for each listed pack that an index names, and reports and marks each one that is gone. It asks for a pack that the listing leaves out only when a chunk that a kept snapshot uses has no other pack. If a chunk has no pack, the run stops, names the missing packs and removes nothing, but it marks them, as described below. A dry run makes the same check and writes no mark. One prune runs at a time. A run reads the marks once, before it lists the snapshots, the indexes and the packs. When a chunk is in several packs, a run that replaces the indexes tries the stored packs that no mark names first. It names the first copy whose pack is good as a whole: every chunk in the pack opens, and the pack lists the copy as the index does. When no copy is in such a pack, it names the first copy that opens. A restore can read that copy, but a backup that needs the chunk stops on the damaged pack, unless a mark names the pack. When no copy is in a good pack and one of the packs is not found, the pack can be one that a running backup has just written, also when a kept snapshot uses the chunk. The run then writes more than one index, so that every copy stays named. Later runs do the same until they find a copy in a good pack, or until the missing pack has been marked for the grace period and no kept snapshot uses the chunk. When no copy of a chunk opens, and a kept snapshot uses the chunk or the store lists one of the packs but does not return it, the run stops and names the packs. It replaces and removes nothing, but it marks the packs that the store neither lists nor returns, so the next backup stores their chunks again if its source still has them. Run it again if the failure was a passing one; otherwise put a good copy of one of the packs back under the same name. A dry run does not open the copies, so it can pass where the real run stops on damaged ones. A run writes the new index first, then removes forgotten snapshots, superseded indexes, unused packs and old marks, so an interrupted run leaves every kept snapshot restorable and a rerun completes it. Partly used packs are kept and their unused bytes reported; repacking is not done. A dry run reports what would go and changes nothing, and `verify` reports packs that no index names.
- **Service.** The agent runs on Linux, macOS and Windows as a scheduled service, with optional source snapshots (VSS, LVM, btrfs, ZFS, APFS) for crash consistency; see Source snapshots.

## Usage

`objstore-backup` (`backup/cmd/objstore-backup`) is a standalone command over the libraries, using the passphrase key provider:

```
objstore-backup init      --address <host:port> --repo <prefix> --passphrase-file <file>
objstore-backup backup    [flags] [--host <name>] [--snapshot <method>] <path>...
objstore-backup snapshots [flags] [--json]
objstore-backup restore   [flags] [--overwrite] <snapshot> <target>
objstore-backup verify    [flags] [--json] [<snapshot>...]
objstore-backup prune     --prune-address <host:port> --repo <prefix> --passphrase-file <file> \
                          [--keep-last n] [--keep-within 30d] [--keep-daily n] [--keep-weekly n] \
                          [--keep-monthly n] [--keep-yearly n] [--grace 24h] [--dry-run] [--json]
objstore-backup service   --config <file> [--check]
```

- **Connection.** The server is reached through the Go client SDK: `--protocol` (rest, grpc, quic, mcp, unix), `--address`, `--tls`, `--ca-file`, `--cert-file`, `--key-file`, `--token-file`, `--tenant`, `--timeout`. `--repo` is the prefix the repository lives under.
- **gRPC message limit.** Over gRPC each pack is uploaded in one message, so the server's `grpc.max_recv_msg_size` must be at or above the repository's pack size plus a little framing; the server default of 32 MiB fits the default 16 MiB pack.
- **Prune identity.** `prune` takes none of those: it connects with its own `--prune-*` set, which must name a delete-capable identity. The backup identity needs no delete right and should have none.
- **Server lifecycle policies.** Retention is prune, so no lifecycle policy of the server may delete or archive objects of the repository. `prune`, also with `--dry-run`, `verify` and `service --check` read the policies of the server and name each `delete` or `archive` policy whose prefix covers the repository or a part of it. They compare the prefix with the names that a repository writes under its `--repo` prefix: `config`, `keys/`, `packs/`, `index/`, `snapshots/` and `marks/`. A policy covers them if its prefix is the start of such a name, such as `pack` or an empty prefix, or lies in one of the directories, such as `packs/ab`. A policy for other names, such as `logs/`, does not count, also when the repository is at the root of the store. `prune` stops before it changes anything and exits with status 1. `verify` reports the policies as a problem, still checks the data, and exits with status 3. `service --check` exits with status 1. The identity that runs the check needs the right to read lifecycle policies on the server: the prune identity for `prune`, and the identity of the connection flags for `verify`. `service --check` asks the server that takes the backups. It asks as the prune identity if the `prune` connection has the same `protocol`, `address`, `tls` and `tenant` as the backup connection, and as the backup identity if there is no `prune` section. If one of these settings differs, it checks both connections, each as its own identity, so the backup identity needs the right too. The check waits for the server for as long as the connection's request timeout (`--timeout`, `--prune-timeout` or `timeout` in the configuration), and for 30 seconds if none is set. When the policies cannot be read or the server does not answer in that time, `prune` and `service --check` fail with status 1. `verify` still checks the data and reports the failed check as a problem next to the result. It exits with status 3 if the data is damaged, and with status 1 if the failed check is the only problem. The check sees only the policies that the server lists. With an S3 or GCS backend these are the lifecycle rules of the bucket, except rules that the server does not understand, such as an S3 rule without an ID.
- **Prune report.** Besides the snapshots and packs that it kept, forgot, marked and removed, `prune` reports two things about missing packs, also with `--dry-run`:
  - `missing`: the packs that an index names and the store does not list, and the listed packs that the run found gone. The text output gives their number and one `missing <pack>` line for each; `--json` gives a list of IDs, empty when there are none.
  - `dropped`: the number of index entries removed because their pack is gone. These are only entries that no kept snapshot needs, of a pack that has been marked for the grace period. The text output says `dropped`, or `would drop` for a dry run, and has no such line when the number is 0; `--json` always has the number.
- **Incomplete listings.** When the server says that more names follow but gives no new continuation token, the listing is an error, and a command that needs it fails with exit status 1. It never takes a part of the names for all of them.
- **Passphrase.** From `--passphrase-file`, refused unless it is a regular file with no group or other permission bits, or from standard input with `--passphrase-stdin`; never from an argument or the environment. The read buffer is cleared once the passphrase is in go-enclave locked memory. A bearer token file follows the same permission rule.
- **Snapshots** are named by ID or by a prefix that names one snapshot only.
- **Exit status.** 0 success, 1 failure, 2 usage error, 3 `verify` found problems.

## Service

`objstore-backup service --config <file>` runs the agent as a long-lived process that backs its sources up on a schedule, and prunes after each backup if the configuration has a `prune` section. `--check` loads and checks the file, connects to the server to check its lifecycle policies (see "Server lifecycle policies" above), and exits. It does not read the passphrase. Each run reads the passphrase (and any token) from its file, opens the repository, backs each source up to its own snapshot, prunes, and closes the repository. The close destroys the data key and drops the zstd encoder and decoder, whose buffers hold file contents during a run. This does not remove file contents from memory at once. The dropped buffers are freed, not overwritten. The zstd library also decodes some data through small scratch buffers (1 KiB each) in a pool that the agent cannot clear and that every zstd decoder in the process shares. A buffer that nothing uses again is freed, not overwritten, by the second run of the Go garbage collector after its last use. Another decoder can take the buffer first, overwrite only a part of it and put it back, so the other bytes stay for longer. There is therefore no fixed time after the close by which all decoded file bytes are gone from memory. A failed run is logged and the service waits for the next. SIGTERM, SIGINT or a Windows service stop request cancels the current run, abandoning any pack upload (a rerun checks what reached the server and reuses it), closes the repository and exits 0.

### Configuration file

One JSON object (see `backup/packaging/config.example.json`). The file must be a regular file that group and others cannot write (on Windows: whose ACL grants no write right to Everyone, Authenticated Users, Users, Guests or Anonymous). Unknown settings, a missing required setting, and a passphrase or token given inline are refused, naming the setting and never its value.

| Setting | Required | Meaning |
|---|---|---|
| `connection` | yes | The backup identity's server connection: `protocol` (rest, grpc, quic, mcp, unix; default grpc), `address` (required), `tls`, `ca_file`, `cert_file`, `key_file`, `token_file`, `tenant`, `timeout`. These are the CLI's connection flags. |
| `repo` | no | The repository prefix, as `--repo`. |
| `passphrase_file` | yes | The passphrase file, under the CLI's rule: a regular file with no group or other permission (on Windows: no ACL entry for those groups). `passphrase` is refused. |
| `sources` | yes | The directories to back up, absolute paths; each run writes one snapshot per source. The backup path has no excludes yet, so there is no exclude setting. |
| `host` | no | The host name recorded in the snapshots (default: the system's). |
| `schedule` | yes | `every` or `daily`, and optional `jitter` (below). |
| `prune` | no | `connection`, the prune identity's own connection (required; the backup identity's is never used for it), `keep_last`, `keep_within`, `keep_daily`, `keep_weekly`, `keep_monthly`, `keep_yearly` (at least one) and `grace` (default 24h): the `prune` command's policy. Prune runs only after a backup run that succeeded. |
| `log_file` | no | Append the log to this file, created with no group or other permission, instead of standard error. Needed on Windows, where a service has no standard error. |
| `log_format` | no | `text` (default) or `json`. |
| `source_snapshot` | no | `method` (`none`, the default, `auto`, `lvm`, `btrfs`, `zfs`, `apfs` or `vss`), `on_failure` (`fail`, the default, or `fallback`), `dir` (the snapshot directory), `lvm.size` and `btrfs.dir`: see Source snapshots. An unknown method or an option for another method is refused. |

Durations are strings: a Go duration (`90m`, `6h`) or a whole number of days (`30d`).

### Schedule forms

- `"every": "6h"`: a fixed interval of at least 1m. The first run starts when the service starts; later runs stay on that grid.
- `"daily": "02:30"`: once a day at a local time of day, `HH:MM`, 24-hour, following daylight saving time.
- `"jitter": "30m"`: delays each run by a random time from 0 up to the jitter, which must be shorter than the period, so many hosts on one schedule do not start together.

Runs never overlap: a due time that passes while a run is still going is skipped, not queued. The scheduler rereads the wall clock at least once a minute, so a run missed while the machine slept starts once, within a minute of waking; due times missed during the sleep are not made up. The schedule keeps no state on disk: a daily run missed while the machine was off waits for the next day.

### Logging

Records are written with `log/slog`: `service started`, `next run`, `run started`, `snapshot saved` (source, snapshot ID, files, dirs, symlinks, skipped, bytes, new chunks and bytes, deduplicated chunks, packs written, duration), `backup failed`, `prune group` for each host and source directory (host, root, kept, forgotten), `prune finished` (kept, forgotten, marked, removed packs and bytes, partial packs, unused bytes, missing packs, dropped index entries, duration), `run finished` or `run failed` (snapshots, duration, error) and `service stopped`. With source snapshots on, each step is logged with its method, volume and snapshot name: `source snapshot created`, `mounted`, `unmounted`, `removed`, `leftover removed` and `leftover unmounted`, and warnings for `source snapshot sweep failed` and, under the fallback policy, `source snapshot failed; backing up the live sources`. No passphrase, key, token or credential is ever logged; errors name a secret's file, never its content.

### Linux (systemd)

`backup/packaging/systemd/objstore-backup.service` is a long-running service; the schedule is in the configuration, so there is no timer unit. It runs as the dedicated `objstore-backup` user with only `CAP_DAC_READ_SEARCH`, which lets it read every source and grants nothing else, under `NoNewPrivileges`, `ProtectSystem=strict` (the whole file system read-only), `ProtectHome=read-only`, `PrivateTmp`, `PrivateDevices`, a system call filter and the other directives in the file.

```
useradd --system --no-create-home --shell /usr/sbin/nologin objstore-backup
install -m 0755 objstore-backup /usr/local/bin/objstore-backup
install -d -m 0700 -o objstore-backup -g objstore-backup /etc/objstore-backup
install -m 0600 -o objstore-backup -g objstore-backup config.json /etc/objstore-backup/config.json
install -m 0400 -o objstore-backup -g objstore-backup passphrase /etc/objstore-backup/passphrase
install -m 0644 objstore-backup.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now objstore-backup
journalctl -u objstore-backup -f
```

### macOS (launchd)

`backup/packaging/launchd/com.github.jeremyhahn.objstore-backup.plist` is a launch daemon: launchd starts it at boot and restarts it if it fails. It runs as root, which macOS needs to read other users' files; give the binary Full Disk Access (System Settings, Privacy and Security) to read the folders macOS protects.

```
sudo install -m 0755 objstore-backup /usr/local/bin/objstore-backup
sudo install -d -m 0700 /usr/local/etc/objstore-backup
sudo install -m 0600 config.json /usr/local/etc/objstore-backup/config.json
sudo install -m 0400 passphrase /usr/local/etc/objstore-backup/passphrase
sudo install -m 0644 com.github.jeremyhahn.objstore-backup.plist /Library/LaunchDaemons/
sudo launchctl bootstrap system /Library/LaunchDaemons/com.github.jeremyhahn.objstore-backup.plist
```

### Windows (service control manager)

The binary runs as a Windows service through `golang.org/x/sys/windows/svc` when the service control manager starts it, and in the foreground otherwise. It has no install subcommand: install it with `sc.exe`, from an elevated PowerShell. It runs as LocalSystem, which can read every source. Set `log_file` (for example `C:\\ProgramData\\objstore-backup\\service.log` in the JSON) and lock the directory down to SYSTEM and Administrators, so the configuration, passphrase and token files pass the ACL check:

```
New-Item -ItemType Directory C:\ProgramData\objstore-backup
icacls C:\ProgramData\objstore-backup /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F"
Copy-Item config.json, passphrase C:\ProgramData\objstore-backup\
sc.exe create objstore-backup start= delayed-auto binPath= "\"C:\Program Files\objstore-backup\objstore-backup.exe\" service --config C:\ProgramData\objstore-backup\config.json"
sc.exe description objstore-backup "objstore-backup scheduled backup agent"
sc.exe failure objstore-backup reset= 86400 actions= restart/30000/restart/30000/restart/30000
sc.exe start objstore-backup
```

To remove it: `sc.exe stop objstore-backup`, then `sc.exe delete objstore-backup`. A stop request cancels the current run and closes the repository before the service reports stopped.

## Source snapshots

A backup of a live file system can catch a file halfway through a write, or two files out of step. With `source_snapshot` in the service configuration, or `--snapshot <method>` on `backup`, each run snapshots every volume that holds a source, once per volume, reads the sources inside the snapshots, and removes them when the run ends: on success, on failure, on cancellation and when a panic unwinds the run. The result is crash consistent: what the volume would hold had the power failed at that instant. The snapshots record the original source paths, so a restore is the same as one of a backup without a snapshot. Code: `backup/pkg/srcsnap` (`Snapshotter.Create` and `Sweep`, `Set.Path` and `Close`), with `backup.Options.ReadFrom` pointing the walk into the snapshot.

| Method | Tool | What it does | Privileges |
|---|---|---|---|
| `lvm` | `lvs`, `lvcreate`, `mount`, `umount`, `lvremove` | `lvcreate --snapshot` of the source's logical volume, sized by `lvm.size` (`--snapshot-lvm-size`; a size such as `4G` or extents such as `10%ORIGIN`, the default), mounted read-only (`nouuid` for XFS) under the snapshot directory; cleanup unmounts and runs `lvremove`. A snapshot that fills its copy-on-write space becomes invalid and the run fails. | root (`CAP_SYS_ADMIN`) |
| `btrfs` | `btrfs` | A read-only `btrfs subvolume snapshot -r` of the subvolume that holds the source, made beside it or in `btrfs.dir` (`--snapshot-btrfs-dir`), which must be on the same file system; cleanup runs `btrfs subvolume delete`. When the subvolume is the mount point itself, as with btrfs at `/home` on another root file system, the default is a private `.objstore-backup-snapshots` directory at the top of that mount, which the run creates and removes when empty, the sweep covers, and the backup never reads. Nested subvolumes and other mounts below a source are not part of the snapshot. | root |
| `zfs` | `zfs` | `zfs snapshot` of the source's dataset, read through its `.zfs/snapshot/<name>` directory; cleanup runs `zfs destroy`. A source under a bind mount of a directory in a dataset is refused before any snapshot is made: the bind mount has no `.zfs`; name the source under the dataset's own mount point. | root, or `zfs allow` of snapshot, destroy and mount |
| `apfs` | `tmutil`, `mount_apfs`, `umount` | `tmutil localsnapshot`, then `mount_apfs -s` of that snapshot read-only under the snapshot directory; cleanup unmounts and runs `tmutil deletelocalsnapshots`. macOS only. | root, and Full Disk Access |
| `vss` | Windows PowerShell | The `Win32_ShadowCopy` CIM class: `Create` with the `ClientAccessible` context, then reading through the shadow copy's `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopyN\` device; cleanup removes the shadow copy. Windows only; Microsoft documents this class for Windows Server, not for client editions. | Administrator or LocalSystem |
| `auto` | as picked | Picks per volume by file system: btrfs, zfs, apfs, NTFS or ReFS to VSS, and ext2/3/4 or XFS to LVM when the device is a device-mapper device. | as picked |

The default, `none`, reads the live sources.

- **Tools.** Each tool is resolved once, by absolute path, from the system's tool directories (never `$PATH`), and run with an argument vector, never through a shell.
- **Names.** Every snapshot, mount point and record is named `objstore-backup-` and 16 random hex digits, checked before it is used. At service start and before each run, leftovers of an interrupted run that carry the prefix are removed and logged; nothing without the prefix is ever touched.
- **Snapshot directory.** `dir` (`--snapshot-dir`) holds the mount points, the records of APFS and VSS snapshots, and a lock. Default `/run/objstore-backup` on Linux, `/var/run/objstore-backup` on macOS and `%ProgramData%\objstore-backup\snapshots` on Windows. It must be private: on Linux and macOS, a directory owned by the agent's user that group and others cannot write; on Windows, one owned by SYSTEM, Administrators or the agent's user whose DACL grants no one else write, delete, permission or ownership change, and so must every record in it. A missing directory is made so on Windows, with a protected DACL; one that is not is refused before anything in it is read.
- **Host lock.** Every run also takes a host lock, in the default snapshot directory whatever `dir` is (on Windows, under the system's ProgramData folder), so it must exist or be creatable, private, for the agent's user even when `dir` is elsewhere. The ZFS and LVM sweeps remove prefixed snapshots anywhere on the host, and the btrfs one those in its snapshot directory, the hidden one included; the host lock keeps any sweep from running beside a live run, whatever directories the two use. One snapshotting run at a time per host: a second fails as busy, it does not wait.
- **Failure policy.** `on_failure` (`--snapshot-on-failure`) is `fail`, the default: a run whose snapshot cannot be made backs nothing up and fails. `fallback` logs a warning and backs the live sources up instead. Cancellation is never a fallback.
- **No fsfreeze.** There is no `fsfreeze` mode. Freezing a mounted file system blocks every writer on it for the whole backup, which can take hours, and a process that dies while it holds the freeze leaves the file system frozen until an operator thaws it; freezing the root file system can hang the host that would thaw it. A snapshot needs a consistent point only for an instant: LVM suspends the file system for that instant itself, btrfs, ZFS and APFS snapshots are atomic without one, and VSS coordinates with writers.
- **systemd.** The shipped unit runs with `CAP_DAC_READ_SEARCH` only, which cannot make snapshots. To use them, add a drop-in (`systemctl edit objstore-backup`) that runs the service as root, or keeps the user and adds `CAP_SYS_ADMIN` to `AmbientCapabilities` and `CapabilityBoundingSet`, and that sets `PrivateDevices=no` (LVM needs `/dev/mapper`), an empty `SystemCallFilter=` to clear the unit's filter (the tools mount and make privileged calls), `ReadWritePaths=` for the btrfs snapshot directory (`ProtectSystem=strict` leaves it read-only), and `RuntimeDirectory=objstore-backup` with `RuntimeDirectoryMode=0700` for the snapshot directory.

## Standards it builds on

| Concern | Standard | Use |
|---|---|---|
| Encryption | NIST SP 800-38D (AES-GCM), AES-256 | Authenticated encryption of every chunk pack, index and snapshot object |
| Key derivation | RFC 5869 / NIST SP 800-56C (HKDF-SHA-256) | Per-purpose subkeys (chunk IDs, object IDs, packs, index, snapshots, config) from the repository data key; the pack subkey, the busiest, nears the SP 800-38D §8.3 limit of 2^32 random-nonce invocations only after 2^32 sealed chunks |
| Passphrase keys | NIST SP 800-132 (PBKDF2-HMAC-SHA-256) | Standalone mode only, where no KMS is available; Argon2id and scrypt are not FIPS-approved |
| Key wrapping | Envelope encryption through the agent's key seam | The data key is wrapped by a KEK from go-xkms (KMS or HSM), or from a local key held in go-enclave locked memory |
| FIPS | FIPS 140-3 through Go's `crypto/fips140` | The agent builds and passes its tests under `make test-fips`, like the rest of the repository |
| Chunk identity | HMAC-SHA-256 (FIPS 198-1, FIPS 180-4) keyed with a repository secret | Content-addressed deduplication without exposing plaintext hashes, which allow confirmation-of-file attacks |
| Chunking | FastCDC content-defined chunking (Xia et al., USENIX ATC 2016) | Incremental at sub-file granularity |
| Compression | Zstandard, RFC 8878 | Compress, then encrypt; compression after encryption gains nothing. `github.com/klauspost/compress` in the `backup/` module, because the standard library has no zstd |
| Backup practice | 3-2-1 rule; NIST SP 800-34 Rev. 1 (contingency planning) §3.4.2; NIST SP 800-209 (storage infrastructure security) | Off-host copy, restore testing (`verify`), retention, immutable destination |
| Ransomware resistance | S3 Object Lock, Azure immutable blob storage, GCS bucket lock | Packs are immutable and written once; prune runs from a separate identity |
| Consistency | Windows VSS; LVM, btrfs and ZFS snapshots on Linux; APFS snapshots on macOS | Optional snapshot of each source volume before the walk; no `fsfreeze` mode (see Source snapshots) |

## Not chosen

Recommending restic or kopia and serving restic's REST backend protocol from `objstore-server` was rejected. restic encrypts with AES-256-CTR plus Poly1305-AES and derives keys with scrypt, so it is not FIPS 140-3 capable and its keys cannot come from go-xkms. Kopia carries its own S3, GCS and Azure backends, which the constitution forbids a portfolio deliverable to duplicate. In both cases the binary is not ours: we cannot fix it, sign it or hold it to the portfolio's security suite, so it is not a go-objstore deliverable.

## Boundaries

- go-qrdb's database backup (`Client.Backup()` in the constitution's go-quicbaas surface) is a separate feature and is unaffected.
- The agent is its own module, `backup/`, inside go-objstore; it consumes the Go client SDK module (`api/sdks/go`) and go-enclave and nothing else first-party.
- go-objstore's root module keeps its single first-party dependency (go-enclave), and the SDK module gains none. go-xkms keys reach the agent only through the key seam, whose interface is defined in `backup/` and which go-xkms implements downward; go-objstore never imports go-xkms.
- The agent is a client only: it adds no endpoint and no change to `common.Storage`. The server gained only configurable gRPC message limits (`grpc.max_recv_msg_size`, `grpc.max_send_msg_size`), so backup packs fit in one message.
- Cloud credentials are never logged and never written into object metadata or the repository.
