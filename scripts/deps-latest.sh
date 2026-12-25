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
# back is kept, and the error names its path. A file with no new content is not
# replaced. A new file replaces the old one in one step. Where mv cannot exchange
# two names, the old file is moved away first, and its name is absent for a moment.
#
# A program that had an old file open can write to it at any time, also after the
# last check. So a run that replaces or removes a file keeps the old one as the
# .live file in a directory .deps-latest.* of its own, and names it. A run that
# puts a file back keeps the new one, which was in place for a moment, in the same
# way, and the error names it: it is the .live or the .edit file. The same is true
# for a file that was moved away when another program then takes its name. Such a
# directory can be deleted. A run that puts no new file in place and removes none leaves no
# directory, but for a file that the error names.
#
# One run at a time: the directory .deps-latest.lock is the lock. A killed run can
# leave it behind; remove it by hand when no run is active. If only one of the two
# files is new then, or one is absent, the old one is the .live file in the
# newest directory .deps-latest.*.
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

# The lock and the copies are beside the originals, so that mv replaces a file in
# one step and ln can link it. The go command ignores a directory whose name starts with a dot.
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

# The .old copies are the state at the start, also of the files go works on.
for file in go.mod go.sum; do
  [ -f "$file" ] || continue
  cp -p "$file" "$tmp/$file.old"
  cp -p "$tmp/$file.old" "$tmp/$file"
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

# present PATH: succeeds when PATH is there, also as a link to a missing file.
present() {
  [ -e "$1" ] || [ -L "$1" ]
}

# changes FILE: succeeds when the run has another content for FILE, or adds or
# removes it.
changes() {
  if [ -f "$tmp/$1.old" ] && [ -f "$tmp/$1" ]; then
    ! cmp -s "$tmp/$1.old" "$tmp/$1"
  else
    [ -f "$tmp/$1.old" ] || [ -f "$tmp/$1" ]
  fi
}

# as_before FILE PATH: succeeds when PATH is as FILE was at the start. A symbolic
# link is not: the script starts only without one.
as_before() {
  if [ -f "$tmp/$1.old" ]; then
    [ ! -L "$2" ] && cmp -s "$tmp/$1.old" "$2"
  else
    ! present "$2"
  fi
}

# untouched FILE PATH: succeeds when PATH is FILE as at the start, and still the
# file that .live links to, if there is a .live.
untouched() {
  as_before "$1" "$2" || return 1
  ! present "$tmp/$1.live" || [ "$2" -ef "$tmp/$1.live" ]
}

# in_place FILE PATH: succeeds when PATH is FILE as the script leaves it.
in_place() {
  if [ -f "$tmp/$1" ]; then
    [ ! -L "$2" ] && cmp -s "$tmp/$1" "$2"
  else
    ! present "$2"
  fi
}

# replace COPY FILE TEST: puts COPY, a file in $tmp, in place as FILE. The caller
# has just checked FILE with TEST, which is untouched or in_place. An exchange
# also shows which file was replaced: another than the checked one goes back. What
# has the name before that is kept as .edit, also COPY itself: a program that
# opened it can still write to it. Only an unchanged .live stays where it is, and
# put_back names it. Without an exchange, FILE is moved away and checked there, and
# ln refuses a file made meanwhile; the file moved away is then kept as .edit.
replace() {
  if [ -z "$exchange" ]; then
    remove "$2" "$3" || return 1
    ! ln "$tmp/$1" "$2" || return 0
    what=removed
    [ "$1" != "$2.live" ] || what="replaced new"
    ln "$tmp/$2.edit" "$2" || kept="$kept; the $what $2 is $tmp/$2.edit"
    return 1
  fi
  cp -p "$tmp/$1" "$tmp/$1.at" && mv -f --exchange -T "$tmp/$1" "$2" || return 1
  ! "$3" "$2" "$tmp/$1" || return 0
  what="replaced new"
  mv -f --exchange -T "$tmp/$1" "$2" || what=edited
  if [ -L "$tmp/$1" ] || ! cmp -s "$tmp/$1.at" "$tmp/$1"; then
    what=edited
  elif [ "$1" = "$2.live" ]; then
    return 1
  fi
  mv -f "$tmp/$1" "${tmp:?}/$2.edit"
  mv -f "$tmp/$1.at" "${tmp:?}/$1"
  kept="$kept; the $what $2 is $tmp/$2.edit"
  return 1
}

# remove FILE TEST: moves FILE away, and back when it is not the checked one. Some
# ln follow a symbolic link; such a link is kept as .edit.
remove() {
  mv -f "$1" "$tmp/$1.edit" || return 1
  ! "$2" "$1" "$tmp/$1.edit" || return 0
  if ! ln "$tmp/$1.edit" "$1" || { [ -L "$tmp/$1.edit" ] && [ ! -L "$1" ]; }; then
    kept="$kept; the edited $1 is $tmp/$1.edit"
  fi
  return 1
}

# put_back FILE: undoes what the script did to FILE, but leaves an edit or a
# deletion by another program. It adds to kept what is then only in $tmp. That is
# also the new file it takes away: a program that opened it can still write to it.
# An exchange leaves that file under the name of the copy, .live; remove, also as
# the first step of a replace without an exchange, moves it to .edit.
put_back() {
  case $placed in *" $1 "*) ;; *) return 0 ;; esac
  if in_place "$1" "$1"; then
    displaced=$tmp/$1.edit
    if [ ! -f "$tmp/$1" ]; then
      displaced=
      ln "$tmp/$1.live" "$1"
    elif [ -f "$tmp/$1.live" ]; then
      [ -z "$exchange" ] || displaced=$tmp/$1.live
      replace "$1.live" "$1" in_place
    else
      remove "$1" in_place
    fi && {
      [ -z "$displaced" ] || kept="$kept; the replaced new $1 is $displaced"
      return 0
    }
    ! in_place "$1" "$1" || kept="$kept; the new $1 is in place"
  fi
  [ ! -f "$tmp/$1.live" ] || kept="$kept; the old $1 is $tmp/$1.live"
}

# undo MESSAGE: puts both files back and stops.
undo() {
  put_back go.sum
  put_back go.mod
  [ -z "$kept" ] || trap 'rm -rf "$lock"' EXIT
  die "$1$kept"
}

# edited FILE: stops because another program changed FILE.
edited() {
  undo "$1 changed during the run; run it again"
}

# The hard link .live keeps the old file when its name gets the new one, and it
# shows what a program writes to the old file. All files are checked before the
# first is replaced. From here a signal must not stop the script between the two.
trap '' HUP INT TERM
placed=
kept=
# Not every mv, kernel and file system can exchange two names.
exchange=
echo new >"$tmp/one"
: >"$tmp/two"
if mv -f --exchange -T "$tmp/one" "$tmp/two" 2>/dev/null &&
  [ -e "$tmp/one" ] && [ -s "$tmp/two" ]; then
  exchange=yes
fi
for file in go.mod go.sum; do
  if [ -f "$tmp/$file.old" ] && changes "$file"; then
    ln "$file" "$tmp/$file.live" || {
      untouched "$file" "$file" || edited "$file"
      undo "cannot replace $file"
    }
  fi
done
for file in go.mod go.sum; do
  untouched "$file" "$file" || edited "$file"
done
for file in go.sum go.mod; do
  changes "$file" || continue
  untouched "$file" "$file" || edited "$file"
  if [ ! -f "$tmp/$file" ]; then
    remove "$file" untouched
  elif [ -f "$tmp/$file.old" ]; then
    replace "$file.new" "$file" untouched
  else
    # Without an old file, ln refuses one made meanwhile.
    ln "$tmp/$file.new" "$file"
  fi || {
    untouched "$file" "$file" || edited "$file"
    undo "cannot replace $file"
  }
  placed="$placed $file "
done
# A program that had the old file open can have written to it, and the first new
# file can have changed while the second was put in place. A write after these
# comparisons is not seen: that is why the old files are kept below.
for file in go.mod go.sum; do
  if [ -f "$tmp/$file.live" ]; then
    as_before "$file" "$tmp/$file.live" || edited "$file"
  fi
  in_place "$file" "$file" || edited "$file"
done

# The run has succeeded. Only the replaced and removed files stay in $tmp.
old=
for file in go.mod go.sum; do
  [ ! -f "$tmp/$file.live" ] || old="$old $tmp/$file.live"
done
[ -n "$old" ] || exit 0
trap 'rm -rf "${lock:?}"' EXIT
for file in "$tmp"/*; do
  case $file in
    *.live) ;;
    *) rm -f "${file:?}" || : ;;
  esac
done
printf '%s\n' "deps-latest: the old files are kept for a late write by another program and can be deleted:$old"
