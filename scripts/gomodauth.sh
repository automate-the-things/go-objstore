#!/bin/sh
# load_gomodauth FILE exports the module credentials of the gomodauth secret,
# the env file `make stage-gomodauth` stages. It is the one reader of that file:
# the devcontainer build calls it, and so does `make stage-gomodauth-secret`.
#
#   usage: . scripts/gomodauth.sh; load_gomodauth /run/secrets/gomodauth
#
# Each line is KEY=value or export KEY=value, with one of the four names below.
# One pair of equal quotes, single or double, around the whole value is removed.
# The rest is data: it is never parsed as shell, so any other quote, a backslash,
# a space and $(...) reach the environment as they are. A line of another form is
# an error. The message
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
			gomodauth_value=${gomodauth_line#*=}
			case $gomodauth_value in
			\"*\" | \'*\')
				gomodauth_value=${gomodauth_value#?}
				gomodauth_value=${gomodauth_value%?}
				;;
			esac
			export "$gomodauth_key=$gomodauth_value"
			continue
			;;
		esac
		echo "gomodauth: line $gomodauth_n is not [export ]NAME=value with NAME one of" \
			"GOPRIVATE, GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0" >&2
		return 1
	done <"$1"
}
