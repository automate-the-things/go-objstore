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
printf '%s' "GIT_CONFIG_VALUE_0=https://'a' \"b\" ; touch marker & c=\\d " >>"$tmp/secret"
load
check "values are read as data" 0 $?
has "a space" "$tmp/out" 'GOPRIVATE=example.com/one two/*'
has "the export form" "$tmp/out" 'GIT_CONFIG_COUNT=1'
grep -xF -- "$(grep GIT_CONFIG_KEY_0 "$tmp/secret" | cut -d' ' -f2-)" "$tmp/out" >/dev/null
check "a command substitution arrives unchanged" 0 $?
has "quotes" "$tmp/out" "GIT_CONFIG_VALUE_0=https://'a' \"b\" ; touch marker & c=\\d "
[ -z "$(ls -A "$tmp/work")" ]
check "no value is executed" 0 $?

# The one address the Dockerfiles rewrite with the bare key.
prefix=https://github.com/jeremyhahn/

# make stage-gomodauth-secret on the same file. The environment has another key,
# which must never be the one it writes, and the right prefix, which must never
# stand in for the one of the file.
staged=$tmp/stage/go-objstore-gomodauth-$(id -u)/gomodauth.secret
stage_secret() {
	env -i PATH="$PATH" HOME="$tmp" TMPDIR="$tmp/stage" \
		GIT_CONFIG_KEY_0=from-the-environment GIT_CONFIG_VALUE_0="$prefix" \
		make -s --no-print-directory -C "$here/.." MODULE_ENV_FILE="$tmp/secret" \
		stage-gomodauth-secret >"$tmp/out" 2>"$tmp/err"
}

# secret writes a file of the three git variables: the key, the rewritten
# address and the count.
secret() { # value of GIT_CONFIG_KEY_0, of GIT_CONFIG_VALUE_0, of GIT_CONFIG_COUNT
	printf 'GIT_CONFIG_COUNT=%s\nexport GIT_CONFIG_KEY_0=%s\nGIT_CONFIG_VALUE_0=%s\n' \
		"${3-1}" "$1" "${2-$prefix}" >"$tmp/secret"
}

# Both readers of one file give the same value.
same() { # name, value in the file, value both readers give
	secret "$2"
	load
	check "$1 loads" 0 $?
	has "$1" "$tmp/out" "GIT_CONFIG_KEY_0=$3"
	stage_secret
	check "$1 is staged" 0 $?
	printf '%s' "$3" | cmp -s - "$staged"
	check "$1 is staged as it is loaded" 0 $?
	hasnot "$1" "$3"
}

base=url.https://u:s3cret@example.com
same "a value in double quotes" "\"$base/a b.insteadOf\"" "$base/a b.insteadOf"
same "a value in single quotes" "'$base/a b.insteadOf'" "$base/a b.insteadOf"
same "a value with quotes inside" "$base/\"a\"'b'.insteadOf" "$base/\"a\"'b'.insteadOf"
same "code in quotes" "\"$base/\$(touch marker)\\d.insteadOf\"" "$base/\$(touch marker)\\d.insteadOf"
same "a base with a user, a key, a port and a path" "$base:8443/a/b.insteadOf" "$base:8443/a/b.insteadOf"
same "a key in another case" "URL.https://example.com/A.INSTEADOF" "URL.https://example.com/A.INSTEADOF"

# A quote that is not one of a pair stays in the value. GOPRIVATE shows it. No
# key has a quote at its start or end, so both readers refuse it there.
kept() { # name, value in the file, value the reader gives
	printf 'GOPRIVATE=%s\n' "$2" >"$tmp/secret"
	load
	check "$1 loads" 0 $?
	has "$1" "$tmp/out" "GOPRIVATE=$3"
	secret "$2"
	! load
	check "$1 is no key" 0 $?
	! stage_secret
	check "$1 is not staged" 0 $?
	[ ! -s "$staged" ]
	check "$1 stages no credential" 0 $?
}

kept "a value with a quote only at its start" "'$base/.insteadOf" "'$base/.insteadOf"
kept "a value with a quote only at its end" "$base/.insteadOf'" "$base/.insteadOf'"
kept "a value between different quotes" "\"$base/.insteadOf'" "\"$base/.insteadOf'"
kept "a value that is one quote" '"' '"'
kept "a value in two pairs of quotes" "\"'$base/.insteadOf'\"" "'$base/.insteadOf'"

secret "$base/.insteadOf"
stage_secret
check "a valid key is staged" 0 $?
[ "$(stat -c %a "$staged")" = 600 ]
check "the staged secret has mode 0600" 0 $?

echo 'GOPRIVATE=example.com/*' >"$tmp/secret"
load
check "GOPRIVATE alone loads" 0 $?
has "GOPRIVATE alone" "$tmp/out" 'GOPRIVATE=example.com/*'
hasnot "GOPRIVATE alone" GIT_CONFIG
stage_secret
check "a file without a key is staged" 0 $?
[ ! -s "$staged" ]
check "a file without a key stages no key of the environment" 0 $?

# The secret holds the key alone, so a key for another prefix than the one of the
# Dockerfiles is refused.
prefix_form="gomodauth: GIT_CONFIG_VALUE_0 is not $prefix, the prefix the Dockerfiles rewrite"
for other in https://github.com/ https://github.com/jeremyhahn \
	"${prefix}go-enclave" https://user:s3cret@example.com/; do
	secret "$base/.insteadOf"
	stage_secret
	check "a credential is staged before the prefix $other" 0 $?
	secret "$base/.insteadOf" "$other"
	! stage_secret
	check "the prefix $other is refused" 0 $?
	has "the prefix $other" "$tmp/err" "$prefix_form"
	hasnot "the prefix $other" s3cret
	hasnot "the prefix $other" "staged the module credential"
	[ ! -e "$staged" ]
	check "the prefix $other leaves no secret" 0 $?
	[ -s "$tmp/secret" ]
	check "the prefix $other leaves the caller's file" 0 $?
done

# The same check on the file make writes from the environment.
stage_environment() { # value of GIT_CONFIG_VALUE_0
	env -i PATH="$PATH" HOME="$tmp" TMPDIR="$tmp/stage" GIT_CONFIG_COUNT=1 \
		GIT_CONFIG_KEY_0="$base/.insteadOf" GIT_CONFIG_VALUE_0="$1" \
		make -s --no-print-directory -C "$here/.." stage-gomodauth-secret \
		>"$tmp/out" 2>"$tmp/err"
}
stage_environment "$prefix"
check "the right prefix in the environment is staged" 0 $?
printf '%s' "$base/.insteadOf" | cmp -s - "$staged"
check "the right prefix in the environment stages the key" 0 $?
! stage_environment https://github.com/
check "a host-wide prefix in the environment is refused" 0 $?
has "a host-wide prefix in the environment" "$tmp/err" "$prefix_form"
hasnot "a host-wide prefix in the environment" s3cret
[ -z "$(ls -A "${staged%/*}")" ]
check "a host-wide prefix in the environment leaves no staged file" 0 $?

: >"$tmp/secret"
stage_secret
check "no credential is staged" 0 $?
[ -f "$staged" ] && [ ! -s "$staged" ]
check "no credential stages an empty file" 0 $?

# Every Dockerfile that reads the bare key sets that prefix.
grep -rh --include='Dockerfile*' 'export GIT_CONFIG_VALUE_0=' "$here/../Dockerfile" \
	"$here/../api/sdks" "$here/../test/integration" >"$tmp/prefixes"
check "the Dockerfiles that set the prefix were found" 0 $?
! grep -vF "GIT_CONFIG_VALUE_0='$prefix';" "$tmp/prefixes"
check "every Dockerfile sets the prefix $prefix" 0 $?

secret "$base/.insteadOf"
echo s3cret >>"$tmp/secret"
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

# The driver again, with a shell that goes on after the refusal: env then shows
# what a refused file exported.
cat >"$tmp/after" <<'EOF'
. "$1"
load_gomodauth "$2" && exit 1
env
EOF

# A git setting that is not the one allowed form is reported by its variable.
key_form='GIT_CONFIG_KEY_0 is not url.<base>.insteadOf with a <base> that starts with https://[<user>:<key>@]<host>/ and has no control character'
value_form='GIT_CONFIG_VALUE_0 is not an address that starts with https:// and has no control character'
count_form='GIT_CONFIG_COUNT is not 1'
unsafe() { # name, message; the file is in place and holds s3cret
	# The first line is valid, and is not exported either.
	{
		echo 'GOPRIVATE=example.com/s3cret'
		cat "$tmp/secret"
	} >"$tmp/whole"
	mv "$tmp/whole" "$tmp/secret"
	load
	check "$1 is refused" 1 $?
	[ "$(cat "$tmp/err")" = "gomodauth: $2" ]
	check "$1 gives the variable and the form" 0 $?
	hasnot "$1" s3cret
	[ ! -s "$tmp/out" ]
	check "$1 stops the build step" 0 $?
	env -i -C "$tmp/work" PATH=/usr/bin:/bin \
		sh "$tmp/after" "$script" "$tmp/secret" >"$tmp/out" 2>"$tmp/err"
	check "$1 is refused without set -e" 0 $?
	hasnot "$1" s3cret
	! grep -qE '^(GOPRIVATE|GIT_CONFIG_[A-Z0-9_]*)=' "$tmp/out"
	check "$1 exports nothing" 0 $?
	! stage_secret
	check "$1 stops make stage-gomodauth-secret" 0 $?
	hasnot "$1 in make stage-gomodauth-secret" s3cret
	[ ! -s "$staged" ]
	check "$1 stages no credential" 0 $?
}

secret credential.helper '!echo s3cret'
unsafe "credential.helper" "$key_form"
secret core.sshCommand 'echo s3cret'
unsafe "core.sshCommand" "$key_form"
secret 'url.ext::sh -c s3cret.insteadOf'
unsafe "a base that runs a command" "$key_form"
secret url.ext::sh.insteadOf https://s3cret/
unsafe "url.ext::sh.insteadOf" "$key_form"
secret url.http://u:s3cret@example.com/.insteadOf
unsafe "a base without TLS" "$key_form"
secret "$base/.pushInsteadOf"
unsafe "another option of url" "$key_form"
secret "$base/"
unsafe "a key without an option" "$key_form"
secret "$base/"$'\t'".insteadOf"
unsafe "a base with a control character" "$key_form"
# git puts the rest of the address directly behind the base, so a base without a
# slash after its host lets that rest extend the host name.
secret "$base.insteadOf"
unsafe "a base that is a host with a user and a key" "$key_form"
secret url.https://s3cret.example.com.insteadOf
unsafe "a base that is a host only" "$key_form"
secret url.https:///s3cret.insteadOf
unsafe "a base without a host" "$key_form"
secret url.https://u:s3cret@/x.insteadOf
unsafe "a base with a user and a key and no host" "$key_form"
secret url.https://u:s3cret@:443/x.insteadOf
unsafe "a base with a port and no host" "$key_form"
secret 'url.https://u:s3cret@example.com?/x.insteadOf'
unsafe "a base with a query directly after the host" "$key_form"
secret 'url.https://u:s3cret@example.com#/x.insteadOf'
unsafe "a base with a fragment directly after the host" "$key_form"
secret "$base/.insteadOf" ssh://s3cret/
unsafe "a rewritten address that is not https" "$value_form"
secret "$base/.insteadOf" https://s3cret/$'\r'
unsafe "a rewritten address with a control character" "$value_form"
secret "$base/.insteadOf" ''
unsafe "an empty rewritten address" "$value_form"
secret "$base/.insteadOf" https://example.com/ 2
unsafe "a count of 2" "$count_form"
secret "$base/.insteadOf" https://example.com/ ''
unsafe "an empty count" "$count_form"
printf 'GIT_CONFIG_COUNT=1\nGIT_CONFIG_KEY_0=%s\n' "$base/.insteadOf" >"$tmp/secret"
unsafe "a key without a value" "$value_form"
printf 'GIT_CONFIG_COUNT=1\nGIT_CONFIG_VALUE_0=https://s3cret/\n' >"$tmp/secret"
unsafe "a value without a key" "$key_form"
printf 'GIT_CONFIG_KEY_0=%s\nGIT_CONFIG_VALUE_0=https://s3cret/\n' "$base/.insteadOf" >"$tmp/secret"
unsafe "a key and a value without a count" "$count_form"
echo 'GIT_CONFIG_COUNT=1' >"$tmp/secret"
unsafe "a count alone" "$key_form"

# A shell drops a NUL byte when it reads text into a variable, so each of these
# files, without that byte, is a valid one. Both shells that load the script
# refuse them, and so does make stage-gomodauth-secret.
nul() { # name; the file is in place and holds s3cret
	unsafe "$1" "the file $tmp/secret has a NUL byte or a SUB control character"
	env -i -C "$tmp/work" PATH=/usr/bin:/bin \
		bash "$tmp/after" "$script" "$tmp/secret" >"$tmp/out" 2>"$tmp/err"
	check "$1 is refused in bash" 0 $?
	hasnot "$1 in bash" s3cret
	! grep -qE '^(GOPRIVATE|GIT_CONFIG_[A-Z0-9_]*)=' "$tmp/out"
	check "$1 exports nothing in bash" 0 $?
}
git_lines() { # format of the key line, which can have a NUL byte as \0
	# shellcheck disable=SC2059 # the format is a constant of this test
	{
		echo 'GIT_CONFIG_COUNT=1'
		printf "$1\\n"
		echo "GIT_CONFIG_VALUE_0=$prefix"
	} >"$tmp/secret"
}
git_lines 'GIT_CONFIG_KEY_0=url.https://u:s3cret@example.com\0.test/.insteadOf'
nul "a NUL byte in the host"
git_lines 'GIT_CONFIG_KEY_0=url.https://u:s3cret\0s3cret@example.com/.insteadOf'
nul "a NUL byte in the key"
git_lines 'GIT_CONFIG\0_KEY_0=url.https://u:s3cret@example.com/.insteadOf'
nul "a NUL byte in a variable name"
printf 'GOPRIVATE=example.com/s3cret\0/*\n' >"$tmp/secret"
nul "a NUL byte in GOPRIVATE"
secret "$base/.insteadOf"
printf '\0' >>"$tmp/secret"
nul "a NUL byte as the last byte"
printf 'GOPRIVATE=example.com/s3cret\0' >"$tmp/secret"
nul "a NUL byte at the end of a line without a newline"
printf 'GOPRIVATE=example.com/s3cret\032\n' >"$tmp/secret"
nul "a SUB control character"
printf '\0' >"$tmp/secret"
load
check "a file that is one NUL byte is refused" 1 $?

# A file that has content but cannot be read is refused, also on the left of &&,
# where set -e has no effect: that is how make stage-gomodauth-secret calls it.
unreadable() { # name; the file is in place
	load
	check "$1 is refused" 1 $?
	[ "$(cat "$tmp/err")" = "gomodauth: cannot read the file $tmp/secret" ]
	check "$1 gives the reason" 0 $?
	[ ! -s "$tmp/out" ]
	check "$1 stops the build step" 0 $?
	env -i -C "$tmp/work" PATH=/usr/bin:/bin \
		sh "$tmp/after" "$script" "$tmp/secret" >"$tmp/out" 2>"$tmp/err"
	check "$1 is refused without set -e" 0 $?
	! stage_secret
	check "$1 stops make stage-gomodauth-secret" 0 $?
	hasnot "$1 in make stage-gomodauth-secret" s3cret
	hasnot "$1 in make stage-gomodauth-secret" staged
	[ ! -s "$staged" ]
	check "$1 stages no credential" 0 $?
}

secret "$base/.insteadOf"
if [ "$(id -u)" = 0 ]; then
	echo "skip: a file with mode 000 (root can read it)"
else
	# A credential is staged already, so an empty one shows that it is replaced.
	stage_secret
	chmod 000 "$tmp/secret"
	unreadable "a file with mode 000"
fi
# Nobody can read a directory as a file, root included.
rm -f "$tmp/secret"
mkdir "$tmp/secret"
echo s3cret >"$tmp/secret/file"
unreadable "a directory"
rm -r "$tmp/secret"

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
