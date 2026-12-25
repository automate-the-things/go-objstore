#!/usr/bin/env bash
# Tests for deps-latest.sh: make deps-latest leaves a held module alone, and a
# failure leaves go.mod and go.sum as they were. It runs on a tree with the real
# Makefile and scripts and a go.mod of its own, first with a stub go, then with
# the real go and a module proxy in a local directory, so no network is needed.
# Run: scripts/deps-latest_test.sh
# With the argument fallback it runs the cases of the stub go with a mv that has
# no --exchange. A run without an argument starts that run too.
set -u

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0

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

# fallback is set when the script has to replace a file without an exchange.
fallback=${1:-}
: >"$tmp/one"
: >"$tmp/two"
if [ -z "$fallback" ]; then
	if mv -f --exchange -T "$tmp/one" "$tmp/two" 2>/dev/null; then
		bash "$0" fallback >"$tmp/fallback" 2>&1 &
		fallback_pid=$!
	else
		echo "skip: mv has no --exchange; only the cases without it run"
		fallback=yes
	fi
fi
# The stubs of mv and ln read this file.
[ -z "$fallback" ] || : >"$tmp/no-exchange"

held=github.com/jeremyhahn/held
free=github.com/jeremyhahn/free
root=$(dirname "$here")
goroot=$(go env GOROOT)
tree=$tmp/tree
mkdir -p "$tree/scripts" "$tmp/latest"
ln -s "$root/Makefile" "$root/mk" "$root/VERSION" "$tree/"
ln -s "$here/deps-check.sh" "$here/deps-latest.sh" "$tree/scripts/"

# Stub go: $tmp/modules has the modules go lists, as path@version@kind, and
# $tmp/tidied those after go mod tidy, as path@version. go get and go mod tidy
# are logged, write to the module files they are given, as the real ones do also
# before a failure, and fail when $tmp/fail-get or $tmp/fail-mod exists. The list
# of versions fails with $tmp/fail-list and is empty with $tmp/no-versions. With
# $tmp/no-change nothing is written to the module files. During go mod tidy it
# runs the script $tmp/during in the tree, if there is one.
cat >"$tmp/latest/go" <<EOF
#!/bin/sh
for arg; do
	shift
	case \$arg in
	-modfile=*) modfile=\${arg#*=} ;;
	*) set -- "\$@" "\$arg" ;;
	esac
done
modfile=\${modfile:-go.mod}
case "\$*" in
  'list -m -f {{if not .Main}}'*' all') exec cat "$tmp/modules" ;;
  'list -m -f {{.Path}}@{{.Version}} all') exec cat "$tmp/tidied" ;;
  'list -m -versions '*)
    [ ! -e "$tmp/fail-list" ] || { echo "stub go: no network" >&2; exit 1; }
    [ ! -e "$tmp/no-versions" ] || { echo "\$4"; exit 0; }
    echo "\$4 v1.0.0 v1.1.0"
    ;;
  'get '* | 'mod tidy')
    echo "\$*" >>"$tmp/calls"
    [ -e "$tmp/no-change" ] || {
      echo "// \$*" >>"\$modfile"
      echo "\$*" >>"\${modfile%.mod}.sum"
    }
    [ ! -e "$tmp/fail-\$1" ] || exit 1
    [ "\$1" = get ] || [ ! -e "$tmp/during" ] || sh "$tmp/during"
    ;;
  'mod edit -print '*) exec "$goroot/bin/go" "\$@" ;;
  *) echo "stub go: unexpected arguments: \$*" >&2; exit 1 ;;
esac
EOF
chmod +x "$tmp/latest/go"

other=example.com/other
printf '%s\n' "$held@v1.0.0@false" "$other@v1.0.0@true" "$free@v1.0.0@false" \
	>"$tmp/modules"

# save keeps go.mod and go.sum as they are; unchanged and changed compare the two
# files with that state. No copy may be left in the tree, but for the old files
# that old_kept checks and removes, and the new files of a rollback, which
# no_copies does.
save() {
	rm -rf "$tmp/saved"
	mkdir "$tmp/saved"
	for file in go.mod go.sum; do
		[ ! -e "$tree/$file" ] || cp "$tree/$file" "$tmp/saved/$file"
	done
}

same() { # file
	if [ -L "$tmp/saved/$1" ]; then
		[ "$(readlink "$tmp/saved/$1")" = "$(readlink "$tree/$1")" ]
	elif [ -e "$tmp/saved/$1" ]; then
		cmp -s "$tmp/saved/$1" "$tree/$1"
	else
		[ ! -e "$tree/$1" ]
	fi
}

# A failed run keeps each new file it takes away, and the old one when another
# program took its name, and its error names that file. With no other file in the
# error, the directory has nothing else to keep.
no_copies() { # name
	local taken file path dir=""
	taken=$(grep -oE '; the (replaced new|removed) go\.(mod|sum) is \./\.deps-latest\.[^/;]+/go\.(mod|sum)\.(live|edit)' "$tmp/err")
	if [ -n "$taken" ] && ! grep -qE '; the (old|new|edited) ' "$tmp/err"; then
		while read -r path; do
			path=${path##* }
			file=${path##*/}
			file=${file%.*}
			[ -s "$tree/$path" ] && ! cmp -s "$tmp/saved/$file" "$tree/$path"
			check "$1 keeps the $file it takes away" 0 $?
			dir=${path#./}
			dir=${dir%%/*}
		done <<<"$taken"
		rm -rf "${tree:?}/${dir:?}"
	fi
	[ -z "$(find "$tree" -maxdepth 1 -name '.deps-latest*')" ]
	check "$1 leaves no copy" 0 $?
}

unchanged() { # name
	for file in go.mod go.sum; do
		same "$file"
		check "$1 leaves $file as it was" 0 $?
	done
	no_copies "$1"
}

changed() { # name
	for file in go.mod go.sum; do
		same "$file"
		check "$1 changes $file" 1 $?
	done
	no_copies "$1"
}

# old_kept checks what a run that succeeds leaves in the tree: one directory with
# only the old file for each one it replaced or removed, which one line names, and
# nothing when there is none. The script $late, if set, is what a program did to
# the old files during the run.
old_kept() {
	local dir file want="" paths="" at="the run of line ${BASH_LINENO[-2]}"
	[ -z "${late:-}" ] || (cd "$tmp/saved" && eval "$late")
	dir=$(find "$tree" -maxdepth 1 -name '.deps-latest*')
	for file in go.mod go.sum; do
		if [ -e "$tmp/saved/$file" ] && ! same "$file"; then
			want="$want$file.live "
			paths="$paths ./${dir##*/}/$file.live"
			cmp "$tmp/saved/$file" "$dir/$file.live"
			check "$at keeps the old $file" 0 $?
		fi
	done
	if [ -z "$want" ]; then
		[ -z "$dir" ] && ! grep -qF .live "$tmp/out"
		check "$at keeps nothing" 0 $?
		return
	fi
	[ "$(find "$dir" -mindepth 1 -printf '%f\n' | sort | tr '\n' ' ')" = "$want" ]
	check "$at keeps no other file" 0 $?
	[ "$(grep -F .live "$tmp/out")" = "deps-latest: the old files are kept for a late write by another program and can be deleted:$paths" ]
	check "$at names the old files" 0 $?
	[ -z "$dir" ] || rm -rf "${dir:?}"
}

latest() { # the trailing comments of the held, the other and the free module
	printf 'module github.com/jeremyhahn/m\n\nrequire (\n\t%s v1.0.0%s\n\t%s v1.0.0%s\n\t%s v1.0.0%s\n)\n' \
		"$held" "${1:+ $1}" "$other" "${2:+ $2}" "$free" "${3:+ $3}" >"$tree/go.mod"
	latest_run
}

latest_run() {
	: >"$tmp/calls"
	save
	env -i HOME="$tmp" PATH="$tmp/latest:/usr/bin:/bin" \
		make -C "$tree" deps-latest >"$tmp/out" 2>"$tmp/err"
	local rc=$?
	[ "$rc" != 0 ] || old_kept
	return "$rc"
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
changed "deps-latest without a hold"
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

# The text of a reason does not matter, also when echo would not print it.
for reason in -n -e -neE "a\\tb\\\\c \\c d\\"; do
	name="deps-latest with the reason $reason"
	latest "// held: $reason" "// indirect; held: $reason"
	check "$name" 0 $?
	expect "$name" "$tmp/out" "$held stays at v1.0.0, held: $reason"
	expect "$name" "$tmp/out" "$other stays at v1.0.0, held: $reason"
	calls "$name" "get $free@v1.1.0 $held@v1.0.0 $other@v1.0.0
mod tidy"
done

printf '%s\n' "$held@v1.1.0" "$other@v1.0.0" "$free@v1.1.0" >"$tmp/tidied"
latest "// held: waits for #1" "// indirect"
check "deps-latest when go mod tidy moves a held module" 2 $?
expect "deps-latest when go mod tidy moves a held module" "$tmp/err" \
	"go mod tidy did not keep the held $held@v1.0.0"
unchanged "deps-latest when go mod tidy moves a held module"

# Another module selects a higher version than the one the comment is on.
name="deps-latest with a hold below the selected version"
cp "$tmp/modules" "$tmp/modules.at"
printf '%s\n' "$held@v1.1.0@false" "$other@v1.0.0@true" "$free@v1.0.0@false" \
	>"$tmp/modules"
latest "// held: waits for #1" "// indirect"
check "$name" 2 $?
expect "$name" "$tmp/err" "$held is held at v1.0.0, but v1.1.0 is selected"
calls "$name" ""
unchanged "$name"
mv "$tmp/modules.at" "$tmp/modules"

printf '%s\n' "$held@v1.0.0" "$other@v1.0.0" "$free@v1.0.0" >"$tmp/tidied"
latest "// held: waits for #1" "// indirect" "// held: waits for #3"
check "deps-latest with every module held" 0 $?
calls "deps-latest with every module held" "mod tidy"

printf '%s\n' "$held@v1.1.0@false" "$free@v1.1.0@false" >"$tmp/modules"
latest ""
check "deps-latest with every module at its latest release" 0 $?
calls "deps-latest with every module at its latest release" "mod tidy"

# A failure leaves both files as they were, with and without a go.sum. The stub
# mv and ln fail when $tmp/fail-<command>-<name> exists, with the name of the file
# they are to move or link. Before the command they run the script
# $tmp/before-<command>-<name> once in the tree, if there is one, and after it the
# script $tmp/after-<command>-<name>. With $tmp/no-exchange, mv refuses --exchange.
# The script then moves a file away with mv and puts its copy in place with ln; the
# names before-mv-<copy>, fail-mv-<copy> and after-mv-<copy> stand for these steps too.
# Before and after the command they add to $tmp/missing which of the two files is
# not there.
for command in mv ln; do
	cat >"$tmp/latest/$command" <<EOF
#!/bin/sh
for arg; do from=\$to; to=\$arg; done
step=$command-\${from##*/}
early=\$step
late=\$step
if [ -e "$tmp/no-exchange" ]; then
	case \$step in
	mv-go.mod | mv-go.sum)
		early=\$step.live
		[ ! "\$from" -ef .deps-latest.*/"\$from.live" ] || early=\$step.new
		;;
	ln-*.new | ln-*.live) late=mv-\${step#ln-} ;;
	esac
fi
hook() {
	for file in go.mod go.sum; do
		[ -e "\$file" ] || echo "\$file \$1 \$step" >>"$tmp/missing"
	done
	for name in "\$step" "\$2"; do
		[ -e "$tmp/\$1-\$name" ] || continue
		$(command -v mv) "$tmp/\$1-\$name" "${tmp:?}/hook"
		. "$tmp/hook"
	done
}
[ ! -e "$tmp/fail-\$step" ] && [ ! -e "$tmp/fail-\$late" ] || exit 1
case "\$*" in *--exchange*) [ ! -e "$tmp/no-exchange" ] || exit 1 ;; esac
hook before "\$early"
"$(command -v $command)" "\$@" || exit
hook after "\$late"
EOF
	chmod +x "$tmp/latest/$command"
done
printf '%s\n' "$held@v1.0.0@false" "$free@v1.0.0@false" >"$tmp/modules"
printf '%s\n' "$held@v1.0.0" "$free@v1.1.0" >"$tmp/tidied"
for before in "a go.sum" "no go.sum"; do
	sum_steps="ln-go.sum mv-go.sum.new"
	[ "$before" = "a go.sum" ] || sum_steps=ln-go.sum.new
	[ -z "$fallback" ] || sum_steps="$sum_steps mv-go.mod"
	for fails in list get mod ln-go.mod mv-go.mod.new $sum_steps; do
		rm -f "$tree/go.sum"
		[ "$before" = "no go.sum" ] || echo "old sum" >"$tree/go.sum"
		name="deps-latest with $before when $fails fails"
		: >"$tmp/fail-$fails"
		latest "// held: waits for #1"
		check "$name" 2 $?
		unchanged "$name"
		rm "$tmp/fail-$fails"
	done
	latest "// held: waits for #1"
	check "deps-latest with $before" 0 $?
	changed "deps-latest with $before"
done

# A failed list of versions names the module and is not an empty one.
: >"$tmp/fail-list"
latest "// held: waits for #1"
check "deps-latest when the versions cannot be listed" 2 $?
expect "deps-latest when the versions cannot be listed" "$tmp/err" \
	"deps-latest: cannot list the versions of $free"
expect "deps-latest when the versions cannot be listed" "$tmp/err" "no network"
calls "deps-latest when the versions cannot be listed" ""
rm "$tmp/fail-list"
: >"$tmp/no-versions"
latest "// held: waits for #1"
check "deps-latest with a module without versions" 0 $?
calls "deps-latest with a module without versions" "mod tidy"
rm "$tmp/no-versions"

# An edit made while the script runs stays: the expected files are those saved
# before the run with the same edit. Without a hook, the edit is made during go
# mod tidy; the hooks make it while the script puts the new files in place.
edited() { # what the edit does, the file it edits, the edit, the hook
	name="deps-latest when $1 ${4:-during the run}"
	echo "$3" >"$tmp/${4:-during}"
	latest "// held: waits for #1"
	check "$name" 2 $?
	expect "$name" "$tmp/err" "deps-latest: $2 changed during the run"
	(cd "$tmp/saved" && eval "$3")
	unchanged "$name"
	if [ -n "${4:-}" ]; then
		[ ! -e "$tmp/$4" ]
		check "$name runs the hook" 0 $?
	fi
	rm -f "$tmp/${4:-during}" "$tree/go.sum"
}
for before in "a go.sum" "no go.sum"; do
	[ "$before" = "no go.sum" ] || echo "old sum" >"$tree/go.sum"
	edited "go.mod is edited beside $before" go.mod "echo '// an edit' >>go.mod"
done
echo "old sum" >"$tree/go.sum"
edited "go.sum is edited" go.sum "echo 'an edit' >>go.sum"
echo "old sum" >"$tree/go.sum"
edited "go.sum is removed" go.sum "rm go.sum"
edited "go.sum is created" go.sum "echo 'an edit' >go.sum"

# before-mv-<file>.new is between the comparison and the replacement. A go.sum that
# was not there is put in place with ln.
for before in "a go.sum" "no go.sum"; do
	put=mv
	[ "$before" = "a go.sum" ] || put=ln
	for hook in before-ln-go.mod after-ln-go.mod "before-$put-go.sum.new" \
		"after-$put-go.sum.new" before-mv-go.mod.new; do
		[ "$before" = "no go.sum" ] || echo "old sum" >"$tree/go.sum"
		edited "go.mod is edited beside $before" go.mod "echo 'module edited' >go.mod" "$hook"
	done
	for hook in before-ln-go.mod after-ln-go.mod "before-$put-go.sum.new"; do
		[ "$before" = "no go.sum" ] || echo "old sum" >"$tree/go.sum"
		edited "go.sum is edited beside $before" go.sum "echo 'an edit' >go.sum" "$hook"
	done
done
for hook in before-ln-go.sum after-ln-go.sum; do
	echo "old sum" >"$tree/go.sum"
	edited "go.sum is edited" go.sum "echo 'an edit' >go.sum" "$hook"
done

# An editor saves by a rename: its new file is not the checked one. Without an
# exchange the name is absent for a moment, and the editor can also save then.
hooks=before-mv
[ -z "$fallback" ] || hooks="before-mv after-mv before-ln"
for target in go.mod go.sum; do
	for hook in $hooks; do
		copy=.new
		[ "$hook" != after-mv ] || copy=
		echo "old sum" >"${tree:?}/go.sum"
		edited "$target is saved as a new file" "$target" \
			"echo 'an edit' >new; mv new $target" "$hook-$target$copy"
	done
done

# A signal does not stop the script while a name is absent, and a file that does
# not go back under its name is kept.
if [ -n "$fallback" ]; then
	for target in go.mod go.sum; do
		name="deps-latest when a signal comes while $target is absent"
		echo "old sum" >"${tree:?}/go.sum"
		echo 'kill -TERM $PPID' >"${tmp:?}/after-mv-$target"
		latest "// held: waits for #1"
		check "$name" 0 $?
		[ ! -e "$tmp/after-mv-$target" ]
		check "$name runs the hook" 0 $?
		changed "$name"

		name="deps-latest when $target is moved away and cannot go back"
		echo "old sum" >"${tree:?}/go.sum"
		: >"${tmp:?}/fail-ln-$target.new"
		: >"${tmp:?}/fail-ln-$target.edit"
		latest "// held: waits for #1"
		check "$name" 2 $?
		expect "$name" "$tmp/err" "the removed $target is ./.deps-latest."
		cmp "$tmp/saved/$target" "$tree"/.deps-latest.*/"$target.edit"
		check "$name keeps $target" 0 $?
		rm -rf "${tree:?}"/.deps-latest.*
		rm -f "${tmp:?}/fail-ln-$target.new" "${tmp:?}/fail-ln-$target.edit"
	done
	rm -f "${tree:?}/go.sum"
fi

# A program that has the old file open writes to it after the move.
for old in go.mod go.sum; do
	name="deps-latest when the old $old is written to after the move"
	echo "old sum" >"$tree/go.sum"
	echo "for live in .deps-latest.*/$old.live; do echo '// an edit' >>\"\$live\"; done" \
		>"$tmp/after-mv-go.mod.new"
	latest "// held: waits for #1"
	check "$name" 2 $?
	expect "$name" "$tmp/err" "deps-latest: $old changed during the run"
	echo "// an edit" >>"$tmp/saved/$old"
	unchanged "$name"
done

# The same during the last comparison, that of the new go.sum: it is too late to
# stop, but what the program writes is still in the kept file. Descriptor 8 is
# the one the program has open; the stub cmp inherits it.
cat >"$tmp/latest/cmp" <<EOF
#!/bin/sh
case "\$*" in
  *"/go.sum go.sum") [ ! -e "$tmp/last-check" ] || {
    rm "$tmp/last-check"
    echo "// late" >&8
  } ;;
esac
exec "$(command -v cmp)" "\$@"
EOF
chmod +x "$tmp/latest/cmp"
for old in go.mod go.sum; do
	name="deps-latest when the old $old is written to during the last check"
	echo "old sum" >"$tree/go.sum"
	exec 8>>"${tree:?}/${old:?}"
	: >"$tmp/last-check"
	late="echo '// late' >>$old"
	latest "// held: waits for #1"
	check "$name" 0 $?
	late=
	exec 8>&-
	[ ! -e "$tmp/last-check" ]
	check "$name writes to it" 0 $?
	changed "$name"
done
rm -f "${tree:?}/go.sum"

# A symbolic link made during the run stays too, with its target, wherever that
# is: missing, beside the link, or at a path that is also right in the directory
# of the copies. A link to the old content is an edit as well.
for link in go.mod go.sum; do
	for target in missing "moved-$link" "$tmp/moved-$link"; do
		edit="ln -sf '$target' $link"
		[ "$target" = missing ] || edit="mv $link '$target'; $edit"
		echo "old sum" >"$tree/go.sum"
		edited "$link becomes a link to $target" "$link" "$edit"
		if [ "$target" = "moved-$link" ]; then
			cmp "$tmp/saved/$target" "$tree/$target"
			check "deps-latest leaves the target $target as it was" 0 $?
		fi
		rm -f "$tree/$link" "$tree/$target" "$tmp/moved-$link"
	done

	for hook in "before-ln-$link" "before-mv-$link.new"; do
		echo "old sum" >"$tree/go.sum"
		edited "$link becomes a link to a missing file" "$link" \
			"ln -sf missing $link" "$hook"
		rm -f "$tree/$link"
	done

	# The link is never moved, so nothing has to put it back.
	: >"$tmp/fail-ln-$link.live"
	: >"$tmp/fail-mv-$link.live"
	echo "old sum" >"$tree/go.sum"
	edited "$link becomes a link that cannot be put back" "$link" "ln -sf missing $link"
	rm -f "$tree/$link" "$tmp/fail-ln-$link.live" "$tmp/fail-mv-$link.live"
done
edited "go.sum is created as a link to a missing file" go.sum "ln -s missing go.sum"

# A program opens a new file while it is in place, and writes to it after the
# script has put the old one back: the write is in the file the error names. The
# hook opens descriptor 8, and a process it leaves behind writes to it when
# $tmp/write exists.
opened() { # name, the file, the hook, what else the hook does, the file in the error
	local path n=0
	rm -f "$tmp/write" "$tmp/written"
	cat >"${tmp:?}/${3:?}" <<EOF
exec 8>>$2
(
	n=0
	while [ ! -e "$tmp/write" ] && [ \$n -lt 600 ]; do n=\$((n + 1)); sleep 0.1; done
	echo '// late' >&8
	: >"$tmp/written"
) >/dev/null 2>&1 &
exec 8>&-
${4:-}
EOF
	latest "// held: waits for #1"
	check "$1" 2 $?
	: >"$tmp/write"
	while [ ! -e "$tmp/written" ] && [ "$n" -lt 100 ]; do
		n=$((n + 1))
		sleep 0.1
	done
	[ -e "$tmp/written" ]
	check "$1 has a late write" 0 $?
	path=$(grep -oE "the ${5:-replaced new} $2 is \./\.deps-latest\.[^/;]+/$2\.(live|edit)" "$tmp/err")
	check "$1 names the ${5:-replaced new} $2" 0 $?
	path=${path##* }
	[ -n "$path" ] && [ "$(tail -n 1 "$tree/$path")" = "// late" ]
	check "$1 keeps the late write" 0 $?
}
: >"$tmp/fail-mv-go.mod.new"
echo "old sum" >"$tree/go.sum"
name="deps-latest with a go.sum when a program has the new go.sum open"
opened "$name" go.sum after-mv-go.sum.new
unchanged "$name"
rm -f "${tree:?}/go.sum"
name="deps-latest with no go.sum when a program has the new go.sum open"
opened "$name" go.sum after-ln-go.sum.new
unchanged "$name"
rm "$tmp/fail-mv-go.mod.new"
# Here a write to the old go.sum stops the run after go.mod is in place.
echo "old sum" >"$tree/go.sum"
name="deps-latest when a program has the new go.mod open"
opened "$name" go.mod after-mv-go.mod.new \
	"for live in .deps-latest.*/go.sum.live; do echo 'an edit' >>\"\$live\"; done"
echo "an edit" >>"$tmp/saved/go.sum"
unchanged "$name"
rm -f "${tree:?}/go.sum"

# An editor saves the file just before the replacement. With an exchange, the new
# file is in place until the edited one goes back, and has the same bytes when it
# is taken away. Without one, the old file is moved away and the editor saves while
# the name is absent.
for target in go.sum go.mod; do
	echo "old sum" >"${tree:?}/go.sum"
	save_target="echo 'an edit' >new; mv new $target"
	if [ -z "$fallback" ]; then
		name="deps-latest when $target changes before the exchange and the new one is open"
		echo "$save_target" >"${tmp:?}/before-mv-${target:?}.new"
		opened "$name" "$target" "after-mv-$target.new"
	else
		name="deps-latest when $target is saved while absent and the old one is open"
		echo "$save_target" >"${tmp:?}/before-ln-${target:?}.new"
		opened "$name" "$target" "before-mv-$target.new" "" removed
	fi
	expect "$name" "$tmp/err" "deps-latest: $target changed during the run"
	echo "an edit" >"${tmp:?}/saved/${target:?}"
	unchanged "$name"
	rm -f "${tree:?}/go.sum"
done

# An edit of the new go.sum stays when go.mod then cannot be replaced, and the
# old go.sum is kept.
kept() { # name, the file whose old content is kept
	cmp "$tmp/saved/$2" "$tree"/.deps-latest.*/"$2.live"
	check "$1 keeps the old $2" 0 $?
	expect "$1" "$tmp/err" "the old $2 is ./.deps-latest."
	[ ! -e "$tree/.deps-latest.lock" ]
	check "$1 gives the lock back" 0 $?
	rm -r "$tree"/.deps-latest.*
}

# The new go.sum is moved away to put the old one back, and an editor saves then.
if [ -n "$fallback" ]; then
	name="deps-latest when go.sum is saved while it is put back and the new one is open"
	echo "old sum" >"${tree:?}/go.sum"
	: >"${tmp:?}/fail-mv-go.mod.new"
	echo "echo 'an edit' >new; mv new go.sum" >"${tmp:?}/before-ln-go.sum.live"
	opened "$name" go.sum after-mv-go.sum.new
	expect "$name" "$tree/go.sum" "an edit"
	kept "$name" go.sum
	rm -f "${tmp:?}/fail-mv-go.mod.new" "${tree:?}/go.sum"
fi

name="deps-latest when the new go.sum is edited"
echo "old sum" >"$tree/go.sum"
echo "echo 'an edit' >>go.sum; echo 'module edited' >go.mod" >"$tmp/before-mv-go.mod.new"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tree/go.sum" "an edit"
expect "$name" "$tree/go.mod" "module edited"
kept "$name" go.sum

# The same when go.mod is replaced and only the new go.sum is edited.
for hook in before-mv-go.mod.new after-mv-go.mod.new; do
	name="deps-latest when only the new go.sum is edited $hook"
	echo "old sum" >"$tree/go.sum"
	echo "echo 'an edit' >>go.sum" >"$tmp/$hook"
	latest "// held: waits for #1"
	check "$name" 2 $?
	expect "$name" "$tmp/err" "deps-latest: go.sum changed during the run"
	expect "$name" "$tree/go.sum" "an edit"
	same go.mod
	check "$name leaves go.mod as it was" 0 $?
	kept "$name" go.sum
done

# The same when the new go.sum becomes a link to its own content.
name="deps-latest when the new go.sum becomes a link"
echo "old sum" >"$tree/go.sum"
echo "mv go.sum '$tmp/moved'; ln -s '$tmp/moved' go.sum" >"$tmp/before-mv-go.mod.new"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tmp/err" "deps-latest: go.sum changed during the run"
[ "$(readlink "$tree/go.sum")" = "$tmp/moved" ]
check "$name leaves the link" 0 $?
same go.mod
check "$name leaves go.mod as it was" 0 $?
kept "$name" go.sum
rm "$tree/go.sum" "$tmp/moved"

# A new file that another program removes stays removed, and the old one is kept.
removed() { # name, the removed file, the other file, the hook
	echo "rm $2" >"$tmp/$4"
	latest "// held: waits for #1"
	check "$1" 2 $?
	expect "$1" "$tmp/err" "deps-latest: $2 changed during the run"
	[ ! -e "$tree/$2" ]
	check "$1 leaves $2 removed" 0 $?
	same "$3"
	check "$1 leaves $3 as it was" 0 $?
}
name="deps-latest with a go.sum when the new go.sum is removed"
echo "old sum" >"$tree/go.sum"
removed "$name" go.sum go.mod before-mv-go.mod.new
kept "$name" go.sum
name="deps-latest with no go.sum when the new go.sum is removed"
removed "$name" go.sum go.mod before-mv-go.mod.new
no_copies "$name"
name="deps-latest when the new go.mod is removed"
echo "old sum" >"$tree/go.sum"
removed "$name" go.mod go.sum after-mv-go.mod.new
kept "$name" go.mod
rm "$tree/go.sum"

# A go.sum made during the run stays, also when the run has no new one.
rm -f "$tree/go.sum"
echo "rm .deps-latest.*/go.sum" >"$tmp/during"
edited "go.sum is created and none is new" go.sum "echo 'an edit' >go.sum" \
	before-mv-go.mod.new
rm "$tmp/during"

# Two edits of one file, before and after the move: both are kept. Without an
# exchange, the second one is made while the name is absent.
name="deps-latest when go.mod is edited twice"
echo "old sum" >"$tree/go.sum"
echo "echo '// first' >>go.mod" >"$tmp/before-mv-go.mod.new"
second=after-mv-go.mod.new
[ -z "$fallback" ] || second=after-mv-go.mod
echo "echo 'module edited' >go.mod" >"${tmp:?}/${second:?}"
latest "// held: waits for #1"
check "$name" 2 $?
echo "// first" >>"$tmp/saved/go.mod"
expect "$name" "$tmp/err" "the edited go.mod is ./.deps-latest."
edit=$(echo "$tree"/.deps-latest.*/go.mod.edit)
if [ -n "$fallback" ]; then
	expect "$name" "$tree/go.mod" "module edited"
	cmp "$tmp/saved/go.mod" "$edit"
else
	expect "$name" "$edit" "module edited"
	same go.mod
fi
check "$name keeps the first edit" 0 $?
rm -rf "${tree:?}"/.deps-latest.*
rm -f "${tmp:?}/${second:?}" "${tree:?}/go.sum"

# A second run is refused while the first has the lock, and leaves the lock.
cat >"$tmp/during" <<EOF
rm "$tmp/during"
./scripts/deps-latest.sh >"$tmp/second" 2>&1
echo "second run: rc=\$?" >>"$tmp/second"
[ ! -d .deps-latest.lock ] || echo "the lock is there" >>"$tmp/second"
EOF
name="deps-latest with a second run"
latest "// held: waits for #1"
check "$name" 0 $?
expect "$name" "$tmp/second" "remove the directory ./.deps-latest.lock"
expect "$name" "$tmp/second" "second run: rc=1"
expect "$name" "$tmp/second" "the lock is there"
calls "$name" "get $free@v1.1.0 $held@v1.0.0
mod tidy"
changed "$name"
rm "$tree/go.sum"

# A lock that a killed run left stays until it is removed by hand.
name="deps-latest with a lock left behind"
mkdir "$tree/.deps-latest.lock"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tmp/err" "remove the directory ./.deps-latest.lock"
calls "$name" ""
rmdir "$tree/.deps-latest.lock"
check "$name leaves the lock" 0 $?
unchanged "$name"

# A symbolic link is refused and stays as it is, also one to a missing file.
mkdir "$tree/shared"
for link in go.mod go.sum; do
	for target in "shared/$link" shared/missing; do
		name="deps-latest when $link is a link to $target"
		echo "module github.com/jeremyhahn/m" >"$tree/go.mod"
		echo "old sum" >"$tree/go.sum"
		mv "$tree/$link" "$tree/shared/$link"
		ln -s "$target" "$tree/$link"
		latest_run
		check "$name" 2 $?
		expect "$name" "$tmp/err" "deps-latest: $link is a symbolic link"
		calls "$name" ""
		[ "$(readlink "$tree/$link")" = "$target" ]
		check "$name leaves the link" 0 $?
		unchanged "$name"
		rm -f "$tree/$link"
	done
done
rm -r "$tree/shared"

# A file that cannot be put back either is kept. go.mod is replaced last, so only
# an edit after that makes the script put it back.
name="deps-latest when go.sum cannot be put back"
echo "old sum" >"$tree/go.sum"
: >"$tmp/fail-mv-go.mod.new"
: >"$tmp/fail-mv-go.sum.live"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tmp/err" "deps-latest: cannot replace go.mod"
kept "$name" go.sum
rm "$tmp/fail-mv-go.mod.new" "$tmp/fail-mv-go.sum.live"

name="deps-latest when go.mod cannot be put back"
echo "old sum" >"$tree/go.sum"
echo "echo 'an edit' >>go.sum" >"$tmp/after-mv-go.mod.new"
: >"$tmp/fail-mv-go.mod.live"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tmp/err" "deps-latest: go.sum changed during the run"
kept "$name" go.mod
rm "$tmp/fail-mv-go.mod.live"

# While the script puts go.sum back, another program saves a new one.
save_sum="echo 'an edit' >new; mv new go.sum"
hooks=before-mv-go.sum.live
[ -z "$fallback" ] || hooks="$hooks before-ln-go.sum.live"
for hook in $hooks; do
	name="deps-latest when go.sum is edited while it is put back $hook"
	echo "old sum" >"$tree/go.sum"
	echo "echo 'module edited' >go.mod" >"$tmp/after-mv-go.sum.new"
	echo "$save_sum" >"${tmp:?}/${hook:?}"
	latest "// held: waits for #1"
	check "$name" 2 $?
	expect "$name" "$tree/go.sum" "an edit"
	expect "$name" "$tree/go.mod" "module edited"
	kept "$name" go.sum
	rm -f "${tmp:?}/${hook:?}"
done
name="deps-latest when go.sum is edited while it is removed again"
rm -f "$tree/go.sum"
echo "echo 'module edited' >go.mod" >"$tmp/after-ln-go.sum.new"
echo "$save_sum" >"$tmp/before-mv-go.sum"
latest "// held: waits for #1"
check "$name" 2 $?
expect "$name" "$tree/go.sum" "an edit"
expect "$name" "$tree/go.mod" "module edited"
no_copies "$name"

# Both names are there at each step, also when the script puts the files back, and
# a file with no new content is not replaced. Without an exchange, a name is absent
# only from the move of its file to the link of the copy.
absent='^(go\.mod|go\.sum) (after mv-\1|before ln-\1\.(new|live))$'
present() { # name, the expected exit code, the hook, the edit
	echo "old sum" >"$tree/go.sum"
	[ -z "${3:-}" ] || echo "$4" >"$tmp/$3"
	rm -f "$tmp/missing"
	latest "// held: waits for #1"
	check "$1" "$2" $?
	if [ -n "$fallback" ] && [ -e "$tmp/missing" ]; then
		! grep -qvE "$absent" "$tmp/missing"
	else
		[ ! -e "$tmp/missing" ]
	fi
	check "$1 has both files at each step" 0 $?
}
present "deps-latest with new files" 0
present "deps-latest when it puts both files back" 2 after-mv-go.mod.new \
	"echo '// an edit' >>\"\$(echo .deps-latest.*/go.mod.live)\""
expect "deps-latest when it puts both files back" "$tree/go.mod" "// an edit"
no_copies "deps-latest when it puts both files back"

name="deps-latest without a version change"
: >"$tmp/no-change"
echo "ln -f go.mod '$tmp/at-go.mod'; ln -f go.sum '$tmp/at-go.sum'" >"$tmp/during"
present "$name" 0
unchanged "$name"
for file in go.mod go.sum; do
	[ "$tree/$file" -ef "$tmp/at-$file" ]
	check "$name leaves $file in place" 0 $?
done

# An edit of a go.mod with no new content stays when only go.sum has a new one.
echo "old sum" >"$tree/go.sum"
echo "echo 'new sum' >>\"\$(echo .deps-latest.*/go.sum)\"" >"$tmp/during"
edited "go.mod has no new content and is edited" go.mod "echo '// an edit' >>go.mod" \
	before-mv-go.sum.new

# An old go.sum the run no longer needs is removed, but not an edited one.
echo "rm .deps-latest.*/go.sum" >"$tmp/during"
name="deps-latest when go.sum is not needed"
echo "old sum" >"$tree/go.sum"
latest "// held: waits for #1"
check "$name" 0 $?
[ ! -e "$tree/go.sum" ]
check "$name removes go.sum" 0 $?
no_copies "$name"
for hook in after-ln-go.sum before-mv-go.sum; do
	echo "old sum" >"$tree/go.sum"
	edited "go.sum is not needed and is edited" go.sum "$save_sum" "$hook"
done
rm "$tmp/during" "$tmp/no-change"

rm "$tree/go.mod"
latest_run
check "deps-latest stops when the hold cannot be read" 2 $?
expect "deps-latest stops when the hold cannot be read" "$tmp/err" \
	"go.mod: cannot read it"
calls "deps-latest stops when the hold cannot be read" ""

[ -z "${1:-}" ] || exit $fail

# The same with the real go and a module proxy in a local directory: the update
# of free requires a newer held, that of plain does not.
plain=github.com/jeremyhahn/plain
inrepo=github.com/jeremyhahn/inrepo
loose=github.com/jeremyhahn/loose
solo=github.com/jeremyhahn/solo
gocache=$(go env GOCACHE)
mkdir -p "$tmp/publish" "$tree/inrepo"

cat >"$tmp/publish/main.go" <<'EOF'
// Writes module versions to the proxy tree PROXY. Each argument after it is
// module@version, module@version=required@version, or, when no package imports
// the required module, module@version=~required@version.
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
			required, unused := strings.CutPrefix(required, "~")
			dep, depVersion, _ := strings.Cut(required, "@")
			gomod += "\nrequire " + dep + " " + depVersion + "\n"
			if !unused {
				source += "\nimport _ \"" + dep + "\"\n"
			}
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
	"$plain@v1.0.0=$held@v1.0.0" "$plain@v1.1.0=$held@v1.0.0" \
	"$loose@v1.0.0=~$held@v1.0.0" "$loose@v1.1.0=~$held@v1.0.0" \
	"$solo@v1.0.0" "$solo@v1.1.0"
check "the local module proxy is written" 0 $?

printf 'package main\n\nimport (\n\t_ "%s"\n\t_ "%s"\n)\n\nfunc main() {}\n' \
	"$free" "$held" >"$tree/main.go"
printf 'module github.com/jeremyhahn/m\n\ngo 1.26\n\nrequire (\n\t%s v1.0.0\n\t%s v1.0.0 // held: waits for #1\n)\n' \
	"$free" "$held" >"$tree/go.mod"
real go mod tidy
check "the go.mod with a conflict is tidy" 0 $?
save
real make deps-latest
check "deps-latest with an update that needs a newer held module" 2 $?
expect "deps-latest with an update that needs a newer held module" "$tmp/err" \
	"$free@v1.1.0 requires $held@v1.1.0"
unchanged "deps-latest with an update that needs a newer held module"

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
save
real make deps-latest
check "deps-latest with an update beside a held module" 0 $?
old_kept
changed "deps-latest with an update beside a held module"
updated v1.1.0 | cmp - "$tree/go.mod"
check "deps-latest moves only the module that is not held" 0 $?

# go mod tidy fails, or drops the requirement of a held module that no package
# imports any more. loose still requires held at the same version; solo does not.
imports() { # the modules main.go imports
	printf 'package main\n\n'
	printf 'import _ "%s"\n' "$@"
	printf '\nfunc main() {}\n'
}

tidied() { # name, the module with an update, the held module, more go.mod lines
	imports "$2" "$3" >"$tree/main.go"
	printf 'module github.com/jeremyhahn/m\n\ngo 1.26\n\nrequire (\n\t%s v1.0.0\n\t%s v1.0.0 // held: waits for #1\n)\n%s' \
		"$2" "$3" "${4:-}" >"$tree/go.mod"
	rm -f "$tree/go.sum"
	real go mod tidy
	check "the go.mod for $1 is tidy" 0 $?
	save
}

tidy_refused() { # name, the error
	real make deps-latest
	check "$1" 2 $?
	expect "$1" "$tmp/err" "$2"
	unchanged "$1"
}

name="deps-latest with an import no module has"
tidied "$name" "$solo" "$held"
imports "$solo" "$held" github.com/jeremyhahn/missing >"$tree/main.go"
tidy_refused "$name" "github.com/jeremyhahn/missing"

name="deps-latest when go mod tidy drops a held module"
tidied "$name" "$solo" "$held"
imports "$solo" >"$tree/main.go"
tidy_refused "$name" "go mod tidy did not keep the held $held@v1.0.0"

name="deps-latest when go mod tidy drops a held comment"
tidied "$name" "$loose" "$held"
imports "$loose" >"$tree/main.go"
tidy_refused "$name" "go mod tidy did not keep the hold on $held@v1.0.0: waits for #1"

name="deps-latest when go mod tidy drops a held in-repo module"
tidied "$name" "$solo" "$inrepo" "
replace $inrepo => ./inrepo
"
imports "$solo" >"$tree/main.go"
tidy_refused "$name" "go mod tidy did not keep the held $inrepo@v1.0.0"

if [ -n "${fallback_pid:-}" ]; then
	wait "$fallback_pid" || fail=1
	while IFS= read -r line; do
		echo "without --exchange: $line"
	done <"$tmp/fallback"
fi
exit $fail
