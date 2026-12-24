#!/bin/sh
# deps-check.sh — fail when a module a go.mod requires is behind its latest
# release without a documented reason (handbook devops.md §9).
#
# Usage: scripts/deps-check.sh [module-dir ...]   (from the repository root;
#        default: every module in the tree)
#
# Every module each go.mod requires, direct and indirect, first-party and
# third-party, is compared with its latest release by `go list -m -u`. One held
# below latest passes only when its require or replace line in that go.mod ends
# in one of the comments
#
#     // held: <reason>
#     // indirect; held: <reason>
#
# and the reason is not empty. The second is the form the go command keeps for
# an indirect requirement. Nothing else counts: not "// indirect" alone, and not
# the word "held" further on in a comment. It needs the module proxy: with
# GOPROXY off, the devcontainer's default, it uses
# https://proxy.golang.org,direct.
set -eu

prog=${0##*/}
die() {
  echo "$prog: $*" >&2
  exit 1
}

go=${GOCMD:-go}
GOWORK=off
export GOWORK
case ${GOPROXY:-} in off) GOPROXY=https://proxy.golang.org,direct; export GOPROXY ;; esac

# held_reason GOMOD MODULE: prints "held <reason>" when MODULE's require or
# replace line in GOMOD carries either comment, "listed" when it has a line
# without one, and nothing when GOMOD does not require MODULE.
held_reason() {
  _state=
  while IFS= read -r _line || [ -n "$_line" ]; do
    _rest=${_line#"${_line%%[![:space:]]*}"}
    case $_rest in
      require[[:space:]]* | replace[[:space:]]*)
        _rest=${_rest#*[[:space:]]}
        _rest=${_rest#"${_rest%%[![:space:]]*}"}
        ;;
    esac
    case $_rest in "$2"[[:space:]]*) ;; *) continue ;; esac
    _note=
    case $_line in *//*) _note=${_line#*//} ;; esac
    case $_note in
      ' held:'* | ' indirect; held:'*)
        _why=${_note#*held:}
        _why=${_why#"${_why%%[![:space:]]*}"}
        if [ -n "$_why" ]; then
          echo "held $_why"
          return 0
        fi
        ;;
    esac
    _state=listed
  done <"$1"
  [ -z "$_state" ] || echo "$_state"
}

[ $# -gt 0 ] || set -- . backup api/sdks/go examples/encryption
bad=0
for dir in "$@"; do
  gomod=$dir/go.mod
  [ -f "$gomod" ] || die "$gomod: no such file"
  behind=$(cd "$dir" && "$go" list -m -u \
    -f '{{if and (not .Main) .Update}}{{.Path}} {{.Version}} {{.Update.Version}}{{end}}' all) ||
    die "go list -m -u all failed in $dir"
  while read -r mod cur latest; do
    [ -n "$mod" ] || continue
    state=$(held_reason "$gomod" "$mod")
    case $state in
      '') ;;
      held*) echo "$prog: $gomod: $mod $cur is held below $latest: ${state#held }" ;;
      *)
        echo "$prog: $gomod: $mod $cur is behind $latest, with no '// held: <reason>' or '// indirect; held: <reason>' comment" >&2
        bad=$((bad + 1))
        ;;
    esac
  done <<EOF
$behind
EOF
done
[ "$bad" -eq 0 ] || die "$bad module(s) behind their latest release without a documented reason"
echo "$prog: every required module is at its latest release or held with a reason"
