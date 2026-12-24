#!/usr/bin/env bash
# Tests for gomodauth.sh: the secret's values are data, never shell code. No
# network and no Docker are needed. Run: scripts/gomodauth_test.sh
set -u

here=$(cd "$(dirname "$0")" && pwd)
script=$here/gomodauth.sh
dockerfiles=$here/../build/docker
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/work"
fail=0

# The reader as the Dockerfile runs it; env shows what a child process gets.
cat >"$tmp/driver" <<'EOF'
set -eu
. "$1"
load_gomodauth "$2"
env
EOF

load() {
	env -i -C "$tmp/work" PATH=/usr/bin:/bin \
		sh "$tmp/driver" "$script" "$tmp/secret" >"$tmp/out" 2>"$tmp/err"
}

check() { # name, expected rc, actual rc
	if [ "$2" != "$3" ]; then
		echo "FAIL: $1 (want rc=$2, got rc=$3)"
		fail=1
	else
		echo "ok: $1"
	fi
}

has() { # name, file, line the file must contain
	if ! grep -qxF -- "$3" "$2"; then
		echo "FAIL: $1: no line: $3"
		fail=1
	fi
}

hasnot() { # name, text neither output may contain
	if grep -qF -- "$2" "$tmp/out" "$tmp/err"; then
		echo "FAIL: $1 printed: $2"
		fail=1
	fi
}

# Both line forms, a value with "=", a space, quotes, a backslash and code. The
# last line has no newline.
cat >"$tmp/secret" <<'EOF'
GOPRIVATE=example.com/one two/*

export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0=url.https://u:$(touch marker)`touch marker`@example.com/.insteadOf
EOF
printf '%s' "GIT_CONFIG_VALUE_0='a' \"b\" ; touch marker & c=\\d " >>"$tmp/secret"
load
check "values are read as data" 0 $?
has "a space" "$tmp/out" 'GOPRIVATE=example.com/one two/*'
has "the export form" "$tmp/out" 'GIT_CONFIG_COUNT=1'
grep -xF -- "$(grep GIT_CONFIG_KEY_0 "$tmp/secret" | cut -d' ' -f2-)" "$tmp/out" >/dev/null
check "a command substitution arrives unchanged" 0 $?
has "quotes" "$tmp/out" "GIT_CONFIG_VALUE_0='a' \"b\" ; touch marker & c=\\d "
[ -z "$(ls -A "$tmp/work")" ]
check "no value is executed" 0 $?

# make stage-gomodauth-secret on the same file, with another key in the
# environment that must never be the one it writes.
staged=$tmp/stage/go-objstore-gomodauth-$(id -u)/gomodauth.secret
stage_secret() {
	env -i PATH="$PATH" HOME="$tmp" TMPDIR="$tmp/stage" GIT_CONFIG_KEY_0=from-the-environment \
		make -s --no-print-directory -C "$here/.." MODULE_ENV_FILE="$tmp/secret" \
		stage-gomodauth-secret >"$tmp/out" 2>"$tmp/err"
}

# Both readers of one file give the same value.
same() { # name, value in the file, value both readers give
	printf 'GIT_CONFIG_COUNT=1\nexport GIT_CONFIG_KEY_0=%s\n' "$2" >"$tmp/secret"
	load
	check "$1 loads" 0 $?
	has "$1" "$tmp/out" "GIT_CONFIG_KEY_0=$3"
	stage_secret
	check "$1 is staged" 0 $?
	printf '%s' "$3" | cmp -s - "$staged"
	check "$1 is staged as it is loaded" 0 $?
	hasnot "$1" "$3"
}

same "a value in double quotes" '"url.a b"' 'url.a b'
same "a value in single quotes" "'url.a b'" 'url.a b'
same "a value with quotes inside" "url.\"a\"'b'.c" "url.\"a\"'b'.c"
same "a value with a quote only at its start" "'url.a" "'url.a"
same "a value with a quote only at its end" "url.a'" "url.a'"
same "a value between different quotes" "\"url.a'" "\"url.a'"
same "a value that is one quote" '"' '"'
same "a value in two pairs of quotes" "\"'url.a'\"" "'url.a'"
same "code in quotes" "\"url.\$(touch marker)\\d\"" "url.\$(touch marker)\\d"
[ "$(stat -c %a "$staged")" = 600 ]
check "the staged secret has mode 0600" 0 $?

echo 'GIT_CONFIG_COUNT=1' >"$tmp/secret"
stage_secret
check "a file without a key is staged" 0 $?
[ ! -s "$staged" ]
check "a file without a key stages no key of the environment" 0 $?

printf 'GIT_CONFIG_KEY_0=url.a\ns3cret\n' >"$tmp/secret"
! stage_secret
check "a wrong line stops make stage-gomodauth-secret" 0 $?
hasnot "a wrong line in make stage-gomodauth-secret" s3cret
[ ! -s "$staged" ]
check "a wrong line stages no credential" 0 $?

# A refused line is reported by its number and the expected form only.
refused() { # name, number of the refused line, text of it no output may contain
	load
	check "$1 is refused" 1 $?
	[ "$(cat "$tmp/err")" = "gomodauth: line $2 is not [export ]NAME=value with NAME one of GOPRIVATE, GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0" ]
	check "$1 gives the line number and the form" 0 $?
	hasnot "$1" "$3"
	[ ! -s "$tmp/out" ]
	check "$1 stops the build step" 0 $?
}

echo 'PATH=/s3cret' >"$tmp/secret"
refused "another name" 1 s3cret
hasnot "another name" PATH

printf 'GIT_CONFIG_COUNT=1\ns3cret\n' >"$tmp/secret"
refused "a line that is not KEY=value" 2 s3cret

echo 'https://u:s3cret@example.com/?a=b' >"$tmp/secret"
refused "a line that starts with no variable name" 1 s3cret

# The text before the padding of a base64 credential can be a variable name.
for credential in czNjcmV0czNjcmV0MQ== czNjcmV0czNjcmV0MTI=; do
	echo "$credential" >"$tmp/secret"
	refused "a bare credential ($credential)" 1 czNj
	printf 'GOPRIVATE=a\nexport %s' "$credential" >"$tmp/secret"
	refused "an exported credential ($credential)" 2 czNj
done

: >"$tmp/secret"
load
check "an empty secret exports nothing" 0 $?
rm "$tmp/secret"
load
check "an absent secret exports nothing" 0 $?
hasnot "an absent secret" GIT_CONFIG

# No Dockerfile hands the secret to the shell as code.
if grep -rnE '(^|[;&|[:space:]])(\.|source|eval)[[:space:]][^;&|]*/run/secrets/' "$dockerfiles"; then
	echo "FAIL: a Dockerfile sources a secret"
	fail=1
else
	echo "ok: no Dockerfile sources a secret"
fi

# The toolchain image tag is a hash of TOOLCHAIN_INPUTS, so every script the
# tools, base and toolchain stages read is one of them.
inputs=" $(make -s --no-print-directory -C "$here/.." \
	--eval "print-toolchain-inputs: ; @echo \$(TOOLCHAIN_INPUTS)" print-toolchain-inputs) "
stage='' line='' n=0
while IFS= read -r part; do
	# Join the continued lines of one instruction; comments are not part of it.
	[[ $part =~ ^[[:space:]]*# ]] && continue
	line+=${part%\\}
	[[ $part == *\\ ]] && continue
	read -ra words <<<"$line"
	case ${words[0]-} in
	FROM) stage=${words[${#words[@]} - 1]} ;;
	esac
	case $stage in
	tools | base | toolchain) ;;
	*)
		line=''
		continue
		;;
	esac
	sources=()
	case ${words[0]-} in
	COPY)
		# Every word but the flags and the destination; --from reads no checkout.
		[[ $line == *--from=* ]] || for w in "${words[@]:1:${#words[@]}-2}"; do
			[[ $w == --* ]] || sources+=("$w")
		done
		;;
	RUN)
		for w in "${words[@]}"; do
			[[ $w == --mount=* && $w != *from=* && $w =~ (source|src)=([^,]+) ]] &&
				sources+=("${BASH_REMATCH[2]}")
		done
		;;
	esac
	line=''
	for src in "${sources[@]}"; do
		[[ $src == scripts || $src == scripts/* ]] || continue
		while IFS= read -r f; do
			n=$((n + 1))
			[[ $inputs == *" $f "* ]]
			check "$f is in TOOLCHAIN_INPUTS" 0 $?
		done < <(cd "$here/.." && find "${src%/}" -type f)
	done
done <"$dockerfiles/devcontainer/Dockerfile"
[ "$n" -gt 0 ]
check "the devcontainer Dockerfile's script inputs were found" 0 $?

exit $fail
