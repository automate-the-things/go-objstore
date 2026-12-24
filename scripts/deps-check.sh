#!/bin/sh
# deps-check.sh — fail when a module a go.mod requires is behind its latest
# release without a documented reason (handbook devops.md §9).
#
# Usage: scripts/deps-check.sh [module-dir ...]   (from the repository root;
#        default: every module in the tree)
#        scripts/deps-check.sh --held GOMOD MODULE VERSION
#
# The second form is the query `make deps-latest` uses. It prints the reason
# when GOMOD holds MODULE at VERSION, the selected version, and nothing when it
# does not. It fails when it cannot read GOMOD, and it needs no network.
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
# the word "held" further on in a comment.
#
# A hold covers the version that is selected. For a replaced module `go list
# -m -u all` reports the selected version, the one on the left of the =>, and
# looks for its update under the original path; the replacement's own path and
# version are only in .Replace. So the comment on "replace M vX => ..." counts
# only while vX is the selected version of M. The comment on "replace M => ..."
# counts for every version, and so does the one on a require line.
#
# It needs the module proxy: with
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

# held_reason GOMOD MODULE VERSION: prints "held <reason>" when MODULE's require
# or replace line in GOMOD carries either comment, "listed" when it has a line
# without one, and nothing when GOMOD does not require MODULE. The comment on a
# replacement of another version than VERSION, the selected one, does not count.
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
    _state=listed
    # On a replace line, the word after the module is => or the version replaced.
    case ${_rest%%//*} in
      *[[:space:]]'=>'[[:space:]]*)
        _rest=${_rest#"$2"}
        _rest=${_rest#"${_rest%%[![:space:]]*}"}
        case ${_rest%%[[:space:]]*} in '=>' | "$3") ;; *) continue ;; esac
        ;;
    esac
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
  done <"$1"
  [ -z "$_state" ] || echo "$_state"
}

if [ "${1:-}" = --held ]; then
  [ $# -eq 4 ] && [ -n "$3" ] && [ -n "$4" ] || die "usage: $prog --held GOMOD MODULE VERSION"
  [ -f "$2" ] && [ -r "$2" ] || die "$2: cannot read it"
  state=$(held_reason "$2" "$3" "$4") || die "$2: cannot parse it"
  case $state in held*) echo "${state#held }" ;; esac
  exit 0
fi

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
    state=$(held_reason "$gomod" "$mod" "$cur")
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
