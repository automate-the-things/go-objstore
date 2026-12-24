#!/bin/sh
# load_gomodauth FILE exports the module credentials of the gomodauth secret,
# the env file `make stage-gomodauth` stages for the devcontainer build.
#
#   usage: . scripts/gomodauth.sh; load_gomodauth /run/secrets/gomodauth
#
# Each line is KEY=value or export KEY=value, with one of the four names below.
# The value is data: it is never parsed as shell, so quotes, spaces and $(...)
# reach the environment as they are. Any other line is an error. The message
# gives the line number and the expected form, never a part of the line: also the
# text before a "=" can be a credential, one in base64 for example. An absent or
# empty file exports nothing.

load_gomodauth() {
	[ -s "$1" ] || return 0
	gomodauth_n=0
	while IFS= read -r gomodauth_line || [ -n "$gomodauth_line" ]; do
		gomodauth_n=$((gomodauth_n + 1))
		[ -n "$gomodauth_line" ] || continue
		gomodauth_line=${gomodauth_line#export }
		gomodauth_key=${gomodauth_line%%=*}
		case $gomodauth_line in
		GOPRIVATE=* | GIT_CONFIG_COUNT=* | GIT_CONFIG_KEY_0=* | GIT_CONFIG_VALUE_0=*)
			export "$gomodauth_key=${gomodauth_line#*=}"
			continue
			;;
		esac
		echo "gomodauth: line $gomodauth_n is not [export ]NAME=value with NAME one of" \
			"GOPRIVATE, GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0" >&2
		return 1
	done <"$1"
}
