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
# a space and $(...) reach the environment as they are.
#
# Some git options run a command, so the file can set one option only: the
# rewrite of an https address to another https address. The three GIT_CONFIG names
# come together or not at all:
#   GIT_CONFIG_COUNT    1
#   GIT_CONFIG_KEY_0    url.<base>.insteadOf, <base> starts with https://<host>/
#   GIT_CONFIG_VALUE_0  the address that is rewritten, starts with https://
# A user and a key can stand before the host, as <user>:<key>@. The slash after
# the host is necessary: git puts the rest of the address directly behind <base>,
# so without the slash the rest becomes a part of the host name and the credential
# can go to another host.
# Neither address has a control character. GOPRIVATE can stand alone.
#
# A shell variable cannot hold a NUL byte: the shell drops it without an error,
# and the checks then see another host or key than the one in the file. So a file
# with a NUL byte is refused, and also one with the control character SUB (octal
# 032), which stands for the NUL byte while the text is checked.
#
# The whole file is read and checked before the first export, so a refused file
# exports nothing. The message gives the line number or the variable, and the
# expected form, never a part of the line: also the text before a "=" can be a
# credential, one in base64 for example. A file that cannot be read is refused.
# An absent or empty file exports nothing.

load_gomodauth() {
	[ -s "$1" ] || return 0
	unset gomodauth_private gomodauth_count gomodauth_name gomodauth_address
	# A loop that reads the file itself ends in the same way at a read error and at
	# the end of the file. set -e does not help: it is off on the left of a &&.
	# The file is read only once, so the checked bytes are the bytes that are used.
	if ! gomodauth_text=$({ tr '\000' '\032' <"$1"; } 2>/dev/null); then
		echo "gomodauth: cannot read the file $1" >&2
		return 1
	fi
	gomodauth_nul=$(printf '\032')
	case $gomodauth_text in
	*"$gomodauth_nul"*)
		echo "gomodauth: the file $1 has a NUL byte or a SUB control character" >&2
		return 1
		;;
	esac
	gomodauth_newline='
'
	gomodauth_n=0
	while [ -n "$gomodauth_text" ]; do
		gomodauth_line=${gomodauth_text%%"$gomodauth_newline"*}
		gomodauth_text=${gomodauth_text#"$gomodauth_line"}
		gomodauth_text=${gomodauth_text#"$gomodauth_newline"}
		gomodauth_n=$((gomodauth_n + 1))
		[ -n "$gomodauth_line" ] || continue
		gomodauth_line=${gomodauth_line#export }
		gomodauth_value=${gomodauth_line#*=}
		case $gomodauth_value in
		\"*\" | \'*\')
			gomodauth_value=${gomodauth_value#?}
			gomodauth_value=${gomodauth_value%?}
			;;
		esac
		case $gomodauth_line in
		GOPRIVATE=*) gomodauth_private=$gomodauth_value ;;
		GIT_CONFIG_COUNT=*) gomodauth_count=$gomodauth_value ;;
		GIT_CONFIG_KEY_0=*) gomodauth_name=$gomodauth_value ;;
		GIT_CONFIG_VALUE_0=*) gomodauth_address=$gomodauth_value ;;
		*)
			echo "gomodauth: line $gomodauth_n is not [export ]NAME=value with NAME one of" \
				"GOPRIVATE, GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0" >&2
			return 1
			;;
		esac
	done

	if [ -n "${gomodauth_count+set}${gomodauth_name+set}${gomodauth_address+set}" ]; then
		if [ "${gomodauth_count-}" != 1 ]; then
			echo "gomodauth: GIT_CONFIG_COUNT is not 1" >&2
			return 1
		fi
		# git ignores the case of the first and the last part of a key.
		case ${gomodauth_name-} in
		*[[:cntrl:]]*) gomodauth_name='' ;;
		[uU][rR][lL].https://*/*.[iI][nN][sS][tT][eE][aA][dD][oO][fF])
			# The authority ends at the first slash, and also at a ? or a #. The host
			# is the text after its last @; a port alone is no host.
			gomodauth_host=${gomodauth_name#????https://}
			gomodauth_host=${gomodauth_host%%/*}
			case $gomodauth_host in
			*[?#]*) gomodauth_name='' ;;
			esac
			case ${gomodauth_host##*@} in
			'' | :*) gomodauth_name='' ;;
			esac
			;;
		*) gomodauth_name='' ;;
		esac
		if [ -z "$gomodauth_name" ]; then
			echo "gomodauth: GIT_CONFIG_KEY_0 is not url.<base>.insteadOf with a <base>" \
				"that starts with https://[<user>:<key>@]<host>/ and has no control character" >&2
			return 1
		fi
		case ${gomodauth_address-} in
		*[[:cntrl:]]*) gomodauth_address='' ;;
		https://*) ;;
		*) gomodauth_address='' ;;
		esac
		if [ -z "$gomodauth_address" ]; then
			echo "gomodauth: GIT_CONFIG_VALUE_0 is not an address" \
				"that starts with https:// and has no control character" >&2
			return 1
		fi
		export GIT_CONFIG_COUNT=1
		export GIT_CONFIG_KEY_0="$gomodauth_name"
		export GIT_CONFIG_VALUE_0="$gomodauth_address"
	fi
	[ -z "${gomodauth_private+set}" ] || export GOPRIVATE="$gomodauth_private"
}

# check_gomodauth_prefix fails when a key is loaded and the address it rewrites
# is not the one the Dockerfiles use. The bare-key secret holds the key alone, and
# each Dockerfile that reads it sets GIT_CONFIG_VALUE_0 itself. With a key made for
# another address, git would send the credential with a wrong repository path. The
# message gives neither the key nor the address: both can hold a credential.
check_gomodauth_prefix() {
	[ -n "${GIT_CONFIG_KEY_0:-}" ] || return 0
	[ "${GIT_CONFIG_VALUE_0:-}" != https://github.com/jeremyhahn/ ] || return 0
	echo "gomodauth: GIT_CONFIG_VALUE_0 is not https://github.com/jeremyhahn/," \
		"the prefix the Dockerfiles rewrite" >&2
	return 1
}
