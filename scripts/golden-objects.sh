#!/bin/sh
# Write the golden stored objects again with the code of a release, to show
# where the files in the testdata/golden directories come from.
#
#   usage: scripts/golden-objects.sh <release tag or commit>
#
# The script takes the source of the named version from git into a temporary
# directory, adds the golden tests of this checkout to it and calls their
# writeGoldenObjects functions there. The files are left in a second temporary
# directory, whose name is printed. The script changes nothing in the checkout,
# and no test and no CI job runs it.
#
# Two runs do not give equal files: the local store records the time of the
# write, and the backup repository draws a new key, salt and nonces.
set -eu

if [ $# -ne 1 ] || [ -z "$1" ]; then
	echo "usage: scripts/golden-objects.sh <release tag or commit>" >&2
	exit 2
fi

root=$(git rev-parse --show-toplevel)
if ! commit=$(git -C "$root" rev-parse --verify --quiet --end-of-options "$1^{commit}"); then
	echo "golden-objects: $1 is not a tag or commit in this clone" >&2
	exit 1
fi

src=$(mktemp -d)
trap 'rm -rf "${src:?}"' EXIT
out=$(mktemp -d)

git -C "$root" archive --format=tar --output="${src:?}/source.tar" "$commit"
mkdir "${src:?}/tree"
tar -xf "${src:?}/source.tar" -C "${src:?}/tree"

# write_golden <module dir> <package dir in the module> <test package name>
write_golden() {
	pkg="$1/$2"
	dest="${out:?}/$pkg"
	mkdir -p "${dest:?}"
	cp "$root/$pkg/golden_test.go" "${src:?}/tree/$pkg/golden_test.go"
	cat >"${src:?}/tree/$pkg/golden_write_test.go" <<EOF
package $3

import (
	"os"
	"testing"
)

func TestWriteGoldenObjects(t *testing.T) {
	writeGoldenObjects(t, os.Getenv("GOLDEN_OUT"))
}
EOF
	(cd "${src:?}/tree/$1" && GOLDEN_OUT="$dest" go test -count=1 -run '^TestWriteGoldenObjects$' "./$2") </dev/null
}

write_golden . pkg/common common_test
write_golden . pkg/replication replication
write_golden backup pkg/repo repo

echo "golden-objects: written with $1 ($commit) in $out"
