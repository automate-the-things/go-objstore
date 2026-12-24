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

# A refused line names the key and shows no value.
echo 'PATH=/s3cret' >"$tmp/secret"
load
check "another name is refused" 1 $?
has "another name" "$tmp/err" "gomodauth: line 1 sets PATH, which is not a module credential"
hasnot "another name" s3cret

printf 'GIT_CONFIG_COUNT=1\ns3cret\n' >"$tmp/secret"
load
check "a line that is not KEY=value is refused" 1 $?
has "a line that is not KEY=value" "$tmp/err" "gomodauth: line 2 is not KEY=value"
hasnot "a line that is not KEY=value" s3cret

echo 'https://u:s3cret@example.com/?a=b' >"$tmp/secret"
load
check "a line that starts with no variable name is refused" 1 $?
hasnot "a line that starts with no variable name" s3cret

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

exit $fail
