#!/usr/bin/env bash
# Tests for the module proxy the Makefile hands to docker: the caller's value is
# data, never make syntax. docker is a stub, so no Docker and no network are
# needed. Run: scripts/build-proxy_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "${tmp:?}"' EXIT
fail=0

check() { # name, expected rc, actual rc
	if [ "$2" != "$3" ]; then
		echo "FAIL: $1 (want rc=$2, got rc=$3)"
		fail=1
	else
		echo "ok: $1"
	fi
}

# A docker that records its arguments, one a line, and writes the variable each
# goproxy secret names, as its environment has it, to the file proxy.
mkdir "$tmp/bin"
cat >"$tmp/bin/docker" <<EOF
#!/bin/sh
printf '%s\n' "\$@" >>"$tmp/args"
for arg; do
	case \$arg in
	id=goproxy,env=*) printenv "\${arg#id=goproxy,env=}" >>"$tmp/proxy" ;;
	esac
done
EOF
chmod +x "$tmp/bin/docker"
: >"$tmp/secret"

run() { # variables of the environment, --, arguments of make
	local vars=()
	while [ "$1" != -- ]; do
		vars+=("$1")
		shift
	done
	shift
	: >"$tmp/args"
	: >"$tmp/proxy"
	env -i PATH="$tmp/bin:$PATH" HOME="$tmp" TMPDIR="$tmp" "${vars[@]}" \
		make --no-print-directory -C "$here/.." MODULE_ENV_FILE="$tmp/secret" "$@" \
		</dev/null >"$tmp/out" 2>&1
}

no_marker() { # name
	[ ! -e "$tmp/marker" ]
	check "$1 runs no make function" 0 $?
	rm -f "$tmp/marker"
}

# raw checks one way to pass the value. The value is passed as it is here, also on
# the command line of make: no "$" is doubled for make. The same bytes must arrive,
# so "$$" stays two characters.
value="https://u:a\$xb\$\$c\$(shell touch $tmp/marker)@proxy.example.com|direct"
raw() { # name, variable, then as run
	local name=$1 var=$2
	shift 2
	run "$@" docker-build-min-go
	check "make docker-build-min-go with $name" 0 $?
	[ "$(grep '^id=goproxy' "$tmp/args")" = "id=goproxy,env=$var" ]
	check "$name: docker gets the name $var" 0 $?
	printf '%s\n' "$value" | cmp -s - "$tmp/proxy"
	check "$name: docker gets the value byte for byte" 0 $?
	no_marker "$name"

	# Any other recipe, as one that runs go, has the same value.
	run "$@" --eval "print-proxy: ; @printenv $var" print-proxy
	check "a recipe with $name" 0 $?
	printf '%s\n' "$value" | cmp -s - "$tmp/out"
	check "$name: a recipe gets the value byte for byte" 0 $?
	no_marker "a recipe with $name"

	run "$@" -n docker-build-min-go
	check "make -n with $name" 0 $?
	! grep -qF proxy.example.com "$tmp/out"
	check "$name: make -n prints no proxy" 0 $?
	no_marker "make -n with $name"
}

for var in GO_BUILD_PROXY GOPROXY; do
	raw "$var in the environment" "$var" "$var=$value" --
	raw "$var on the command line" "$var" -- "$var=$value"
done

run -- docker-build-min-go
check "make docker-build-min-go without a proxy" 0 $?
grep -qx buildx "$tmp/args"
check "without a proxy: docker builds" 0 $?
! grep -q goproxy "$tmp/args"
check "without a proxy: no goproxy secret is named" 0 $?

exit $fail
