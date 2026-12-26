#!/usr/bin/env bash
# Tests for build-min-go.sh. The installed go builds a small tree whose go line
# names that same go, so no toolchain is downloaded and no network is needed.
# Run: scripts/build-min-go_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
script=$here/build-min-go.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# One go, asked once: in the repository the toolchain line of go.mod could
# answer for another release.
{
	read -r goroot
	read -r gocache
	read -r have
} < <(cd "$tmp" && GOTOOLCHAIN=local go env GOROOT GOCACHE GOVERSION)
have=${have#go}
tree=$tmp/tree
mkdir -p "$tree/nested" "$tmp/bin"
fail=0

run() { # PATH entry to search first, tree, nested modules
	local path=$1 dir=${2:-$tree}
	shift "$(($# < 2 ? $# : 2))"
	env -i -C "$dir" HOME="$tmp" PATH="$path:/usr/bin:/bin" GOCACHE="$gocache" \
		GOMODCACHE="$tmp/modcache" GOPROXY=off GOWORK=off GO_BUILD_TAGS="one two" \
		sh "$script" "${@:-nested}" >"$tmp/out" 2>"$tmp/err"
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

gomod() { # directory, go version
	printf 'module example.com/%s\n\ngo %s\n' "$(basename "$(cd "$1" && pwd)")" "$2" >"$1/go.mod"
}

# The root module compiles only with both build tags.
echo 'package tree' >"$tree/lib.go"
printf '//go:build !one || !two\n\npackage tree\n\nvar _ = missingTag\n' >"$tree/tags.go"
echo 'package nested' >"$tree/nested/lib.go"

gomod "$tree" "$have"
gomod "$tree/nested" "$have"
run "$goroot/bin"
check "modules on the minimum version build" 0 $?
expect "modules on the minimum version" "$tmp/out" "go version go$have "

gomod "$tree/nested" 1.999.0
run "$goroot/bin"
check "a nested module that needs a newer go is refused" 1 $?
expect "a nested module that needs a newer go" "$tmp/err" "requires go >= 1.999.0"
gomod "$tree/nested" "$have"

# A toolchain line names the release to prefer, never the one to build with.
printf '\ntoolchain go1.999.0\n' >>"$tree/go.mod"
run "$goroot/bin"
check "a newer toolchain line is not followed" 0 $?
expect "a newer toolchain line" "$tmp/out" "go version go$have "

echo 'package nested; var _ = missing' >"$tree/nested/lib.go"
run "$goroot/bin"
check "a nested module that does not compile fails" 1 $?
echo 'package nested' >"$tree/nested/lib.go"

gomod "$tree" 1.999.0
run "$goroot/bin"
check "a minimum version that is not available fails" 1 $?
expect "a minimum version that is not available" "$tmp/err" "go1.999.0 is not available"

echo 'module example.com/tree' >"$tree/go.mod"
run "$goroot/bin"
check "a go.mod without a go line fails" 1 $?
expect "a go.mod without a go line" "$tmp/err" "go.mod has no go line"

# A go that ignores GOTOOLCHAIN and runs a newer release.
printf '#!/bin/sh\necho "go version go1.27.40 linux/amd64"\n' >"$tmp/bin/go"
chmod +x "$tmp/bin/go"
gomod "$tree" 1.27.4
run "$tmp/bin"
check "another go release is refused" 1 $?
expect "another go release" "$tmp/err" "go.mod names go 1.27.4, but this is go version go1.27.40"

# The min-go stage builds what Dockerfile.dockerignore leaves in the context.
# admitted applies that file's rules to one path: the last pattern that matches
# the path or a directory above it decides.
devcontainer=$here/../build/docker/devcontainer
rules=()
while read -r line; do
	case $line in
	'' | '#'*) continue ;;
	!*) verdict=1 line=${line#!} ;;
	*) verdict=0 ;;
	esac
	line=${line//./\\.}
	line=${line//'**/'/$'\1'}
	line=${line//'*'/'[^/]*'}
	line=${line//$'\1'/'(.*/)?'}
	rules+=("$verdict^$line(/.*)?\$")
done <"$devcontainer/Dockerfile.dockerignore"

admitted() { # path
	local rule verdict=1
	for rule in "${rules[@]}"; do
		[[ $1 =~ ${rule:1} ]] && verdict=${rule:0:1}
	done
	[ "$verdict" = 1 ]
}

awk '/^FROM / { stage = $NF } stage == "min-go" && $0 == "COPY . ." { found = 1 } END { exit !found }' \
	"$devcontainer/Dockerfile"
check "the min-go stage takes the whole context" 0 $?

n=0 left=0
while IFS= read -r f; do
	n=$((n + 1))
	admitted "$f" || { echo "not in the build context: $f"; left=$((left + 1)); }
done < <(git -C "$here/.." ls-files '*.go')
[ "$n" -gt 0 ] && [ "$left" = 0 ]
check "every tracked Go file is in the build context" 0 $?

for f in .env ci.env .git/config .git/x.go .claude/wt/x.go bin/objstore cmd/bin/x.go \
	coverage.out config.yaml gomodauth.env test/integration/server/certs/server.key \
	examples/node_modules/x/x.go vendor/x/x.go; do
	! admitted "$f"
	check "$f is not in the build context" 0 $?
done

# A checkout of the four modules, copied through those rules and built.
src=$tmp/src
nested=(backup api/sdks/go examples/encryption)
for m in . "${nested[@]}"; do
	mkdir -p "$src/$m"
	gomod "$src/$m" "$have"
	echo 'package lib' >"$src/$m/lib.go"
done

context_build() {
	rm -rf "$tmp/ctx"
	while IFS= read -r f; do
		admitted "$f" || continue
		mkdir -p "$tmp/ctx/$(dirname "$f")"
		cp "$src/$f" "$tmp/ctx/$f"
	done < <(find "$src" -type f -printf '%P\n')
	run "$goroot/bin" "$tmp/ctx" "${nested[@]}"
}

context_build
check "the build context builds" 0 $?
for m in . "${nested[@]}"; do
	mkdir "$src/$m/newdir"
	echo 'package newdir; var _ = missingInNewdir' >"$src/$m/newdir/new.go"
	context_build
	check "a new directory in $m that does not compile fails" 1 $?
	expect "a new directory in $m" "$tmp/err" "undefined: missingInNewdir"
	rm -r "$src/$m/newdir"
done

# The Dockerfile takes the proxy as a secret in the three steps that fetch, and
# declares no build argument for it.
[ "$(grep -c -- '--mount=type=secret,id=goproxy' "$devcontainer/Dockerfile")" = 3 ]
check "the three steps that fetch mount the proxy secret" 0 $?
! grep -qE '^[[:space:]]*(ARG|ENV)[[:space:]].*GO_BUILD_PROXY' "$devcontainer/Dockerfile"
check "the Dockerfile has no build argument for the proxy" 0 $?

# go mod verify fetches what the module cache does not have, so a RUN exports
# the proxy before it, or gives it on the command itself.
verify_proxied() { # Dockerfile
	awk '
		/^[[:space:]]*#/ { next }
		{ run = run $0 }
		sub(/\\$/, "", run) { next }
		{
			parts = split(run, part, "go mod verify")
			before = ""
			for (i = 1; i < parts; i++) {
				n++
				before = before part[i]
				if (!index(before, "export GOPROXY=\"$proxy\";") && part[i] !~ /GOPROXY="[$]proxy" $/) bad = 1
			}
			run = ""
		}
		END { exit !(n && !bad) }
	' "$1"
}
verify_proxied "$devcontainer/Dockerfile"
check "every go mod verify has the proxy" 0 $?
sed '/export GOPROXY=/d' "$devcontainer/Dockerfile" >"$tmp/Dockerfile"
verify_proxied "$tmp/Dockerfile"
check "a go mod verify without the proxy is found" 1 $?

# make docker-build with a docker that records the arguments of each build, one
# a line, and the value of each goproxy secret, and has no image. The proxies
# are words, not addresses.
mkdir "$tmp/stub"
cat >"$tmp/stub/docker" <<EOF
#!/bin/sh
[ "\$1" = buildx ] || exit 1
printf '%s\n' "\$@" >>"$tmp/args"
for arg; do
	case \$arg in
	id=goproxy,env=*) printenv "\${arg#id=goproxy,env=}" >>"$tmp/proxies" ;;
	esac
done
EOF
chmod +x "$tmp/stub/docker"
: >"$tmp/secret"

docker_build() { # variables of the environment, --, arguments of make
	local vars=()
	while [ "$1" != -- ]; do
		vars+=("$1")
		shift
	done
	shift
	: >"$tmp/args"
	: >"$tmp/proxies"
	env -i PATH="$tmp/stub:$PATH" HOME="$tmp" TMPDIR="$tmp" "${vars[@]}" \
		make --no-print-directory -C "$here/.." MODULE_ENV_FILE="$tmp/secret" "$@" >"$tmp/out" 2>&1
}

proxied() { # name, proxy every build must get or nothing, then as docker_build
	local name=$1 proxy=$2 want=0
	shift 2
	docker_build "$@" docker-build
	check "make docker-build with $name" 0 $?
	[ "$(grep -cx buildx "$tmp/args")" = 4 ]
	check "$name: the four images are built" 0 $?
	[ -z "$proxy" ] || want=4
	[ "$(grep -c '^id=goproxy' "$tmp/args")" = "$want" ] &&
		[ "$(grep -c '' "$tmp/proxies")" = "$want" ] &&
		[ "$(grep -cxF -- "$proxy" "$tmp/proxies")" = "$want" ]
	check "$name: every build gets the proxy it must" 0 $?
	! grep -qE '^(--build-arg=)?(GO_BUILD_PROXY|GOPROXY)(=|$)|explicit|fallback' "$tmp/args"
	check "$name: no build argument carries the proxy" 0 $?
	docker_build "$@" -n docker-build-min-go
	check "make -n with $name" 0 $?
	expect "make -n with $name" "$tmp/out" "--target min-go"
	! grep -qE 'explicit|fallback' "$tmp/out"
	check "$name: make -n prints no proxy" 0 $?
}

proxied "both proxy variables" 'explicit|direct' \
	GO_BUILD_PROXY='explicit|direct' GOPROXY=fallback --
proxied "GO_BUILD_PROXY on the command line" 'explicit|direct' \
	GOPROXY=fallback -- GO_BUILD_PROXY='explicit|direct'
proxied "only GO_BUILD_PROXY" explicit -- GO_BUILD_PROXY=explicit
proxied "only GOPROXY" 'fallback|direct' GOPROXY='fallback|direct' --
proxied "an empty GO_BUILD_PROXY" fallback GOPROXY=fallback -- GO_BUILD_PROXY=
proxied "no proxy variable" '' --

exit $fail
