#!/usr/bin/env bash
# Tests for check-fips-artifacts.sh: real binaries built with the pinned module,
# with `latest` and without a module, and a stand-in `go` for the recorded values
# a build cannot produce. Run: scripts/check-fips-artifacts_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
script=$here/check-fips-artifacts.sh
pin=v1.26.0
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "${tmp:?}"' EXIT

fail=0

run() {
	bash "$script" "$@" >"${tmp:?}/out" 2>"${tmp:?}/err"
}

check() { # name, expected rc, actual rc
	if [ "$2" != "$3" ]; then
		echo "FAIL: $1 (want rc=$2, got rc=$3)"
		cat "$tmp/err"
		fail=1
	else
		echo "ok: $1"
	fi
}

names() { # name, file: the last error names the file
	case "$(cat "$tmp/err")" in
	*"$2"*) echo "ok: $1" ;;
	*)
		echo "FAIL: $1 (the error does not name $2)"
		fail=1
		;;
	esac
}

mkdir -p "${tmp:?}/src" "${tmp:?}/bin"
printf 'module fipscheck\n\ngo 1.26\n' >"${tmp:?}/src/go.mod"
cat >"${tmp:?}/src/main.go" <<'EOF'
package main

import (
	"crypto/sha256"
	"fmt"
)

func main() { fmt.Printf("%x\n", sha256.Sum256(nil)) }
EOF

build() { # output name, GOFIPS140 value or empty for none
	(
		cd "$tmp/src" || exit 1
		unset GOFIPS140
		if [ -n "$2" ]; then export GOFIPS140=$2; fi
		GOWORK=off GOFLAGS='' CGO_ENABLED=0 go build -o "$tmp/$1" .
	) || {
		echo "FAIL: cannot build $1"
		exit 1
	}
}

build pinned "$pin"
build latest latest
build standard ""
printf 'not a binary\n' >"${tmp:?}/text"
chmod +x "$tmp/text"

run fips "$pin" "$tmp/pinned"
check "fips: the pinned module passes" 0 $?
run fips "$pin" "$tmp/latest"
check "fips: latest fails" 1 $?
names "fips: latest is named" "$tmp/latest"
run fips "$pin" "$tmp/standard"
check "fips: no module fails" 1 $?
names "fips: no module is named" "$tmp/standard"
run fips "$pin" "$tmp/pinned" "$tmp/latest"
check "fips: one wrong file of two fails" 1 $?
run fips "$pin" "$tmp/latest" "$tmp/pinned"
check "fips: a wrong file before a right one fails" 1 $?

run standard "$tmp/standard"
check "standard: no module passes" 0 $?
run standard "$tmp/pinned"
check "standard: the pinned module fails" 1 $?
names "standard: the pinned file is named" "$tmp/pinned"
run standard "$tmp/latest"
check "standard: latest fails" 1 $?
run standard "$tmp/standard" "$tmp/pinned"
check "standard: one wrong file of two fails" 1 $?

for args in "fips $pin" standard; do
	# shellcheck disable=SC2086 # args is a mode and its version, two words
	run $args "$tmp/missing"
	check "$args: a missing file fails" 1 $?
	names "$args: the missing file is named" "$tmp/missing"
	# shellcheck disable=SC2086
	run $args "$tmp/text"
	check "$args: a file that is no Go binary fails" 1 $?
	names "$args: the file that is no Go binary is named" "$tmp/text"
	# shellcheck disable=SC2086
	run $args
	check "$args: an empty file list fails" 1 $?
done

run
check "no arguments is a usage error" 2 $?
run fips
check "fips without a version is a usage error" 2 $?
run other "$tmp/standard"
check "an unknown mode is a usage error" 2 $?

# A stand-in go prints the recorded value under test.
cat >"${tmp:?}/bin/go" <<'EOF'
#!/bin/sh
printf '%s: go1.26.0\n\tpath\tfipscheck\n\tbuild\t-compiler=gc\n' "$3"
printf '\tbuild\tGOFIPS140=%s\n' "$RECORDED"
EOF
chmod +x "$tmp/bin/go"

recorded() { # expected rc, recorded value, mode and version...
	local rc=$1 value=$2
	shift 2
	RECORDED=$value PATH="$tmp/bin:$PATH" run "$@" file
	check "$*: recorded $value" "$rc" $?
}

recorded 0 "$pin" fips "$pin"
recorded 0 "$pin-c2097c7c" fips "$pin"
recorded 1 "${pin}1" fips "$pin"
recorded 1 "${pin}1-c2097c7c" fips "$pin"
recorded 1 "$pin-" fips "$pin"
recorded 1 "$pin-rc1" fips "$pin"
recorded 1 "$pin-c2097c7c-dirty" fips "$pin"
recorded 1 v1x26.0 fips "$pin"
recorded 1 latest fips "$pin"
recorded 1 off fips "$pin"
recorded 0 off standard
recorded 1 "$pin" standard

exit $fail
