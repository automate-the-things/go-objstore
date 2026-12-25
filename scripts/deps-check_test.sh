#!/usr/bin/env bash
# Tests for deps-check.sh: a module behind its latest release passes only with a
# held comment that gives a reason. A stub go reports the update and the real go
# parses go.mod, so no network is needed. Run: scripts/deps-check_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
script=$here/deps-check.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

mod=example.com/dep
goroot=$(go env GOROOT)
mkdir -p "$tmp/bin" "$tmp/mod"
fail=0

# Stub go: answers `go list -m -u ...` with the lines of $tmp/updates and leaves
# `go mod edit -print`, `go env GOPROXY` and `go env GOENV` to the real go.
cat >"$tmp/bin/go" <<EOF
#!/bin/sh
case "\$1 \$2 \$3" in
  'list -m -u')
    echo "\${GOPROXY-unset}" >"$tmp/goproxy"
    exec cat "$tmp/updates" ;;
  'mod edit -print' | 'env GOPROXY ' | 'env GOENV ') exec "$goroot/bin/go" "\$@" ;;
esac
echo "stub go: unexpected arguments: \$*" >&2
exit 1
EOF
chmod +x "$tmp/bin/go"

# Isolated environment: PATH holds only the stub dir plus the system dirs.
run() {
	env -i HOME="$tmp" PATH="$tmp/bin:/usr/bin:/bin" \
		sh "$script" "$tmp/mod" >"$tmp/out" 2>"$tmp/err"
}

check() { # name, expected rc, actual rc
	if [ "$2" != "$3" ]; then
		echo "FAIL: $1 (want rc=$2, got rc=$3)"
		fail=1
	else
		echo "ok: $1"
	fi
}

expect() { # name, file, text the file must contain
	if ! grep -qF -- "$3" "$2"; then
		echo "FAIL: $1 did not print: $3"
		fail=1
	fi
}

# Release times on both sides of the 7 days, from the clock of this run.
week=$(($(date +%s) - 7 * 24 * 60 * 60))
young=$((week + 3600))
old_enough=$((week - 3600))

gomod() { # the requirement's trailing comment, may be empty
	printf 'module example.com/m\n\ngo 1.26\n\nrequire (\n\t%s v1.0.0%s\n)\n' \
		"$mod" "${1:+ $1}" >"$tmp/mod/go.mod"
}

accepted() { # name, comment, reason
	gomod "$2"
	run
	check "$1 passes" 0 $?
	expect "$1" "$tmp/out" "$mod v1.0.0 is held below v1.1.0: $3"
}

refused() { # name, comment
	gomod "$2"
	run
	check "$1 is refused" 1 $?
	expect "$1" "$tmp/err" "$mod v1.0.0 is behind v1.1.0"
	expect "$1" "$tmp/err" "'// held: <reason>' or '// indirect; held: <reason>'"
}

echo "$mod v1.0.0 v1.1.0" >"$tmp/updates"

accepted "direct held" "// held: waits for #1" "waits for #1"
accepted "indirect held" "// indirect; held: waits for #1" "waits for #1"

refused "not held" ""
refused "indirect without a reason" "// indirect"
refused "direct held with an empty reason" "// held:"
refused "direct held with a blank reason" "// held:  "
refused "indirect held with an empty reason" "// indirect; held:"
refused "indirect held with a blank reason" "// indirect; held:  "
refused "the word held in another comment" "// was held: until #1"
refused "the word held after indirect" "// indirect; not held: see #1"
refused "a held comment inside a comment" "// indirect // held: waits for #1"

# A release younger than 7 days is reported and is no failure. The age changes
# nothing for a hold.
echo "$mod v1.0.0 v1.1.0 $young" >"$tmp/updates"
gomod ""
run
check "a release one hour younger than 7 days passes" 0 $?
expect "a release one hour younger than 7 days" "$tmp/out" \
	"$mod v1.0.0 is behind v1.1.0, released less than 7 days ago, not a failure"
accepted "a hold below a young release" "// held: waits for #1" "waits for #1"
for released in "$old_enough" "" -62135596800; do
	echo "$mod v1.0.0 v1.1.0 $released" >"$tmp/updates"
	refused "a release with the time '$released'" ""
done
echo "$mod v1.0.1 v1.1.0 $young" >"$tmp/updates"
gomod "// held: waits for #1"
run
check "a hold on another version with a young release is refused" 1 $?
expect "a hold on another version with a young release" "$tmp/err" \
	"$mod is held at v1.0.0, but v1.0.1 is selected"
echo "$mod v1.0.0 v1.1.0" >"$tmp/updates"

# The single-line require and replace forms carry the comment too.
printf 'module example.com/m\n\nrequire %s v1.0.0 // indirect; held: one line\n' \
	"$mod" >"$tmp/mod/go.mod"
run
check "indirect held on a single-line require passes" 0 $?

printf 'module example.com/m\n\nrequire %s v1.0.0 // indirect\n\nreplace %s => ../dep // held: in-repo\n' \
	"$mod" "$mod" >"$tmp/mod/go.mod"
run
check "held on the replace line passes" 0 $?

# A held comment on a replacement counts only for the version that is selected,
# v1.0.0 here. The requirement itself carries no hold.
replaced() { # the lines after the requirement
	printf 'module example.com/m\n\ngo 1.26\n\nrequire %s v1.0.0\n\n%s\n' \
		"$mod" "$1" >"$tmp/mod/go.mod"
	run
}

replace_accepted() { # name, replace lines
	replaced "$2"
	check "$1 passes" 0 $?
	expect "$1" "$tmp/out" "$mod v1.0.0 is held below v1.1.0: a fork"
}

replace_refused() { # name, replace lines
	replaced "$2"
	check "$1 is refused" 1 $?
	expect "$1" "$tmp/err" "$mod v1.0.0 is behind v1.1.0"
}

block() { # the lines of a replace block
	printf 'replace (\n'
	printf '\t%s\n' "$@"
	printf ')'
}

inactive="$mod v0.9.0 => example.com/fork v0.9.1 // held: old fork"
prefix="$mod v1.0.0-rc.1 => example.com/fork v0.9.1 // held: old fork"
target="$mod v0.9.0 => $mod v1.0.0 // held: old fork"
active="$mod v1.0.0 => example.com/fork v1.0.1 // held: a fork"
every="$mod => ../dep // held: a fork"

replace_refused "a hold on a replacement of another version" "replace $inactive"
replace_refused "a hold on another version in a block" "$(block "$inactive")"
replace_refused "a hold on a version the selected one starts" "replace $prefix"
replace_refused "a hold with the selected version on the right" "replace $target"
replace_accepted "a hold on the replacement of the selected version" "replace $active"
replace_accepted "a hold on the selected version in a block" "$(block "$active")"
replace_accepted "a hold on the selected version after another" \
	"$(block "$inactive" "$active")"
replace_accepted "a hold on a replacement of every version" "replace $every"
replace_accepted "a hold on every version in a block" "$(block "$every")"

# With a replacement of the selected version and one of every version, go uses
# the first, so only its comment counts, whichever comes first in go.mod.
exact="$mod v1.0.0 => example.com/fork v1.0.1"
wildcard="$mod => ../dep"
unused="// held: not in use"
lines() { # the replacements, one single-line directive each
	printf 'replace %s\n' "$@"
}
for form in lines block; do
	replace_refused "a hold on every version before the selected one ($form)" \
		"$($form "$wildcard $unused" "$exact")"
	replace_refused "a hold on every version after the selected one ($form)" \
		"$($form "$exact" "$wildcard $unused")"
	replace_accepted "a hold on the selected version after every version ($form)" \
		"$($form "$wildcard $unused" "$active")"
	replace_accepted "a hold on the selected version before every version ($form)" \
		"$($form "$active" "$wildcard $unused")"
	replace_accepted "a hold on every version after another version ($form)" \
		"$($form "$inactive" "$every")"
done

# Only require and replace directives carry a hold. A held comment on an excluded
# version says nothing about the selected one, and an excluded module that is not
# required is not checked.
query() { # name, the reason --held must print, may be empty
	got=$(sh "$script" --held "$tmp/mod/go.mod" "$mod" v1.0.0)
	check "$1: --held" 0 $?
	if [ "$got" != "$2" ]; then
		echo "FAIL: $1: --held printed: $got"
		fail=1
	fi
}

# A reason that echo would take as an option or as an escape is printed as it is.
for reason in -n -e -neE "a\\tb\\\\c \\c d\\"; do
	accepted "the reason $reason" "// held: $reason" "$reason"
	query "the reason $reason" "$reason"
done

# A held require below the selected version, v1.0.0, is an error, with or without
# an update of the module and beside a replacement with a hold of its own.
stale() { # name, the go.mod lines
	for updates in "$mod v1.0.0 v1.1.0" "$mod v1.0.0"; do
		echo "$updates" >"$tmp/updates"
		printf 'module example.com/m\n\n%s\n' "$2" >"$tmp/mod/go.mod"
		run
		check "$1 is refused ($updates)" 1 $?
		expect "$1 ($updates)" "$tmp/err" \
			"go.mod: $mod is held at v0.9.0, but v1.0.0 is selected"
	done
	echo "$mod v1.0.0 v1.1.0" >"$tmp/updates"
	sh "$script" --held "$tmp/mod/go.mod" "$mod" v1.0.0 >"$tmp/out" 2>"$tmp/err"
	check "$1: --held is refused" 1 $?
	expect "$1: --held" "$tmp/err" \
		"go.mod: $mod is held at v0.9.0, but v1.0.0 is selected"
	[ ! -s "$tmp/out" ]
	check "$1: --held prints no reason" 0 $?
}
for note in "// held: waits for #1" "// indirect; held: waits for #1"; do
	stale "a require below the selected version $note" "require $mod v0.9.0 $note"
	stale "a require below the selected version in a block $note" \
		"$(printf 'require (\n\t%s v0.9.0 %s\n)' "$mod" "$note")"
	stale "a require below the selected version beside a replacement $note" \
		"$(printf 'require %s v0.9.0 %s\n\nreplace %s' "$mod" "$note" "$active")"
done

# Without a hold on the require line, its version does not matter.
printf 'module example.com/m\n\nrequire %s v0.9.0\n\nreplace %s\n' \
	"$mod" "$active" >"$tmp/mod/go.mod"
run
check "a replacement with a hold above the required version passes" 0 $?
query "a replacement with a hold above the required version" "a fork"

# A module at its latest release may keep its hold.
echo "$mod v1.0.0" >"$tmp/updates"
gomod "// held: waits for #1"
run
check "a hold at the latest release passes" 0 $?
echo "$mod v1.0.0 v1.1.0" >"$tmp/updates"

old="$mod v0.9.0 // held: a bad release"
single="exclude $old"
exclusions="$(printf 'exclude (\n\t%s\n)' "$old")"
tight="$(printf 'exclude(\n\t%s\n)' "$old")"
for excluded in "$single" "$exclusions" "$tight"; do
	form=$(printf '%s\n' "$excluded" | head -n 1)
	replace_refused "a hold on an excluded version ($form)" "$excluded"
	query "a hold on an excluded version ($form)" ""

	replace_accepted "a hold on a replacement after an exclusion ($form)" \
		"$(printf '%s\n\n%s' "$excluded" "$(block "$active")")"
	query "a hold on a replacement after an exclusion ($form)" "a fork"

	printf 'module example.com/m\n\ngo 1.26\n\n%s\n' "$excluded" >"$tmp/mod/go.mod"
	run
	check "an excluded module that is not required passes ($form)" 0 $?
	query "an excluded module that is not required ($form)" ""
done

# Without a require line, a replacement makes go.mod list the module only when go
# uses it for the selected version.
unrequired() { # the replacements
	printf 'module example.com/m\n\ngo 1.26\n\n%s\n' "$1" >"$tmp/mod/go.mod"
	run
}
for form in lines block; do
	name="a replacement of another version, not required ($form)"
	for replacement in "$mod v0.9.0 => example.com/fork v0.9.1" "$inactive"; do
		unrequired "$($form "$replacement")"
		check "$name passes" 0 $?
		query "$name" ""
	done
	for replacement in "$exact" "$wildcard"; do
		name="an active replacement, not required ($form): $replacement"
		unrequired "$($form "$replacement")"
		check "$name is refused" 1 $?
		expect "$name" "$tmp/err" "$mod v1.0.0 is behind v1.1.0"
		unrequired "$($form "$replacement // held: a fork")"
		check "$name with a hold passes" 0 $?
		query "$name with a hold" "a fork"
	done
done

# go.mod allows a module path and a version as a Go string in double quotes, which
# may have escapes.
for path in "\"$mod\"" '"example.com/\x64ep"' '"\u0065xample.com/\144ep"'; do
	for note in "" " // held: quoted"; do
		reason=${note#" // held: "}
		want=1
		[ -z "$reason" ] || want=0

		printf 'module example.com/m\n\nrequire %s v1.0.0%s\n' \
			"$path" "$note" >"$tmp/mod/go.mod"
		run
		check "a single-line require of $path$note" "$want" $?
		query "a single-line require of $path$note" "$reason"

		printf 'module example.com/m\n\nrequire (\n\t%s v1.0.0%s\n)\n' \
			"$path" "$note" >"$tmp/mod/go.mod"
		run
		check "a require of $path in a block$note" "$want" $?
		query "a require of $path in a block$note" "$reason"

		for form in lines block; do
			for version in "" ' v1.0.0' ' "v1.0.0"' ' "\x761.0.0"'; do
				replaced "$($form "$path$version => ../dep$note")"
				check "a replacement of $path$version ($form)$note" "$want" $?
				query "a replacement of $path$version ($form)$note" "$reason"
			done
			replaced "$($form "$path \"v0.9.0\" => ../dep$note")"
			check "a replacement of another version of $path ($form)$note" 1 $?
			query "a replacement of another version of $path ($form)$note" ""
		done
	done
done

# A // inside a quoted replacement path starts no comment. Only the comment after
# the path can hold the module, whatever the path has after its //.
for target in '"../dep//sub"' '"../dep// held: a path"' '"../dep// indirect; held: a path"' \
	'"../a \"dep\"// held: a path"'; do
	for form in lines block; do
		for replacement in "$mod => $target" "$mod v1.0.0 => $target"; do
			name="a quoted path, $replacement ($form)"
			replace_refused "$name" "$($form "$replacement")"
			query "$name" ""
			replace_refused "$name // indirect" "$($form "$replacement // indirect")"
			query "$name // indirect" ""
			for note in "// held: a fork" "// indirect; held: a fork"; do
				replace_accepted "$name $note" "$($form "$replacement $note")"
				query "$name $note" "a fork"
			done
		done
	done
done

# A reason may have quotes and a // of its own.
replaced "replace $mod => \"../dep//sub\" // held: see \"a // b\""
check "a reason with quotes passes" 0 $?
query "a reason with quotes" 'see "a // b"'

# Reading go.mod leaves it as it is, also one that go would format in another way.
printf 'module example.com/m\nrequire(\n%s   v1.0.0 // held: quoted\n)\n' \
	"$path" >"$tmp/mod/go.mod"
cp "$tmp/mod/go.mod" "$tmp/before"
run
check "a go.mod that is not formatted passes" 0 $?
query "a go.mod that is not formatted" "quoted"
cmp "$tmp/before" "$tmp/mod/go.mod"
check "the check leaves go.mod as it was" 0 $?

# --held needs no network, also for a go.mod of a later Go release than this one.
printf 'module example.com/m\n\ngo 1.999\n\nrequire %s v1.0.0 // held: later\n' \
	"$mod" >"$tmp/mod/go.mod"
got=$(cd "$tmp/mod" && GOTOOLCHAIN=auto GOPROXY=off GOFLAGS='' \
	sh "$script" --held go.mod "$mod" v1.0.0)
check "--held with a go.mod of a later Go release" 0 $?
if [ "$got" != later ]; then
	echo "FAIL: --held with a go.mod of a later Go release printed: $got"
	fail=1
fi

# A go.mod that go cannot parse fails, whether or not a module has an update.
unparsed() { # name, a line go refuses
	printf 'module example.com/m\n\nrequire %s v1.0.0 // held: a fork\n\n%s\n' \
		"$mod" "$2" >"$tmp/mod/go.mod"
	run
	check "$1 is refused" 1 $?
	expect "$1" "$tmp/err" "go.mod: cannot parse it"
	sh "$script" --held "$tmp/mod/go.mod" "$mod" v1.0.0 >"$tmp/out" 2>"$tmp/err"
	check "$1: --held is refused" 1 $?
	expect "$1: --held" "$tmp/err" "go.mod: cannot parse it"
}
for updates in "$mod v1.0.0 v1.1.0" ""; do
	echo "$updates" >"$tmp/updates"
	unparsed "a path with an unknown escape" 'require "example.com/\q" v1.0.0'
	unparsed "a path in backquotes" "require \`example.com/other\` v1.0.0"
	unparsed "a replacement path in backquotes" \
		"replace example.com/other => \`../dep//sub\` // held: a fork"
	unparsed "a block without an end" 'require ('
	unparsed "an unknown directive" 'unknown example.com/other'
done

: >"$tmp/updates"
gomod ""
run
check "a module at its latest release passes" 0 $?

# --list prints the same result as words. A module behind is no failure there, a
# hold on another version is, and a module that go.mod does not list is left out.
listed() { # name, expected rc, expected lines after the module line
	env -i HOME="$tmp" PATH="$tmp/bin:/usr/bin:/bin" \
		sh "$script" --list "$tmp/mod" >"$tmp/out" 2>"$tmp/err"
	check "--list with $1" "$2" $?
	printf '%s\n' "module $tmp/mod" ${3:+"$3"} | diff - "$tmp/out"
	check "--list with $1 prints its lines" 0 $?
}
listed "a module at its latest release" 0
gomod "// held: waits for #1"
echo "$mod v1.0.0" >"$tmp/updates"
listed "a hold at the latest release" 0 "held $tmp/mod $mod v1.0.0 waits for #1"
printf '%s\n' "$mod v1.0.0 v1.1.0" "example.com/other v1.0.0 v1.1.0" >"$tmp/updates"
listed "a hold below the latest release" 0 "held $tmp/mod $mod v1.0.0 waits for #1"
gomod "// indirect"
listed "a module behind" 0 "behind $tmp/mod $mod v1.0.0 v1.1.0"
echo "$mod v1.0.0 v1.1.0 $old_enough" >"$tmp/updates"
listed "a release one hour older than 7 days" 0 "behind $tmp/mod $mod v1.0.0 v1.1.0"
echo "$mod v1.0.0 v1.1.0 $young" >"$tmp/updates"
listed "a release one hour younger than 7 days" 0 "young $tmp/mod $mod v1.0.0 v1.1.0"
gomod "// held: waits for #1"
listed "a hold below a young release" 0 "held $tmp/mod $mod v1.0.0 waits for #1"
gomod "// held: waits for #1"
echo "$mod v1.0.1 v1.1.0" >"$tmp/updates"
listed "a hold on another version" 1
expect "--list with a hold on another version" "$tmp/err" \
	"$mod is held at v1.0.0, but v1.0.1 is selected"
: >"$tmp/updates"
gomod ""

# With GOPROXY unset, empty or off, the check asks the public proxy alone, with
# no direct fetch. Another GOPROXY stays as it is, also one of the go env file,
# and also when that file gives the same text as the built-in default.
public=https://proxy.golang.org
private=https://proxy.example.com
goenv=$tmp/goenv
proxied() { # name, GOPROXY the go command must get, environment of the caller
	name=$1
	want=$2
	shift 2
	rm -f "${tmp:?}/goproxy"
	env -i HOME="$tmp" PATH="$tmp/bin:/usr/bin:/bin" GOENV="$goenv" "$@" \
		sh "$script" "$tmp/mod" >"$tmp/out" 2>"$tmp/err"
	check "$name passes" 0 $?
	got=$(cat "$tmp/goproxy")
	[ "$got" = "$want" ]
	check "$name gives $want (got $got)" 0 $?
	got=$(env -i HOME="$tmp" PATH="$tmp/bin:/usr/bin:/bin" GOENV="$goenv" "$@" sh "$script" --proxy)
	[ "$got" = "$want" ]
	check "$name: --proxy prints $want (got $got)" 0 $?
}
: >"$tmp/goenv"
proxied "GOPROXY unset" "$public"
proxied "GOPROXY empty" "$public" GOPROXY=
proxied "GOPROXY off" "$public" GOPROXY=off
proxied "a private GOPROXY" "$private" GOPROXY="$private"
proxied "a GOPROXY that names direct" "$public,direct" GOPROXY="$public,direct"

echo "GOPROXY=$private" >"$tmp/goenv"
proxied "a private GOPROXY in the go env file" "$private"
proxied "a private GOPROXY in the go env file, empty in the environment" "$private" GOPROXY=
echo "GOPROXY=$public,direct" >"$tmp/goenv"
proxied "a GOPROXY in the go env file that names direct" "$public,direct"
proxied "a GOPROXY in the go env file that names direct, empty in the environment" \
	"$public,direct" GOPROXY=
proxied "GOPROXY unset, with GOENV off" "$public" GOENV=off
echo "GOPROXY=off" >"$tmp/goenv"
proxied "GOPROXY off in the go env file" "$public"
echo "GOPROXY=" >"$tmp/goenv"
proxied "GOPROXY empty in the go env file" "$public"
printf '%s\n' "#GOPROXY=$public,direct" "GONOPROXY=none" >"$tmp/goenv"
proxied "a go env file without GOPROXY" "$public"
rm -f "${tmp:?}/goenv"
proxied "no go env file" "$public"

exit $fail
