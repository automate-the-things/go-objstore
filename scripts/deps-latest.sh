#!/bin/sh
# deps-latest.sh — move the first-party modules go.mod requires to their highest
# tag, prereleases included. `make deps-latest` runs it.
#
# Usage: scripts/deps-latest.sh   (from the repository root)
#
# A module go.mod holds with a reason (scripts/deps-check.sh) stays at its
# version. One go get names every update and every held module at its current
# version, so go refuses an update that needs a newer held module. A module
# replaced by a local directory is not updated.
#
# go get and go mod tidy work on copies of go.mod and go.sum. The copies replace
# the two files only when every step has passed and each held module still has
# its version and its reason, and only while go.mod and go.sum are as they were at
# the start: an edit made during the run stays, and the run fails. After a failure
# the script has not changed the two files.
#
# One run at a time: the directory .deps-latest.lock is the lock. A killed run can
# leave it behind; remove it by hand when no run is active.
set -eu

die() {
  printf '%s\n' "deps-latest: $*" >&2
  exit 1
}

go=${GOCMD:-go}
check=${0%/*}/deps-check.sh
GOWORK=off
export GOWORK

[ -f go.mod ] && [ -r go.mod ] || die "go.mod: cannot read it"

# The lock and the copies are beside the originals, so that mv replaces a file in
# one step. The go command ignores a directory whose name starts with a dot.
lock=./.deps-latest.lock
tmp=
trap 'exit 1' HUP INT TERM
if ! mkdir "$lock"; then
  [ -d "$lock" ] || die "cannot make the lock directory $lock"
  die "another run has the lock; when no run is active, remove the directory $lock"
fi
trap 'rm -rf "$tmp" "$lock"' EXIT
tmp=$(mktemp -d ./.deps-latest.XXXXXX)
mod=$tmp/go.mod
sum=$tmp/go.sum

# The .old copies are the state at the start, also of the files go works on.
cp -p go.mod "$mod.old"
cp -p "$mod.old" "$mod"
if [ -f go.sum ]; then
  cp -p go.sum "$sum.old"
  cp -p "$sum.old" "$sum"
fi

# as_before FILE: succeeds when the live FILE is as it was at the start.
as_before() {
  if [ -f "$tmp/$1.old" ]; then
    cmp -s "$tmp/$1.old" "$1"
  else
    [ ! -e "$1" ]
  fi
}

# Each entry is path@version@kind. The kind is local for a module replaced by a
# local directory; for another it is true when the requirement is indirect.
entries=$("$go" list -modfile="$mod" -m -f '{{if not .Main}}{{.Path}}@{{.Version}}@{{if and .Replace (not .Replace.Version)}}local{{else}}{{.Indirect}}{{end}}{{end}}' all)
new=
held=
held_local=
for entry in $entries; do
  at=${entry%@*}
  path=${at%@*}
  current=${at##*@}
  why=$("$check" --held "$mod" "$path" "$current")
  case $entry in
    *@local)
      [ -z "$why" ] || held_local="$held_local $at"
      continue
      ;;
  esac
  if [ -n "$why" ]; then
    printf '%s\n' "deps-latest: $path stays at $current, held: $why"
    held="$held $at"
    continue
  fi
  case $entry in github.com/jeremyhahn/*@false) ;; *) continue ;; esac
  # The output is the path and then its versions, the path alone without a tag.
  versions=$("$go" list -modfile="$mod" -m -versions "$path") ||
    die "cannot list the versions of $path"
  latest=${versions##* }
  if [ -n "$latest" ] && [ "$latest" != "$path" ] && [ "$latest" != "$current" ]; then
    new="$new $path@$latest"
  fi
done

if [ -n "$new" ]; then
  set --
  for at in $new $held; do
    set -- "$@" "$at"
  done
  "$go" get -modfile="$mod" "$@"
fi
"$go" mod tidy -modfile="$mod"

# go mod tidy drops a requirement no package needs, and its comment with it. The
# module can still be selected at the same version through another module.
now=$("$go" list -modfile="$mod" -m -f '{{.Path}}@{{.Version}}' all)
for at in $held $held_local; do
  printf '%s\n' "$now" | grep -qxF "$at" || die "go mod tidy did not keep the held $at"
  before=$("$check" --held "$mod.old" "${at%@*}" "${at##*@}")
  after=$("$check" --held "$mod" "${at%@*}" "${at##*@}")
  [ "$before" = "$after" ] || die "go mod tidy did not keep the hold on $at: $before"
done

# From here a signal must not stop the script between the two files.
trap '' HUP INT TERM
for file in go.mod go.sum; do
  as_before "$file" || die "$file changed during the run; run it again"
done
if [ -f "$sum" ]; then
  mv -f "$sum" go.sum || die "cannot replace go.sum"
fi
if ! mv -f "$mod" go.mod; then
  if [ -f "$sum.old" ]; then
    mv -f "$sum.old" go.sum || {
      trap 'rm -rf "$lock"' EXIT
      die "cannot replace go.mod or put go.sum back; the old go.sum is $sum.old"
    }
  else
    rm -f go.sum || die "cannot replace go.mod or remove the new go.sum"
  fi
  die "cannot replace go.mod"
fi
