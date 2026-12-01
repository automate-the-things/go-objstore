# depscheck: the shared deps-check tool

**Version: depscheck v1.1.0** (2026-11-16, owner ruling 732; v1.0.0 2026-11-14, ruling 640, owner decision 222 (a))

`depscheck` is `make deps-check`, the latest-version stage of the CI standard
([ci-standard.md](../../../conventions/ci-standard.md) §1,
[devops.md](../../../conventions/devops.md) §9). It is also `make deps-bump`,
the bump that the scheduled [`scans.yml`](../../github-actions/scans.yml) fix PR (ruling 742 (1); `deps-bump.yml` before it)
carries. It is a stdlib-only Go command with no module of its own, built from
go-trusted-platform's `scripts/depscheck` with its behaviour and tests kept.

## What it checks

| Mode | Fails when | Reports, without failing |
|---|---|---|
| Full gate (no `-base`, `-lag fail`), used by the deps-bump verify (from ci.yml v1.40, ruling 732, CI's schedule and dispatch runs add `-lag report`) | A direct requirement or replace is behind its latest version, its go.mod line has no reason comment, and the latest release is at least 7 days old | A held line with its reason; a release under 7 days old (`fresh`) |
| `-base <commit>`, used on a pull request (the base sha) or a push (`before`) | The same lag, but only on a line the change adds or whose path or version it changes compared with `<commit>`. A module with no go.mod at `<commit>` is new, so every line in it counts as added | A lag on a line the change did not touch: `behind, untouched by this change: … reported, not failed (ruling 640)` |
| `-lag report` (v1.1.0, ruling 732; with either of the above), used by ci.yml v1.40 on every event | Only a fork replace (a replace to another module path) or a pseudo-version with no reason comment, on a line the change adds or bumps (every line with no `-base`); a touched pseudo-version fails even with nothing newer or a newer release under 7 days old | Every other lag behind a newer upstream release, touched or not: `behind: … reported, not failed; the scheduled deps-bump PR carries it (ruling 732)`. `-lag fail`, the default, is the gate above. `-lag report` with `-bump`, or any other value, is a usage error |
| `-vuln` (with any of the above) | A version that `govulncheck -scan module` reports vulnerable of a module with a require line (direct or `// indirect`) in that directory's go.mod, touched or not | A finding on the standard library or the toolchain (`stdlib go1.27.0: GO-…, the portfolio-wide toolchain pass carries it`; the security job gates reachable stdlib findings), and one on a module in the build list with no require line (an indirect-only module) |
| `-bump` | Never fails on a lag. For each requirement that the full gate would fail, it runs `go get path@latest`, then runs `go mod tidy` in each module directory that moved, prints `bumped path old -> new` and exits 0. A replace that would move is printed as a hand edit. The caller then re-runs the check | — |

The latest version of a first-party module (`-first-party`, default
`github.com/jeremyhahn/`) is its highest tag, `-alpha` prereleases included. For
a third-party requirement it is the go command's own Update answer. A fork
replace always needs its reason comment.

Exit status:

| Code | Meaning |
|---|---|
| 0 | Pass |
| 1 | An undocumented lag |
| 2 | A lookup, git or govulncheck failure, or a usage error. GOPROXY=off counts, and so does a govulncheck that is missing or prints no scan, so an offline check never passes silently |
| 3 | The report could not be written |
| 4 | A vulnerable version of a required module |

When several apply, 2 wins over 4, and 4 wins over 1.

## Adopting it in a repository

1. Copy the `.go` files and `testdata/` into `scripts/depscheck/`. The
   repository's own module builds them; the directory has no go.mod.
   `TestParsesThisRepository` then parses the repository's `go.mod`.
2. Use these Makefile targets. `DEPS_CHECK_MODULES` lists the module
   directories (`.` and, for example, `sdk/go`). `GOVULNCHECK` defaults to
   `govulncheck` on the toolchain image's PATH.

   ```make
   DEPS_CHECK_MODULES ?= .
   GOVULNCHECK ?= govulncheck

   .PHONY: deps-check deps-bump
   deps-check:
   	$(GO) run ./scripts/depscheck -go $(GO) $(if $(DEPS_CHECK_BASE),-base $(DEPS_CHECK_BASE)) $(if $(DEPS_CHECK_LAG),-lag $(DEPS_CHECK_LAG)) -vuln -govulncheck $(GOVULNCHECK) $(if $(DEPS_CHECK_VULN_TAGS),-vuln-tags $(DEPS_CHECK_VULN_TAGS)) $(DEPS_CHECK_MODULES)

   deps-bump:
   	$(GO) run ./scripts/depscheck -go $(GO) -bump $(DEPS_CHECK_MODULES)
   ```

   `govulncheck -scan module` takes no package pattern and loads the
   directory it runs in, so depscheck runs it in the module's first package
   directory with Go files (`go list ./...`), not the module root, which may
   have none. A module whose every file is behind a build tag (a conformance
   suite, say) sets `DEPS_CHECK_VULN_TAGS` to that tag; without it the scan
   fails with exit 2. Tags do not change what a module scan reports.

   `DEPS_CHECK_LAG` is a make variable too: ci.yml v1.40 passes `report`
   on every event and deps-bump.yml v1.1.0 passes `fail` (ruling 732).
   From ci-template v1.42 (ruling 742 (1)) ci.yml runs no deps-check, and
   scans.yml v1.0.0 passes `fail`.

   `DEPS_CHECK_BASE` is a make variable. ci.yml v1.39 passes it on the
   command line, and an empty or unset value runs the full gate. The shell
   form `$${DEPS_CHECK_BASE:+-base $$DEPS_CHECK_BASE}` also works when the
   value comes from the environment.
3. Take ci.yml v1.42 and `scans.yml` v1.0.0 (v1.40 and `deps-bump.yml`
   v1.1.0 before ruling 742 (1)) from
   [`../../github-actions/`](../../github-actions/README.md), in the same CI-file
   PR. Under -base the tool reads `<commit>:<dir>/go.mod` with
   `git -c safe.directory=*`, so the checkout must hold that commit. ci.yml
   fetches it at depth 1.
4. Delete the repository's old `scripts/deps-check.sh`, or its inline Makefile
   deps-check code, in that PR. Only this tool remains.

## Testing

```sh
mkdir /tmp/dc && cp -r *.go testdata /tmp/dc && cd /tmp/dc &&
  printf 'module example.com/depscheck\n\ngo 1.27\n' > go.mod &&
  gofmt -l . && go vet ./... && go test ./...
```

The tests fake the module source, git, govulncheck and `go get`, so they need
no network. `TestGitBase` runs the real git against a temporary repository and
skips when git is missing. `TestRunFailsLoudlyOffline` runs the real go command
with GOPROXY=off.
