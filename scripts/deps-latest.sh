#!/bin/sh
# deps-latest.sh — move the first-party modules go.mod requires to their highest
# tag, prereleases included. `make deps-latest` runs it.
#
# Usage: scripts/deps-latest.sh   (from the repository root)
#
# A module go.mod holds with a reason (scripts/deps-check.sh) stays at its
# version. A hold on another version than the selected one stops the script. One go get names every update and every held module at its current
# version, so go refuses an update that needs a newer held module. A module
# replaced by a local directory is not updated.
#
# go get and go mod tidy work on copies of go.mod and go.sum. The copies replace
# the two files only when every step has passed and each held module still has
# its version and its reason, and only while go.mod and go.sum are as they were at
# the start: an edit made during the run stays, and the run fails. After a failure
# the two files are as they were, with such an edit. A file that cannot be put
# back is kept, and the error names its path.
#
# One run at a time: the directory .deps-latest.lock is the lock. A killed run can
# leave it behind; remove it by hand when no run is active. If go.mod or go.sum is
# missing then, it is the .live file in the directory .deps-latest.*.
set -eu

die() {
  printf '%s\n' "deps-latest: $*" >&2
  exit 1
}

go=${GOCMD:-go}
check=${0%/*}/deps-check.sh
GOWORK=off
export GOWORK

# A relative link would break when it is moved into the directory of the copies.
for file in go.mod go.sum; do
  [ ! -L "$file" ] || die "$file is a symbolic link; replace it with a regular file"
done
[ -f go.mod ] && [ -r go.mod ] || die "go.mod: cannot read it"

# The lock and the copies are beside the originals, so that mv and ln move a file
# in one step. The go command ignores a directory whose name starts with a dot.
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

# The .old copies are the state at the start, also of the files go works on. The
# files are put in place with ln at the end, so stop now if it cannot link them.
for file in go.mod go.sum; do
  [ -f "$file" ] || continue
  cp -p "$file" "$tmp/$file.old"
  cp -p "$tmp/$file.old" "$tmp/$file"
  ln "$file" "$tmp/$file.link" || die "cannot make a hard link to $file"
done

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

# The new files are put in place as .new, a second copy: a program that then
# writes to go.sum does not change the first, with which put_back compares it.
for file in go.mod go.sum; do
  [ ! -f "$tmp/$file" ] || cp -p "$tmp/$file" "$tmp/$file.new"
done

# present PATH: succeeds when PATH is there, also as a link to a missing file. A
# relative link has no target once it is moved into $tmp.
present() {
  [ -e "$1" ] || [ -L "$1" ]
}

# as_before FILE: succeeds when FILE, moved aside to .live, is as at the start. A
# link is not: the script starts only without one.
as_before() {
  if [ -f "$tmp/$1.old" ]; then
    [ ! -L "$tmp/$1.live" ] && cmp -s "$tmp/$1.old" "$tmp/$1.live"
  else
    ! present "$tmp/$1.live"
  fi
}

# link_back COPY FILE: puts COPY, a file or a link in $tmp, in place as FILE.
link_back() {
  ln "$tmp/$1" "$2" && { [ ! -L "$tmp/$1" ] || [ -L "$2" ]; }
}

# put_back FILE: undoes what the script did to FILE, but leaves an edit in it. It
# adds to kept what is then only in $tmp. The ln of GNU and of BusyBox on Linux
# links to a symbolic link itself, so a link comes back with its target. Another
# ln can follow it, and then the link is kept.
put_back() {
  case $placed in *" $1 "*) _new=yes ;; *) _new= ;; esac
  if [ -n "$_new" ]; then
    if mv -f "$1" "$tmp/$1.undo"; then
      if [ -L "$tmp/$1.undo" ] || ! cmp -s "$tmp/$1" "$tmp/$1.undo"; then
        link_back "$1.undo" "$1" || kept="$kept; the edited $1 is $tmp/$1.undo"
      fi
    elif present "$1"; then
      kept="$kept; the new $1 is in place"
    fi
  fi
  present "$tmp/$1.live" || return 0
  if ! present "$1" && link_back "$1.live" "$1"; then
    return 0
  fi
  # Another file is there. It replaces the old one, but not an edit of that, and
  # an edit of the new file does not have the old content.
  if ! present "$1" || [ -n "$_new" ] || ! as_before "$1"; then
    kept="$kept; the old $1 is $tmp/$1.live"
  fi
}

# undo MESSAGE: puts both files back and stops.
undo() {
  kept=
  put_back go.sum
  put_back go.mod
  [ -z "$kept" ] || trap 'rm -rf "$lock"' EXIT
  die "$1$kept"
}

# Each file is moved aside before it is compared, so that no program can change
# it after that under its name, and ln does not replace a file made meanwhile.
# From here a signal must not stop the script between the two files.
trap '' HUP INT TERM
placed=
for file in go.mod go.sum; do
  if present "$file"; then
    mv -f "$file" "$tmp/$file.live" || undo "cannot replace $file"
  fi
  as_before "$file" || undo "$file changed during the run; run it again"
done
for file in go.sum go.mod; do
  if [ -f "$tmp/$file.new" ] && ln "$tmp/$file.new" "$file"; then
    placed="$placed $file "
  elif present "$file"; then
    undo "$file changed during the run; run it again"
  elif [ -f "$tmp/$file.new" ]; then
    undo "cannot replace $file"
  fi
done
# A program that had the old file open before the move can still write to it, and
# the first new file can change while the second is put in place.
for file in go.mod go.sum; do
  as_before "$file" || undo "$file changed during the run; run it again"
  if [ -f "$tmp/$file" ]; then
    [ ! -L "$file" ] && cmp -s "$tmp/$file" "$file"
  else
    ! present "$file"
  fi || undo "$file changed during the run; run it again"
done
