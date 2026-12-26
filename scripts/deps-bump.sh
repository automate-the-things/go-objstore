#!/bin/sh
# deps-bump.sh — move every module requirement that is behind its latest release
# without a documented reason to that release. `make deps-bump` runs it, and the
# scheduled scan (.github/workflows/scans.yml) opens a pull request with the
# result.
#
# Usage: scripts/deps-bump.sh [module-dir ...]   (from the repository root;
#        default: every module in the tree)
#
# scripts/deps-check.sh decides which requirements are behind, which are held,
# and which module proxy is used. A release younger than 7 days is no failure there,
# so it is not taken here, but go get can still select a young version that another
# update itself requires. A held requirement stays at its version and
# keeps its comment, and the go and toolchain lines stay as they are: an update
# that changes one of them fails.
#
# An update can add a requirement that is itself behind, so the check runs again
# after each round of updates, until nothing is behind. It fails when the same
# requirements are behind at the same versions a second time. The modules of the tree
# replace each other by directory, so a change in one can make another untidy:
# go mod tidy runs in all of them until no go.mod or go.sum changes.
#
# All of this happens in a copy of the go.mod, go.sum and .go files. The new
# go.mod and go.sum files come into the tree when nothing is behind any more and
# every check has passed, so a run that fails or is interrupted before that
# changes no file of the tree. The replacement is all or nothing: each old file
# gets the name FILE.deps-bump-old.PID until all new files are in place, and when a
# step fails or another program has changed a file, the old files go back, with the
# edit of that program. An old file that cannot go back keeps that name, and the
# message names it. After a kill -9 at this step the old files have it too.
set -eu

die() {
  printf '%s\n' "deps-bump: $*" >&2
  exit 1
}

go=${GOCMD:-go}
check=$(cd "$(dirname "$0")" && pwd)/deps-check.sh
GOWORK=off
export GOWORK
GOPROXY=$("$check" --proxy) || die "cannot tell which module proxy to use"
export GOPROXY

# go_lines DIR ...: prints the go and toolchain lines of each go.mod, after DIR.
go_lines() {
  for _dir in "$@"; do
    _text=$("$go" mod edit -print "$_dir/go.mod") || die "$_dir: cannot parse go.mod"
    printf '%s\n' "$_text" | while read -r _word _version _; do
      case $_word in go | toolchain) printf '%s\n' "$_dir $_word $_version" ;; esac
    done
  done
}

# there FILE: tells whether something has this name, also a broken symbolic link.
there() {
  [ -e "$1" ] || [ -L "$1" ]
}

# intact FILE: tells whether the displaced FILE, if there was one, still has the
# content from before the run.
intact() {
  [ ! -f "$work/before/$1" ] || cmp -s "$work/before/$1" "$1$old"
}

# undo REASON: puts every displaced file back, the last one first, and stops with
# REASON. A file in place that is not the one this run wrote is left there (mv -n),
# and the message names it and its displaced file.
undo() {
  _kept=$(tac "$work/changed" | while IFS= read -r _file; do
    if there "$_file$old"; then
      _how=-n
      ! cmp -s "$stage/$_file" "$_file" || _how=-f
      if ! mv "$_how" -T "${_file:?}${old:?}" "${_file:?}" || there "$_file$old"; then
        printf '%s' "; $_file is not put back, its old content is in $_file$old"
      fi
    elif [ ! -f "$work/before/$_file" ] && ! there "$_file$new" && there "$_file"; then
      # A new file that this run put in place, where there was none.
      if ! cmp -s "$stage/$_file" "$_file" || ! rm -f "${_file:?}"; then
        printf '%s' "; $_file is not removed, there was none before"
      fi
    fi
  done)
  die "$1, so the old files are put back$_kept"
}

# lost OLD NEW: prints the lines of OLD that NEW does not have.
lost() {
  printf '%s\n' "$1" | grep -vxF -e "$2" || :
}

# same_go DIR ...: stops when a go or toolchain line is not as at the start. It
# names the modules that need the new go version, when go can list them.
same_go() {
  _now=$(go_lines "$@") || exit 1
  [ "$_now" != "$go_before" ] || return 0
  _new=$(lost "$_now" "$go_before")
  _at=$(lost "$go_before" "$_now" && printf '%s\n' "$_new")
  _at=${_at%% *}
  _needs=
  case $_new in
    *' go '*)
      _version=${_new#* go }
      _version=${_version%%[!0-9a-z.]*}
      _needs=$(cd "$_at" && "$go" list -m \
        -f "{{if and (not .Main) (eq .GoVersion \"$_version\")}} {{.Path}}@{{.Version}}{{end}}" all) || _needs=
      ;;
  esac
  die "$_at: the update changes a go or toolchain line; new: ${_new:-none}${_needs:+; needed by:$_needs}"
}

# sums DIR ...: prints a checksum of each go.mod and go.sum.
sums() {
  for _dir in "$@"; do
    for _file in "$_dir/go.mod" "$_dir/go.sum"; do
      [ ! -f "$_file" ] || cksum "$_file"
    done
  done
}

# tree_sums: prints a checksum of every go.mod and go.sum below this directory,
# without those of the work directory.
tree_sums() {
  find . \( -name .git -o -samefile "$work" \) -prune -o \( -name go.mod -o -name go.sum \) -type f -exec cksum {} +
}

# tidy DIR ...: runs go mod tidy in every module until a pass changes nothing.
tidy() {
  _passes=$(($# + 1))
  _before=
  _after=$(sums "$@")
  while [ "$_before" != "$_after" ]; do
    [ "$_passes" -gt 0 ] || die "go mod tidy still changes a file of: $*"
    _passes=$((_passes - 1))
    _before=$_after
    for _dir in "$@"; do
      (cd "$_dir" && "$go" mod tidy) || die "$_dir: go mod tidy failed"
    done
    _after=$(sums "$@")
  done
}

# The work directory has the copy, the list of the files to replace and the text
# to print at the end. It also has the files as they were before the run. A new file
# is next to the old one until it takes its place. TMPDIR can be a relative path or
# a directory of the tree, so the work directory gets an absolute path, is left out
# of the copy, and has the temporary files of go too.
root=$PWD
work=$(mktemp -d) || die "cannot make a temporary directory"
work=$(cd "$work" && pwd -P) || die "cannot use the temporary directory"
TMPDIR=$work
export TMPDIR
stage=$work/tree
new=.deps-bump.$$
old=.deps-bump-old.$$
cleanup() {
  [ ! -f "$work/changed" ] || while IFS= read -r _file; do
    rm -f "${root:?}/${_file:?}${new:?}"
  done <"$work/changed"
  rm -rf "${work:?}"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

for dir in "$@"; do
  case /$dir/ in //* | */../*) die "$dir: not a directory below the repository root" ;; esac
done
mkdir "$stage"
sums_before=$(tree_sums) || die "cannot read the go.mod and go.sum files"
find . \( -name .git -o -samefile "$work" \) -prune -o \
  \( -name go.mod -o -name go.sum -o -name '*.go' \) -type f \
  -exec cp -p --parents -t "$stage" {} + || die "cannot copy the modules"
cp -Rp "$stage" "$work/before" || die "cannot keep a copy of the files"
cd "$stage"

rounds=0
while :; do
  state=$("$check" --list "$@") || die "deps-check.sh cannot list the modules, see its message"
  held=$(printf '%s\n' "$state" | grep '^held ') || held=
  if [ "$rounds" -eq 0 ]; then
    # The directories, so that the default is only in deps-check.sh.
    # shellcheck disable=SC2046 # one word for each directory
    set -- $(printf '%s\n' "$state" | while read -r kind dir _; do
      [ "$kind" != module ] || printf '%s\n' "$dir"
    done)
    held_before=$held
    go_before=$(go_lines "$@") || exit 1
  fi
  moved=$(lost "$held_before" "$held")
  [ -z "$moved" ] || die "the update moves a held module or drops its hold: $moved"
  behind=$(printf '%s\n' "$state" | grep '^behind ') || break
  # One line for each state, to find it again as a whole.
  seen=$(printf '%s\n' "$behind" | tr '\n' '|')
  if [ "$rounds" -gt 0 ] && grep -qxF -e "$seen" "$work/seen"; then
    die "the updates go round in a circle, still behind after $rounds rounds: $behind"
  fi
  printf '%s\n' "$seen" >>"$work/seen"
  rounds=$((rounds + 1))

  for dir in "$@"; do
    updates=$(printf '%s\n' "$behind" | while read -r _ at module _ latest; do
      [ "$at" != "$dir" ] || printf '%s\n' "$module@$latest"
    done)
    [ -n "$updates" ] || continue
    # shellcheck disable=SC2086 # one word for each module
    (cd "$dir" && "$go" get $updates) || die "$dir: go get failed for:" $updates
    same_go "$@"
    printf '%s\n' "$behind" | while read -r _ at module current latest; do
      [ "$at" != "$dir" ] || printf '%s\n' "deps-bump: $dir: $module $current -> $latest"
    done >>"$work/moves"
  done
  tidy "$@"
  same_go "$@"
done
if [ "$rounds" -eq 0 ]; then
  echo "deps-bump: nothing is behind"
  exit 0
fi

cd "$root"
[ "$(tree_sums)" = "$sums_before" ] || die "a go.mod or go.sum file changed during the run, so no file is replaced"
for dir in "$@"; do
  for file in "$dir/go.mod" "$dir/go.sum"; do
    if [ ! -f "$stage/$file" ] || cmp -s "$stage/$file" "$work/before/$file"; then continue; fi
    ! there "$file$old" || die "$file$old: an old file of another run has this name"
    printf '%s\n' "$file" >>"$work/changed"
    cp -p "$stage/$file" "$file$new" || die "$file: cannot write the new file next to it"
  done
done
# A signal does not stop the replacement halfway.
trap '' HUP INT TERM
while IFS= read -r file; do
  if [ -f "$work/before/$file" ]; then
    mv -f -T "${file:?}" "${file:?}${old:?}" || undo "$file: cannot rename it"
    intact "$file" || undo "$file: another program changed it during the run"
  fi
  # ln refuses a file that another program made meanwhile.
  { ln -T "${file:?}${new:?}" "${file:?}" && rm -f "${file:?}${new:?}"; } ||
    undo "$file: cannot put the new file in its place"
done <"$work/changed"
# A program that had an old file open can have changed it after its rename.
while IFS= read -r file; do
  intact "$file" || undo "$file: another program changed it during the run"
done <"$work/changed"
while IFS= read -r file; do
  rm -f "${file:?}${old:?}" || printf '%s\n' "deps-bump: $file$old: cannot remove this old file" >&2
done <"$work/changed"
cat "$work/moves"
