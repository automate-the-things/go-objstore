#!/usr/bin/env bash
# Tests for deps-check.sh: a module behind its latest release passes only with a
# held comment that gives a reason. A stub go reports the update, so no network
# is needed. Run: scripts/deps-check_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
script=$here/deps-check.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

mod=example.com/dep
mkdir -p "$tmp/bin" "$tmp/mod"
fail=0

# Stub go: answers `go list -m -u ...` with the lines of $tmp/updates.
cat >"$tmp/bin/go" <<EOF
#!/bin/sh
case "\$1 \$2 \$3" in
  'list -m -u') exec cat "$tmp/updates" ;;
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

: >"$tmp/updates"
gomod ""
run
check "a module at its latest release passes" 0 $?

exit $fail
