#!/usr/bin/env bash
# check-fips-artifacts.sh -- fail when a release artifact records the wrong
# Go Cryptographic Module.
#
# Usage: check-fips-artifacts.sh fips <version> <file>...
#        check-fips-artifacts.sh standard <file>...
#
# Reads the build settings of each file with `go version -m`. In mode `fips`
# each file must record GOFIPS140=<version>, or <version> followed by "-" and
# the short hash the toolchain adds. In mode `standard` a file must record no
# GOFIPS140 setting, or the value `off`. A file whose build settings cannot be
# read and an empty file list fail in both modes: a check that cannot run must
# not pass (go-objstore#390).
set -u

usage() {
	echo "usage: check-fips-artifacts.sh fips <version> <file>..." >&2
	echo "       check-fips-artifacts.sh standard <file>..." >&2
	exit 2
}

[ $# -ge 1 ] || usage
mode=$1
shift

want=""
case "$mode" in
fips)
	[ $# -ge 1 ] && [ -n "$1" ] || usage
	want=$1
	shift
	;;
standard) ;;
*) usage ;;
esac

if [ $# -eq 0 ]; then
	echo "check-fips-artifacts: no files to check" >&2
	exit 1
fi

matches_want() { # recorded value
	[ "$1" = "$want" ] && return 0
	case "$1" in
	"$want"-*) [[ ${1#"$want"-} =~ ^[0-9a-f]{7,}$ ]] ;;
	*) return 1 ;;
	esac
}

check_file() { # file
	local file=$1 out kind setting value settings=0 found=0 bad=0

	if ! out=$(go version -m "$file" 2>&1); then
		echo "check-fips-artifacts: $file: cannot read the build settings: $out" >&2
		return 1
	fi

	while IFS=$'\t' read -r kind setting; do
		[ "$kind" = build ] || continue
		settings=1
		case "$setting" in
		GOFIPS140=*) value=${setting#GOFIPS140=} ;;
		*) continue ;;
		esac
		found=1
		if [ "$mode" = fips ]; then
			if ! matches_want "$value"; then
				echo "check-fips-artifacts: $file: records GOFIPS140=$value, want $want" >&2
				bad=1
			fi
		elif [ "$value" != off ]; then
			echo "check-fips-artifacts: $file: a standard artifact records GOFIPS140=$value" >&2
			bad=1
		fi
	done <<<"$out"

	if [ "$settings" -eq 0 ]; then
		echo "check-fips-artifacts: $file: has no Go build settings" >&2
		return 1
	fi
	if [ "$mode" = fips ] && [ "$found" -eq 0 ]; then
		echo "check-fips-artifacts: $file: records no GOFIPS140 setting, want $want" >&2
		return 1
	fi
	return "$bad"
}

fail=0
for file in "$@"; do
	if check_file "$file"; then
		echo "check-fips-artifacts: $file: ok ($mode)"
	else
		fail=1
	fi
done

exit "$fail"
