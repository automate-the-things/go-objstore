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
# does not. It fails when it cannot read or parse GOMOD, and it needs no network.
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
# only while vX is the selected version of M. Go then uses that replacement and
# not "replace M => ...", whose comment counts only when no replacement names the
# selected version. The comment on a require line always counts.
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

# parsed GOMOD: prints GOMOD as the go command parses it, with its comments. A
# module path or a version that GOMOD writes as a quoted string, with or without
# escapes, is a plain word there. It fails when go cannot parse GOMOD. The go
# command in use reads the file, so that it does not download another toolchain.
parsed() {
  GOTOOLCHAIN=local "$go" mod edit -print "$1"
}

# split_comment LINE: sets _code to the part of LINE before its comment and _note
# to the text after the // that starts it, empty without a comment. A // inside
# "..." or `...`, as a replacement path may have, starts none.
split_comment() {
  _note=
  _quote=
  _tail=$1
  while [ -n "$_tail" ]; do
    case $_quote,$_tail in
      ,//*) _note=${_tail#//}; break ;;
      ,\"*) _quote=\" ;;
      ,\`*) _quote=\` ;;
      \",\\?*) _tail=${_tail#?} ;; # the character after it is escaped
      \",\"* | \`,\`*) _quote= ;;
    esac
    _tail=${_tail#?}
  done
  _code=${1%"$_tail"}
}

# held_reason TEXT MODULE VERSION: prints "held <reason>" when MODULE's require
# or replace line in TEXT, a go.mod that parsed printed, carries either comment,
# "listed" when it has a line without one, and nothing when it has no line. Of
# the replacements, only the one go uses is a line of MODULE: that of VERSION,
# the selected version, or without one that of every version. Lines of other
# directives, such as exclude, are ignored.
held_reason() {
  _block=
  _state=
  _required=
  _exact=
  _exact_why=
  _every_why=
  while IFS= read -r _line; do
    split_comment "$_line"
    _rest=$_code
    _rest=${_rest#"${_rest%%[![:space:]]*}"}
    if [ -n "$_block" ]; then
      case $_rest in ')'*) _block=; continue ;; esac
      _directive=$_block
    else
      _directive=${_rest%%[[:space:]\(]*}
      _rest=${_rest#"$_directive"}
      _rest=${_rest#"${_rest%%[![:space:]]*}"}
      case $_rest in
        '('*')'*) continue ;;
        '('*) _block=$_directive; continue ;;
      esac
    fi
    case $_directive in require | replace) ;; *) continue ;; esac
    _word=${_rest%%[[:space:]]*}
    [ "$_word" = "$2" ] || continue
    _why=
    case $_note in
      ' held:'* | ' indirect; held:'*)
        _why=${_note#*held:}
        _why=${_why#"${_why%%[![:space:]]*}"}
        ;;
    esac
    # On a replace line, the word after the module is => or the version replaced.
    case $_directive in
      replace)
        _rest=${_rest#"$_word"}
        _rest=${_rest#"${_rest%%[![:space:]]*}"}
        case ${_rest%%[[:space:]]*} in
          '=>') _state=listed _every_why=$_why ;;
          "$3") _state=listed _exact=yes _exact_why=$_why ;;
        esac
        ;;
      *) _state=listed _required=${_required:-$_why} ;;
    esac
  done <<EOF
$1
EOF
  if [ -n "$_required" ]; then
    _why=$_required
  elif [ -n "$_exact" ]; then
    _why=$_exact_why
  else
    _why=$_every_why
  fi
  if [ -n "$_why" ]; then
    printf '%s\n' "held $_why"
  elif [ -n "$_state" ]; then
    printf '%s\n' "$_state"
  fi
}

if [ "${1:-}" = --held ]; then
  [ $# -eq 4 ] && [ -n "$3" ] && [ -n "$4" ] || die "usage: $prog --held GOMOD MODULE VERSION"
  [ -f "$2" ] && [ -r "$2" ] || die "$2: cannot read it"
  text=$(parsed "$2") || die "$2: cannot parse it"
  state=$(held_reason "$text" "$3" "$4")
  case $state in held*) printf '%s\n' "${state#held }" ;; esac
  exit 0
fi

[ $# -gt 0 ] || set -- . backup api/sdks/go examples/encryption
bad=0
for dir in "$@"; do
  gomod=$dir/go.mod
  [ -f "$gomod" ] || die "$gomod: no such file"
  text=$(parsed "$gomod") || die "$gomod: cannot parse it"
  behind=$(cd "$dir" && "$go" list -m -u \
    -f '{{if and (not .Main) .Update}}{{.Path}} {{.Version}} {{.Update.Version}}{{end}}' all) ||
    die "go list -m -u all failed in $dir"
  while read -r mod cur latest; do
    [ -n "$mod" ] || continue
    state=$(held_reason "$text" "$mod" "$cur")
    case $state in
      '') ;;
      held*) printf '%s\n' "$prog: $gomod: $mod $cur is held below $latest: ${state#held }" ;;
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
