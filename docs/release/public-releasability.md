# Public releasability

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

What the public release of this repository ships, and the gate that keeps it
true. Everything tracked here is published except the private development workflow,
which `.gitattributes` excludes (below).

## The rule

No published file names the private development fleet or its owner. Four
classes:

| Class | What it covers | Use instead |
|---|---|---|
| `lab-address` | An address on the fleet subnet | RFC 5737 documentation addresses: `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` |
| `lab-host` | A fleet hostname | The role, not the machine: `server.example.com`, `agent-01`, `build-01.example` |
| `owner-path` | A path under the owner's home directory | A repository-relative path, or `/var/lib`, `/srv`, `/home/agent` |
| `owner-account` | The owner's account name on its own | A role (`operator`, `agent`) or the module path |

The fleet's values are not in the tree. The rules load at test time
from the file named by the `LABSTRINGS_PATTERNS` environment variable; in CI
that file is the `RELEASABILITY_PATTERNS` secret. With the variable unset there
are no rules and the gate finds nothing. Nothing the gate prints, a finding, a
subtest name or a loader error, carries a rule or a matched value.

CI's `lint` and `image` jobs each write the `RELEASABILITY_PATTERNS` secret to a
0600 file in the runner's temp directory, copy it read-only into each no-network
toolchain stage, and remove it at the end of the job; a push to main without the
secret fails, and any other run without it, such as a fork pull request, goes
on without rules. The Go test accepts any well-formed class (`[a-z][a-z0-9-]{0,31}`),
and one outside the four above carries general guidance (remove the value or use a
documentation value). The `lint` job's own check accepts fewer classes (see [The gate](#the-gate)).

Not a violation: RFC 1918 literals outside the fleet subnet, which tests use
as opaque addresses that are never dialed, and the module path
`github.com/jeremyhahn/...`: the module and GitHub owner is public.

## Development tooling stays private

`CLAUDE.md` and `AGENTS.md` (at any depth), `.claude/` and `.serena/` are the
agent development workflow. `.gitattributes` marks each `export-ignore`, which
every archive git builds applies (`git archive`, a forge's tag tarball).
`.dockerignore` carries the same four entries. The gate does not scan them.

Not covered: the Go module zip and a push of this repository's history do not
honour `export-ignore`. The public tree must be produced as an export
(`git archive` of the release commit).

## The gate

`internal/labstrings` is test-only. It scans the content of every published file
(`git ls-files` minus the export-ignored paths), not file names, and
reports each offending line with its file, line, class and what to use instead
(never the matched text). It skips a binary file (a NUL byte in the first 8000
bytes), and the test is skipped when `git` cannot run. It runs as
`TestTheTrackedTreeIsPubliclyReleasable` inside `make test` and, in CI, inside
`make coverage` in the `image` job. A pull request that changes no code runs it
alone in the `lint` job. There is no separate target.

The `lint` job also has a second check, `Releasability (private patterns)`. It
runs `git grep -I -i -E` over every tracked text file, the export-ignored ones
included, with the same secret and prints only `path:line`. It ignores case; the
Go test matches case as the rule states it. It accepts the classes `coord-host`, `internal-email`,
`lab-address`, `lab-host` and `owner-path`, each with an optional `/i` suffix,
and fails on any other, and on a secret that holds no rule. The Go test refuses the `/i` suffix. A line in the
secret must therefore use one of those five classes without a suffix, and a
regexp that both Go and `grep -E` accept. A line with `owner-account` works only
in a local patterns file.

```
LABSTRINGS_PATTERNS=/abs/path/to/patterns.tsv go test ./internal/labstrings/
```

Other tests cover the patterns, the waiver, the allow-list, the manifest, the
`.gitattributes` export-ignore list (checked with a real `git archive`) and the
`.dockerignore` entries.

### Accepting a line

Prefer rewriting the line. A waiver is for a line whose purpose is the value
itself: an inline comment on the line, or the
line above, in the file's own comment syntax:

```
lab-string-ok: <reason>
```

The reason is what makes it a waiver; `lab-string-ok:` with nothing after it is
not one. The `lint` job's own check accepts a waiver only on the matched line
itself, with a reason that starts with a letter or a digit, so put it there. The second mechanism is `defaultAllowList`, for a file that cannot carry
a comment. Every entry needs a reason and at least one class, and may only name the gate's own files
(`internal/labstrings/`). It is empty.

### Adding a fleet value

Add one line to the patterns file (and the `RELEASABILITY_PATTERNS` secret),
never to the tree. One rule per line, `class<TAB>regexp`; blank lines and `#`
lines are skipped. In a local file the class is any well-formed class name; in
the secret it is one of the five that both checks accept. The path must be
absolute and name a regular file (not a symlink) of at most 1 MiB. A malformed
class, an empty regexp or one that does not compile fails the gate with the
file and line number only. The scan's needle and the guidance are derived from
the rule, not written by hand.
