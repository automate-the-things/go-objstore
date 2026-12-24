#!/bin/sh
# load_gomodauth FILE exports the module credentials of the gomodauth secret,
# the env file `make stage-gomodauth` stages for the devcontainer build.
#
#   usage: . scripts/gomodauth.sh; load_gomodauth /run/secrets/gomodauth
#
# Each line is KEY=value or export KEY=value, with one of the four names below.
# The value is data: it is never parsed as shell, so quotes, spaces and $(...)
# reach the environment as they are. Any other line is an error. The message
# gives the line number and the name, never a value; text that cannot be a
# variable name may be part of a value and is not printed. An absent or empty
# file exports nothing.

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
		*=*) ;;
		*) gomodauth_key= ;;
		esac
		case $gomodauth_key in
		'' | [0-9]* | *[!A-Za-z0-9_]*)
			echo "gomodauth: line $gomodauth_n is not KEY=value" >&2
			;;
		*)
			echo "gomodauth: line $gomodauth_n sets $gomodauth_key, which is not a module credential" >&2
			;;
		esac
		return 1
	done <"$1"
}
