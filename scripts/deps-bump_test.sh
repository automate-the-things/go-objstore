#!/usr/bin/env bash
# Tests for deps-bump.sh: every requirement behind its latest release moves, in
# each module of the tree, and a held one stays. It runs on a tree of two modules
# with the real go and a module proxy in a local directory, so no network is
# needed. Run: scripts/deps-bump_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "${tmp:?}"' EXIT
fail=0

check() { # name, expected rc, actual rc
	if [ "$2" != "$3" ]; then
		echo "FAIL: $1 (want rc=$2, got rc=$3)"
		sed 's/^/    /' "$tmp/err"
		fail=1
	else
		echo "ok: $1"
	fi
}

expect() { # name, file, text the file must contain
	if ! grep -qF -- "$3" "$2"; then
		echo "FAIL: $1: $2 does not have: $3"
		sed 's/^/    /' "$2"
		fail=1
	fi
}

root=example.com/m
own=github.com/jeremyhahn/own
third=example.com/third
chain=example.com/chain
extra=example.com/extra
held=example.com/held
needs=example.com/needs
newgo=example.com/newgo
link=example.com/link
fresh=example.com/fresh
aged=example.com/aged
today=$(date -u +%Y-%m-%dT%H:%M:%SZ)
lastweek=$(date -u -d '8 days ago' +%Y-%m-%dT%H:%M:%SZ)
goroot=$(go env GOROOT)
gocache=$(go env GOCACHE)
tree=$tmp/tree
mkdir -p "$tree/sub" "$tmp/publish"

cat >"$tmp/publish/main.go" <<'EOF'
// Writes module versions to the proxy tree PROXY. Each argument after it is
// module@version or module@version=required@version, and either can have a
// go version after a comma, and after that a release time after a ~.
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
		arg, released, timed := strings.Cut(arg, "~")
		arg, goVersion, found := strings.Cut(arg, ",")
		if !found {
			goVersion = "1.25"
		}
		name, required, _ := strings.Cut(arg, "=")
		mod, version, _ := strings.Cut(name, "@")
		gomod := "module " + mod + "\n\ngo " + goVersion + "\n"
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
		info := `{"Version":"` + version + `"`
		if timed {
			info += `,"Time":"` + released + `"`
		}
		write(version+".info", info+"}")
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

real() { # directory in the tree, command: runs it with the real go and the local proxy
	dir=$1
	shift
	env -i -C "$tree/$dir" HOME="$tmp" PATH="$goroot/bin:/usr/bin:/bin" \
		GOCACHE="$gocache" GOMODCACHE="$tmp/modcache" GOFLAGS=-modcacherw \
		GOPROXY="file://$tmp/proxy" GOSUMDB=off GOTOOLCHAIN=local GOWORK=off \
		"$@" >"$tmp/out" 2>"$tmp/err" </dev/null
}

bump() {
	real . sh "$here/deps-bump.sh" . sub
}

# module DIR PATH REQUIREMENT ...: writes the module PATH, whose package imports
# every module it requires. A requirement is the text of its line in go.mod.
module() {
	dir=$tree/$1
	{
		printf 'module %s\n\ngo 1.26.0\n\ntoolchain go1.26.1\n\nrequire (\n' "$2"
		printf '\t%s\n' "${@:3}"
		printf ')\n'
		[ "$1" = . ] || printf '\nreplace %s => ..\n' "$root"
	} >"$dir/go.mod"
	{
		printf 'package lib\n\nimport (\n'
		printf '\t_ "%s"\n' "${@:3}" | sed 's/ v.*/"/'
		printf ')\n'
	} >"$dir/lib.go"
	rm -f "${dir:?}/go.sum"
}

inrepo="$root v0.1.0 // held: replaced by the in-repo module"
ready() { # name: makes both modules tidy and keeps a copy of their files
	real . go mod tidy
	check "$1: the root module is tidy at the start" 0 $?
	real sub go mod tidy
	check "$1: the second module is tidy at the start" 0 $?
	rm -rf "${tmp:?}/before"
	cp -r "$tree" "$tmp/before"
}

unchanged() { # name
	diff -r "$tmp/before" "$tree" >"$tmp/err"
	check "$1: no file changes" 0 $?
}

tidied() { # name
	for at in . sub; do
		real "$at" go mod tidy -diff
		check "$1: $at is tidy" 0 $?
	done
}

real . go run "$tmp/publish/main.go" "$tmp/proxy" \
	"$own@v1.0.0" "$own@v1.1.0" "$third@v1.0.0" "$third@v1.1.0" \
	"$extra@v1.0.0" "$extra@v1.1.0" "$chain@v1.0.0" "$chain@v1.1.0=$extra@v1.0.0" \
	"$held@v1.0.0" "$held@v1.1.0" "$needs@v1.0.0=$held@v1.0.0" "$needs@v1.1.0=$held@v1.1.0" \
	"$newgo@v1.0.0" "$newgo@v1.1.0,1.26.1" \
	"$fresh@v1.0.0" "$fresh@v1.1.0~$today" "$aged@v1.0.0" "$aged@v1.1.0~$lastweek" \
	"${link}1@v1.0.0" "${link}1@v1.1.0=${link}2@v1.0.0" \
	"${link}2@v1.0.0" "${link}2@v1.1.0=${link}3@v1.0.0" \
	"${link}3@v1.0.0" "${link}3@v1.1.0=${link}4@v1.0.0" \
	"${link}4@v1.0.0" "${link}4@v1.1.0=${link}5@v1.0.0" \
	"${link}5@v1.0.0" "${link}5@v1.1.0=${link}6@v1.0.0" \
	"${link}6@v1.0.0" "${link}6@v1.1.0=${link}7@v1.0.0" \
	"${link}7@v1.0.0" "${link}7@v1.1.0"
check "the local module proxy is written" 0 $?

# The new release of chain needs extra, at a version that is itself behind. The
# second module imports the root, so it gets the new requirements of the root.
name="modules behind in both modules"
module . "$root" "$own v1.0.0" "$chain v1.0.0" "$held v1.0.0 // held: waits for #1"
module sub "$root/sub" "$inrepo" "$third v1.0.0" "$own v1.0.0"
ready "$name"
bump
check "$name" 0 $?
expect "$name" "$tmp/out" "deps-bump: .: $own v1.0.0 -> v1.1.0"
expect "$name" "$tmp/out" "deps-bump: .: $chain v1.0.0 -> v1.1.0"
expect "$name" "$tmp/out" "deps-bump: .: $extra v1.0.0 -> v1.1.0"
expect "$name" "$tmp/out" "deps-bump: sub: $own v1.0.0 -> v1.1.0"
expect "$name" "$tmp/out" "deps-bump: sub: $third v1.0.0 -> v1.1.0"
for line in "$own v1.1.0" "$chain v1.1.0" "$extra v1.1.0 // indirect" \
	"$held v1.0.0 // held: waits for #1" "go 1.26.0" "toolchain go1.26.1"; do
	expect "$name" "$tree/go.mod" "$line"
done
for line in "$own v1.1.0" "$third v1.1.0" "$extra v1.1.0 // indirect" "$inrepo" \
	"replace $root => .." "go 1.26.0" "toolchain go1.26.1"; do
	expect "$name" "$tree/sub/go.mod" "$line"
done
tidied "$name"
real . sh "$here/deps-check.sh" . sub
check "$name: deps-check passes after it" 0 $?

name="nothing behind"
rm -rf "${tmp:?}/before"
cp -r "$tree" "$tmp/before"
bump
check "$name" 0 $?
expect "$name" "$tmp/out" "nothing is behind"
unchanged "$name"

name="a release of today beside an older one"
module . "$root" "$fresh v1.0.0" "$aged v1.0.0"
module sub "$root/sub" "$inrepo" "$fresh v1.0.0"
ready "$name"
bump
check "$name" 0 $?
expect "$name" "$tmp/out" "deps-bump: .: $aged v1.0.0 -> v1.1.0"
expect "$name" "$tree/go.mod" "$aged v1.1.0"
expect "$name" "$tree/go.mod" "$fresh v1.0.0"
expect "$name" "$tree/sub/go.mod" "$fresh v1.0.0"
tidied "$name"
real . sh "$here/deps-check.sh" . sub
check "$name: deps-check passes after it" 0 $?
expect "$name" "$tmp/out" "$fresh v1.0.0 is behind v1.1.0, released less than 7 days ago"

name="only a release of today"
rm -rf "${tmp:?}/before"
cp -r "$tree" "$tmp/before"
bump
check "$name" 0 $?
expect "$name" "$tmp/out" "nothing is behind"
unchanged "$name"

# TMPDIR can be a directory of the tree, and a relative path.
for work in "$tree/work" work; do
	name="a bump with TMPDIR=${work#"$tmp"}"
	module . "$root" "$third v1.0.0"
	module sub "$root/sub" "$inrepo" "$own v1.0.0"
	ready "$name"
	mkdir "$tree/work"
	real . env TMPDIR="$work" sh "$here/deps-bump.sh" . sub
	check "$name" 0 $?
	expect "$name" "$tree/go.mod" "$third v1.1.0"
	expect "$name" "$tree/sub/go.mod" "$own v1.1.0"
	rmdir "$tree/work" 2>"$tmp/err"
	check "$name: the temporary directory is empty" 0 $?
	tidied "$name"
done

name="only the root module behind"
module . "$root" "$chain v1.0.0"
module sub "$root/sub" "$inrepo"
ready "$name"
bump
check "$name" 0 $?
expect "$name" "$tree/sub/go.mod" "$extra v1.1.0 // indirect"
tidied "$name"

# Each new release needs the next module, at a version that is itself behind.
name="a chain of seven updates"
module . "$root" "${link}1 v1.0.0"
module sub "$root/sub" "$third v1.1.0"
ready "$name"
bump
check "$name" 0 $?
for n in 1 2 3 4 5 6 7; do
	expect "$name" "$tmp/out" "deps-bump: .: $link$n v1.0.0 -> v1.1.0"
done
tidied "$name"
real . sh "$here/deps-check.sh" . sub
check "$name: deps-check passes after it" 0 $?

# This deps-check.sh always finds one of two modules behind, in turn.
name="a state that comes back"
mkdir -p "$tmp/stub"
cp "$here/deps-bump.sh" "$tmp/stub/"
cat >"$tmp/stub/deps-check.sh" <<EOF
#!/bin/sh
[ "\$1" = --list ] || exec "$here/deps-check.sh" "\$@"
echo "module ."
if [ -e "$tmp/turn" ]; then
	rm -f "$tmp/turn"
	echo "behind . $own v1.0.0 v1.1.0"
else
	: >"$tmp/turn"
	echo "behind . $third v1.0.0 v1.1.0"
fi
EOF
chmod +x "$tmp/stub/deps-check.sh"
module . "$root" "$third v1.0.0" "$own v1.0.0"
module sub "$root/sub" "$inrepo"
ready "$name"
real . timeout 60 sh "$tmp/stub/deps-bump.sh" .
check "$name" 1 $?
expect "$name" "$tmp/err" "still behind after 2 rounds: behind . $third v1.0.0 v1.1.0"
unchanged "$name"

name="an update that needs a newer held module"
module . "$root" "$third v1.0.0"
module sub "$root/sub" "$inrepo" "$needs v1.0.0" "$held v1.0.0 // held: waits for #1"
ready "$name"
for run in first second; do
	bump
	check "$name, $run run" 1 $?
	expect "$name" "$tmp/err" "held module"
	expect "$name" "$tmp/err" "held sub $held v1.0.0 waits for #1"
	grep '^deps-bump:' "$tmp/err" >"$tmp/$run"
	unchanged "$name, $run run"
done
diff "$tmp/first" "$tmp/second" >"$tmp/err"
check "$name: both runs give the same message" 0 $?

name="an update that raises the go line"
module . "$root" "$third v1.0.0"
module sub "$root/sub" "$inrepo" "$newgo v1.0.0"
ready "$name"
bump
check "$name" 1 $?
expect "$name" "$tmp/err" "deps-bump: sub: the update changes a go or toolchain line"
expect "$name" "$tmp/err" "needed by: $newgo@v1.1.0"
unchanged "$name"

# A go command that runs the script $tmp/after-tidy after each go mod tidy.
cat >"$tmp/hooked-go" <<EOF
#!/bin/sh
"$goroot/bin/go" "\$@" || exit
[ "\$1 \$2" != "mod tidy" ] || . "$tmp/after-tidy"
EOF
chmod +x "$tmp/hooked-go"
hooked() { # runs deps-bump.sh with that go command; its process ID is in $tmp/pid
	mkdir -p "$tmp/work"
	real . env GOCMD="$tmp/hooked-go" TMPDIR="$tmp/work" \
		sh -c 'echo $$ >"$1/pid"; exec sh "$2" . sub' sh "$tmp" "$here/deps-bump.sh"
}

name="a signal during the updates"
module . "$root" "$third v1.0.0"
module sub "$root/sub" "$inrepo" "$own v1.0.0"
ready "$name"
echo "kill -TERM \$(cat '$tmp/pid')" >"$tmp/after-tidy"
hooked
check "$name" 143 $?
unchanged "$name"
rmdir "$tmp/work" 2>"$tmp/err"
check "$name: the temporary directory is empty" 0 $?

name="an edit during the updates"
echo "echo '// an edit' >>'$tree/go.mod'" >"$tmp/after-tidy"
hooked
check "$name" 1 $?
expect "$name" "$tmp/err" "changed during the run"
expect "$name" "$tree/go.mod" "// an edit"
cp "$tmp/before/go.mod" "$tree/go.mod"
unchanged "$name"

# mv and ln that first run the script $tmp/hook, where $step is the name of the
# command and the number of its call, and then the real command.
mkdir "$tmp/shim"
cat >"$tmp/shim/mv" <<EOF
#!/bin/sh
name=\${0##*/}
echo call >>"$tmp/calls.\$name"
step=\$name\$(wc -l <"$tmp/calls.\$name")
. "$tmp/hook"
PATH=/usr/bin:/bin exec "\$name" "\$@"
EOF
chmod +x "$tmp/shim/mv"
cp "$tmp/shim/mv" "$tmp/shim/ln"

replaced() { # name, script for the hook, environment: the bump must fail
	module . "$root" "$third v1.0.0"
	module sub "$root/sub" "$inrepo" "$own v1.0.0"
	ready "$1"
	rerun "$@"
}

rerun() { # the same, with the tree as it is
	rm -f "${tmp:?}/calls.mv" "${tmp:?}/calls.ln"
	echo "$2" >"$tmp/hook"
	real . env PATH="$tmp/shim:$goroot/bin:/usr/bin:/bin" "${@:3}" \
		sh "$here/deps-bump.sh" . sub
	check "$1" 1 $?
	cp "$tmp/err" "$tmp/message"
}

only_edit() { # name, file: it has the edit, and all else is as before
	expect "$1" "$tmp/message" "$2: another program changed it"
	expect "$1" "$tree/$2" "// an edit"
	cp "$tmp/before/$2" "$tree/$2"
	unchanged "$1"
}

name="an edit after the check of the checksums"
replaced "$name" "[ \$step != mv1 ] || echo '// an edit' >>'$tree/go.mod'"
only_edit "$name" ./go.mod

name="an edit of the third file after the check of the checksums"
replaced "$name" "[ \$step != mv1 ] || echo '// an edit' >>'$tree/sub/go.mod'"
only_edit "$name" sub/go.mod

name="an edit through an open descriptor"
replaced "$name" "[ \$step != ln2 ] || echo '// an edit' | tee -a '$tree/go.mod'.deps-bump-old.* >'$tmp/made'"
only_edit "$name" ./go.mod

name="a second rename that fails"
replaced "$name" "[ \$step != mv2 ] || exit 1"
expect "$name" "$tmp/message" "./go.sum: cannot rename it"
unchanged "$name"

name="a second link that fails"
replaced "$name" "[ \$step != ln2 ] || exit 1"
expect "$name" "$tmp/message" "./go.sum: cannot put the new file in its place"
unchanged "$name"

name="an edit of a new file before the rollback"
replaced "$name" "[ \$step != mv2 ] || { echo '// an edit' >>'$tree/go.mod'; exit 1; }"
expect "$name" "$tree/go.mod" "$third v1.1.0"
expect "$name" "$tree/go.mod" "// an edit"
displaced=$(cd "$tree" && echo ./go.mod.deps-bump-old.*)
expect "$name" "$tmp/message" "./go.mod is not put back, its old content is in $displaced"
mv -f "${tree:?}/${displaced:?}" "${tree:?}/go.mod"
unchanged "$name"

name="a file that another program makes before the link"
replaced "$name" "[ \$step != ln1 ] || echo '// an edit' >'$tree/go.mod'"
expect "$name" "$tree/go.mod" "// an edit"
displaced=$(cd "$tree" && echo ./go.mod.deps-bump-old.*)
expect "$name" "$tmp/message" "./go.mod is not put back, its old content is in $displaced"
mv -f "${tree:?}/${displaced:?}" "${tree:?}/go.mod"
unchanged "$name"

# With -mod=mod the go command writes the go.sum that is missing here.
name="a new go.sum in place when a later link fails"
rm -f "${tree:?}/go.sum" "${tmp:?}/before/go.sum" "${tmp:?}/made"
rerun "$name" "[ \$step != ln3 ] || { [ -f '$tree/go.sum' ] && : >'$tmp/made'; exit 1; }" \
	GOFLAGS="-modcacherw -mod=mod"
[ -e "$tmp/made" ]
check "$name: go.sum was there before the failure" 0 $?
unchanged "$name"

# The proxy lists the latest release, but has no files of it.
name="a version that the proxy does not have"
module . "$root" "$third v1.0.0"
module sub "$root/sub" "$inrepo" "$own v1.0.0"
ready "$name"
rm -rf "${tmp:?}/modcache"
rm -f "${tmp:?}/proxy/$own/@v/v1.1.0.zip"
bump
check "$name" 1 $?
expect "$name" "$tmp/err" "$own@v1.1.0: reading"
expect "$name" "$tmp/err" "deps-bump: sub: go get failed for: "
unchanged "$name"

name="a lookup that fails"
module . "$root" "$third v1.0.0"
module sub "$root/sub" "$inrepo" "$own v1.0.0"
ready "$name"
rm -rf "${tmp:?}/modcache" "${tmp:?}/proxy/$own"
bump
check "$name" 1 $?
expect "$name" "$tmp/err" "go list -m -u all failed in sub"
unchanged "$name"

exit $fail
