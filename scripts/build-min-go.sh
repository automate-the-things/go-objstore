#!/bin/sh
# Build every module with the oldest Go release this repository supports: the
# version on the go line of the root go.mod. A normal build runs the newer
# release on the toolchain line, so it does not show that the minimum works.
#
#   usage: scripts/build-min-go.sh [nested module dir...]   (make build-min-go)
#
# Run it in the root module's directory. GO_BUILD_TAGS are the root module's
# build tags. GOTOOLCHAIN=go<version> makes go run exactly that release: the
# installed go if it is that release, else the one go downloads. go refuses a
# module that needs a newer one. CI runs it in the min-go stage of
# build/docker/devcontainer/Dockerfile (make docker-build-min-go).
set -eu

want=$(awk '$1 == "go" { print $2; exit }' go.mod)
if [ -z "$want" ]; then
	echo "build-min-go: go.mod has no go line" >&2
	exit 1
fi

export GOTOOLCHAIN="go$want"
if ! version=$(go version); then
	echo "build-min-go: go$want is not available; the min-go stage takes it from GO_MIN_IMAGE in build/docker/devcontainer/Dockerfile" >&2
	exit 1
fi
echo "$version"
case $version in
"go version go$want "*) ;;
*)
	echo "build-min-go: go.mod names go $want, but this is $version" >&2
	exit 1
	;;
esac

echo "build-min-go: ."
go build -tags "${GO_BUILD_TAGS:-}" ./...
for m in "$@"; do
	echo "build-min-go: $m"
	(cd "$m" && go build ./...)
done
