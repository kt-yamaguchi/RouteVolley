#!/bin/sh
# Builds release/routevolley-<version>-linux-amd64.tar.gz and its SHA-256 sum.
# Usage: deploy/build-release.sh <version without "v">   (or `make release`)
set -eu
cd "$(dirname "$0")/.."
ver=${1:?usage: deploy/build-release.sh VERSION}

# A release is built from the tagged commit, with nothing changed on top.
# ALLOW_UNTAGGED=1 is for trying the script before tagging.
if [ "${ALLOW_UNTAGGED:-}" != 1 ]; then
	tag=$(git describe --tags --exact-match 2>/dev/null || true)
	if [ "$tag" != "v$ver" ] || [ -n "$(git status --porcelain)" ]; then
		echo "not a clean checkout of tag v$ver (tag here: ${tag:-none})" >&2
		exit 1
	fi
fi

name=routevolley-$ver-linux-amd64
rm -rf release
mkdir -p "release/$name/bin" "release/$name/deploy"
for c in routevolley probe-bench; do
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$ver" \
		-o "release/$name/bin/$c" "./cmd/$c"
done
cp README.md README.ja.md CHANGELOG.md LICENSE web/dist/THIRD_PARTY_LICENSES.txt "release/$name/"
cp -R docs "release/$name/"
cp deploy/install.sh "release/$name/"
cp deploy/config.example.yaml deploy/routevolley.service "release/$name/deploy/"
cd release
# files owned by root, without macOS metadata (GNU tar and bsdtar differ)
if tar --version | grep -q GNU; then
	tar --owner=root:0 --group=root:0 -czf "$name.tar.gz" "$name"
else
	COPYFILE_DISABLE=1 tar --no-xattrs --uid 0 --gid 0 --uname root --gname root -czf "$name.tar.gz" "$name"
fi
if command -v sha256sum >/dev/null; then sha256sum "$name.tar.gz"; else shasum -a 256 "$name.tar.gz"; fi >SHA256SUMS
rm -rf "$name"
cat SHA256SUMS
