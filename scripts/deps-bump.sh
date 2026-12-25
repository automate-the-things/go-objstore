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
# and which module proxy is used. A held requirement stays at its version and
# keeps its comment, and the go and toolchain lines stay as they are: an update
# that changes one of them fails.
#
# An update can add a requirement that is itself behind, so the check runs again
# after each round of updates, until nothing is behind. The modules of the tree
# replace each other by directory, so a change in one can make another untidy:
# go mod tidy runs in all of them until no go.mod or go.sum changes.
#
# With nothing behind no file changes. A failure stops the script and leaves the
# go.mod and go.sum files as they are at that moment: restore them with git.
set -eu

die() {
  printf '%s\n' "deps-bump: $*" >&2
  exit 1
}

go=${GOCMD:-go}
check=${0%/*}/deps-check.sh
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
  [ "$rounds" -lt 5 ] || die "still behind after $rounds rounds of updates: $behind"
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
    done
  done
  tidy "$@"
  same_go "$@"
done
[ "$rounds" -gt 0 ] || echo "deps-bump: nothing is behind"
