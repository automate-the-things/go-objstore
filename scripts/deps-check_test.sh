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
# `go mod edit -print` to the real go.
cat >"$tmp/bin/go" <<EOF
#!/bin/sh
case "\$1 \$2 \$3" in
  'list -m -u') exec cat "$tmp/updates" ;;
  'mod edit -print') exec "$goroot/bin/go" "\$@" ;;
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
	unparsed "a block without an end" 'require ('
	unparsed "an unknown directive" 'unknown example.com/other'
done

: >"$tmp/updates"
gomod ""
run
check "a module at its latest release passes" 0 $?

# make deps-latest leaves a held module alone. It runs on a tree with the real
# Makefile and scripts and a go.mod of its own; the stub go logs each go get.
held=github.com/jeremyhahn/held
free=github.com/jeremyhahn/free
root=$(dirname "$here")
tree=$tmp/tree
mkdir -p "$tree/scripts" "$tmp/latest"
ln -s "$root/Makefile" "$root/mk" "$root/VERSION" "$tree/"
ln -s "$script" "$tree/scripts/deps-check.sh"

# $tmp/modules has the modules go lists, as path@version@indirect, and $tmp/tidied
# those after go mod tidy, as path@version.
cat >"$tmp/latest/go" <<EOF
#!/bin/sh
case "\$*" in
  'list -m -f {{if not .Main}}'*' all') exec cat "$tmp/modules" ;;
  'list -m -f {{.Path}}@{{.Version}} all') exec cat "$tmp/tidied" ;;
  'list -m -versions '*) echo "\$4 v1.0.0 v1.1.0" ;;
  'get '* | 'mod tidy') echo "\$*" >>"$tmp/calls" ;;
  'mod edit -print '*) exec "$goroot/bin/go" "\$@" ;;
  *) echo "stub go: unexpected arguments: \$*" >&2; exit 1 ;;
esac
EOF
chmod +x "$tmp/latest/go"

other=example.com/other
printf '%s\n' "$held@v1.0.0@false" "$other@v1.0.0@true" "$free@v1.0.0@false" \
	>"$tmp/modules"

latest() { # the trailing comments of the held, the other and the free module
	printf 'module github.com/jeremyhahn/m\n\nrequire (\n\t%s v1.0.0%s\n\t%s v1.0.0%s\n\t%s v1.0.0%s\n)\n' \
		"$held" "${1:+ $1}" "$other" "${2:+ $2}" "$free" "${3:+ $3}" >"$tree/go.mod"
	latest_run
}

latest_run() {
	: >"$tmp/calls"
	env -i HOME="$tmp" PATH="$tmp/latest:/usr/bin:/bin" \
		make -C "$tree" deps-latest >"$tmp/out" 2>"$tmp/err"
}

calls() { # name, the go get and go mod calls expected
	if [ "$(cat "$tmp/calls")" != "$2" ]; then
		echo "FAIL: $1 ran: $(cat "$tmp/calls")"
		fail=1
	fi
}

printf '%s\n' "$held@v1.0.0" "$other@v1.0.0" "$free@v1.1.0" >"$tmp/tidied"
latest "// held: waits for #1" "// indirect"
check "deps-latest with a held module" 0 $?
expect "deps-latest with a held module" "$tmp/out" \
	"$held stays at v1.0.0, held: waits for #1"
calls "deps-latest with a held module" "get $free@v1.1.0 $held@v1.0.0
mod tidy"

latest "" "// indirect"
check "deps-latest without a hold" 0 $?
calls "deps-latest without a hold" "get $held@v1.1.0 $free@v1.1.0
mod tidy"

# A hold also counts on a module deps-latest would not update by itself.
latest "// held: waits for #1" "// indirect; held: waits for #2"
check "deps-latest with a held indirect module" 0 $?
expect "deps-latest with a held indirect module" "$tmp/out" \
	"$other stays at v1.0.0, held: waits for #2"
calls "deps-latest with a held indirect module" \
	"get $free@v1.1.0 $held@v1.0.0 $other@v1.0.0
mod tidy"

printf '%s\n' "$held@v1.1.0" "$other@v1.0.0" "$free@v1.1.0" >"$tmp/tidied"
latest "// held: waits for #1" "// indirect"
check "deps-latest when go mod tidy moves a held module" 2 $?
expect "deps-latest when go mod tidy moves a held module" "$tmp/err" \
	"go mod tidy did not keep the held $held@v1.0.0"

printf '%s\n' "$held@v1.0.0" "$other@v1.0.0" "$free@v1.0.0" >"$tmp/tidied"
latest "// held: waits for #1" "// indirect" "// held: waits for #3"
check "deps-latest with every module held" 0 $?
calls "deps-latest with every module held" "mod tidy"

printf '%s\n' "$held@v1.1.0@false" "$free@v1.1.0@false" >"$tmp/modules"
latest ""
check "deps-latest with every module at its latest release" 0 $?
calls "deps-latest with every module at its latest release" "mod tidy"

rm "$tree/go.mod"
latest_run
check "deps-latest stops when the hold cannot be read" 2 $?
expect "deps-latest stops when the hold cannot be read" "$tmp/err" \
	"go.mod: cannot read it"
calls "deps-latest stops when the hold cannot be read" ""

# The same with the real go and a module proxy in a local directory: the update
# of free requires a newer held, that of plain does not.
plain=github.com/jeremyhahn/plain
inrepo=github.com/jeremyhahn/inrepo
gocache=$(go env GOCACHE)
mkdir -p "$tmp/publish" "$tree/inrepo"

cat >"$tmp/publish/main.go" <<'EOF'
// Writes module versions to the proxy tree PROXY. Each argument after it is
// module@version, or module@version=required@version.
package main

import (
	"archive/zip"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	for _, arg := range os.Args[2:] {
		name, required, _ := strings.Cut(arg, "=")
		mod, version, _ := strings.Cut(name, "@")
		gomod := "module " + mod + "\n\ngo 1.26\n"
		source := "package " + path.Base(mod) + "\n"
		if required != "" {
			dep, depVersion, _ := strings.Cut(required, "@")
			gomod += "\nrequire " + dep + " " + depVersion + "\n"
			source += "\nimport _ \"" + dep + "\"\n"
		}

		dir := filepath.Join(os.Args[1], mod, "@v")
		must(os.MkdirAll(dir, 0o755))
		write := func(file, text string) {
			must(os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644))
		}
		write(version+".info", `{"Version":"`+version+`"}`)
		write(version+".mod", gomod)

		list, _ := os.ReadFile(filepath.Join(dir, "list"))
		write("list", string(list)+version+"\n")

		out, err := os.Create(filepath.Join(dir, version+".zip"))
		must(err)
		archive := zip.NewWriter(out)
		for file, text := range map[string]string{"go.mod": gomod, "lib.go": source} {
			w, err := archive.Create(name + "/" + file)
			must(err)
			_, err = w.Write([]byte(text))
			must(err)
		}
		must(archive.Close())
		must(out.Close())
	}
}
EOF

real() { # command, run in the tree with the real go and the local proxy
	env -i -C "$tree" HOME="$tmp" PATH="$goroot/bin:/usr/bin:/bin" \
		GOCACHE="$gocache" GOMODCACHE="$tmp/modcache" GOFLAGS=-modcacherw \
		GOPROXY="file://$tmp/proxy" GOSUMDB=off GOTOOLCHAIN=local GOWORK=off \
		"$@" >"$tmp/out" 2>"$tmp/err"
}

real go run "$tmp/publish/main.go" "$tmp/proxy" \
	"$held@v1.0.0" "$held@v1.1.0" \
	"$free@v1.0.0" "$free@v1.1.0=$held@v1.1.0" \
	"$plain@v1.0.0=$held@v1.0.0" "$plain@v1.1.0=$held@v1.0.0"
check "the local module proxy is written" 0 $?

printf 'package main\n\nimport (\n\t_ "%s"\n\t_ "%s"\n)\n\nfunc main() {}\n' \
	"$free" "$held" >"$tree/main.go"
printf 'module github.com/jeremyhahn/m\n\ngo 1.26\n\nrequire (\n\t%s v1.0.0\n\t%s v1.0.0 // held: waits for #1\n)\n' \
	"$free" "$held" >"$tree/go.mod"
real go mod tidy
check "the go.mod with a conflict is tidy" 0 $?
cp "$tree/go.mod" "$tmp/before"
real make deps-latest
check "deps-latest with an update that needs a newer held module" 2 $?
expect "deps-latest with an update that needs a newer held module" "$tmp/err" \
	"$free@v1.1.0 requires $held@v1.1.0"
cmp "$tmp/before" "$tree/go.mod"
check "deps-latest leaves go.mod as it was" 0 $?

# held is an indirect requirement here. inrepo is held too, at a version that
# only its replacement by a local directory makes usable.
printf 'package main\n\nimport (\n\t_ "%s"\n\t_ "%s"\n)\n\nfunc main() {}\n' \
	"$inrepo" "$plain" >"$tree/main.go"
printf 'module %s\n\ngo 1.26\n' "$inrepo" >"$tree/inrepo/go.mod"
echo "package inrepo" >"$tree/inrepo/lib.go"
updated() { # the version of plain
	printf 'module github.com/jeremyhahn/m\n\ngo 1.26\n\nrequire (\n\t%s v1.0.0 // held: in-repo\n\t%s %s\n)\n\nrequire %s v1.0.0 // indirect; held: waits for #1\n\nreplace %s => ./inrepo\n' \
		"$inrepo" "$plain" "$1" "$held" "$inrepo"
}
updated v1.0.0 >"$tree/go.mod"
real go mod tidy
check "the go.mod without a conflict is tidy" 0 $?
real make deps-latest
check "deps-latest with an update beside a held module" 0 $?
updated v1.1.0 | cmp - "$tree/go.mod"
check "deps-latest moves only the module that is not held" 0 $?

exit $fail
