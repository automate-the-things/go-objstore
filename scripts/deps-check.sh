#!/bin/sh
# deps-check.sh — fail when a module a go.mod requires is behind its latest
# release without a documented reason (handbook devops.md §9). A release younger
# than 7 days is reported and is no failure.
#
# Usage: scripts/deps-check.sh [module-dir ...]   (from the repository root;
#        default: every module in the tree)
#        scripts/deps-check.sh --held GOMOD MODULE VERSION
#        scripts/deps-check.sh --list [module-dir ...]
#        scripts/deps-check.sh --proxy
#
# The second form is the query `make deps-latest` uses. It prints the reason
# when GOMOD holds MODULE at VERSION, the selected version, and nothing when it
# does not. It fails when it cannot read or parse GOMOD, or when a require line
# holds MODULE at another version, and it needs no network.
#
# The last two are for `make deps-bump`. --list makes the same comparison, and
# prints its result as words, one line for each of these:
#
#     module DIR                            a module directory it reads
#     behind DIR MODULE VERSION LATEST      behind without a documented reason
#     young DIR MODULE VERSION LATEST       the same, but LATEST is younger than 7 days
#     held DIR MODULE VERSION REASON        held, also when VERSION is the latest
#
# There a module that is behind is no failure, but a hold on another version than
# the selected one is. --proxy prints the GOPROXY value the check uses.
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
# The age of a release is the time since the one the module proxy gives for it. At
# exactly 7 days it is old, and so is a release without a time. The age changes
# nothing for a held module, and a hold on another version stays an error. make
# deps-bump asks for no young release, but go get can still select one that another
# update itself requires.
#
# A hold covers the version that is selected. For a replaced module `go list
# -m -u all` reports the selected version, the one on the left of the =>, and
# looks for its update under the original path; the replacement's own path and
# version are only in .Replace. So the comment on "replace M vX => ..." counts
# only while vX is the selected version of M. Go then uses that replacement and
# not "replace M => ...", whose comment counts only when no replacement names the
# selected version. The comment on a require line counts only while the version on
# that line is the selected one. When another module selects a higher version, the
# reason was given for a version that is not in use: that is an error, also when
# the selected version is the latest.
#
# It needs the module proxy, and never fetches from a source host unless the
# caller asks for that. With GOPROXY unset or empty go would use
# https://proxy.golang.org,direct, so a module the proxy misses would come from
# its source host; with GOPROXY off, the devcontainer's default, it would find
# nothing. In these three cases the check uses https://proxy.golang.org alone.
# Another value stays as it is, from the environment or from the go env file.
set -eu

prog=${0##*/}
die() {
  echo "$prog: $*" >&2
  exit 1
}

go=${GOCMD:-go}
GOWORK=off
export GOWORK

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
# "listed" when it has a line without one, and nothing when it has no line. It
# prints "stale <version>" when a require line with either comment has another
# version than VERSION, the selected version. Of the replacements, only the one go
# uses is a line of MODULE: that of VERSION, or without one that of every version.
# Lines of other directives, such as exclude, are ignored.
held_reason() {
  _block=
  _state=
  _required=
  _stale=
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
    # The word after the module is the version, or => on a replace line without one.
    _rest=${_rest#"$_word"}
    _rest=${_rest#"${_rest%%[![:space:]]*}"}
    _version=${_rest%%[[:space:]]*}
    case $_directive in
      replace)
        case $_version in
          '=>') _state=listed _every_why=$_why ;;
          "$3") _state=listed _exact=yes _exact_why=$_why ;;
        esac
        ;;
      *)
        _state=listed
        if [ "$_version" = "$3" ]; then
          _required=${_required:-$_why}
        elif [ -n "$_why" ]; then
          _stale=$_version
        fi
        ;;
    esac
  done <<EOF
$1
EOF
  if [ -n "$_stale" ]; then
    printf '%s\n' "stale $_stale"
    return 0
  fi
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
  case $state in
    stale*) die "$2: $3 is held at ${state#stale }, but $4 is selected" ;;
    held*) printf '%s\n' "${state#held }" ;;
  esac
  exit 0
fi

# go env gives the value of the go env file when the environment has none, and
# the built-in default when neither has one. Both can be the same text, so only
# the file tells whether the caller asked for the direct fetch.
proxy=${GOPROXY:-}
if [ -z "$proxy" ]; then
  proxy=$(GOTOOLCHAIN=local "$go" env GOPROXY) || die "go env GOPROXY failed"
  if [ "$proxy" = https://proxy.golang.org,direct ]; then
    goenv=$(GOTOOLCHAIN=local "$go" env GOENV) || die "go env GOENV failed"
    case $goenv in
      '' | off) proxy= ;;
      *) grep -q '^GOPROXY=' -- "$goenv" 2>/dev/null || proxy= ;;
    esac
  fi
fi
case $proxy in '' | off) proxy=https://proxy.golang.org ;; esac
GOPROXY=$proxy
export GOPROXY

list=
case ${1:-} in
  --proxy)
    printf '%s\n' "$GOPROXY"
    exit 0
    ;;
  --list)
    list=yes
    shift
    ;;
esac

[ $# -gt 0 ] || set -- . backup api/sdks/go examples/encryption
bad=0
now=$(date +%s)
for dir in "$@"; do
  gomod=$dir/go.mod
  [ -f "$gomod" ] || die "$gomod: no such file"
  text=$(parsed "$gomod") || die "$gomod: cannot parse it"
  modules=$(cd "$dir" && "$go" list -m -u \
    -f '{{if not .Main}}{{.Path}} {{.Version}}{{if .Update}} {{.Update.Version}}{{if .Update.Time}} {{.Update.Time.Unix}}{{end}}{{end}}{{end}}' all) ||
    die "go list -m -u all failed in $dir"
  [ -z "$list" ] || printf '%s\n' "module $dir"
  while read -r mod cur latest released; do
    [ -n "$mod" ] || continue
    # A module without an update needs no hold, but it must not have a stale one.
    # Most are not in go.mod.
    if [ -z "$latest" ]; then
      case $text in *"$mod "*) ;; *) continue ;; esac
    fi
    state=$(held_reason "$text" "$mod" "$cur")
    case $state in
      stale*)
        echo "$prog: $gomod: $mod is held at ${state#stale }, but $cur is selected" >&2
        bad=$((bad + 1))
        continue
        ;;
    esac
    age=behind
    [ $((now - ${released:-0})) -ge $((7 * 24 * 60 * 60)) ] || age=young
    if [ -n "$list" ]; then
      case $state in
        '') ;;
        held*) printf '%s\n' "held $dir $mod $cur ${state#held }" ;;
        *) [ -z "$latest" ] || printf '%s\n' "$age $dir $mod $cur $latest" ;;
      esac
      continue
    fi
    [ -n "$latest" ] || continue
    case $state in
      '') ;;
      held*) printf '%s\n' "$prog: $gomod: $mod $cur is held below $latest: ${state#held }" ;;
      *) if [ "$age" = young ]; then
          printf '%s\n' "$prog: $gomod: $mod $cur is behind $latest, released less than 7 days ago, not a failure"
          continue
        fi
        echo "$prog: $gomod: $mod $cur is behind $latest, with no '// held: <reason>' or '// indirect; held: <reason>' comment" >&2
        bad=$((bad + 1))
        ;;
    esac
  done <<EOF
$modules
EOF
done
[ "$bad" -eq 0 ] || die "$bad module(s) behind their latest release without a documented reason, or held at another version"
[ -z "$list" ] || exit 0
echo "$prog: every required module is at its latest release, held with a reason, or behind a release younger than 7 days"
