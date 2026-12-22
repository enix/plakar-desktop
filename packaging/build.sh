#!/bin/sh
# Builds the release files in dist/: static binaries, deb and rpm packages, checksums.
# Usage: packaging/build.sh v1.2.3
set -eu
cd "$(dirname "$0")/.."

VERSION=${1:?usage: packaging/build.sh v1.2.3}
export VERSION
NFPM=github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2

rm -rf dist
mkdir -p dist

# The licenses of the modules linked in the binary require their text to be distributed.
modules=$(GOOS=linux go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/plakar-desktop | sort -u)
[ -n "$modules" ]
{
	echo "plakar-desktop includes the following software."
	{
		printf 'Go %s\n' "$(go env GOROOT)"
		echo "$modules"
	} | while read -r module dir; do
		found=
		for f in "$dir"/LICENSE* "$dir"/COPYING* "$dir"/NOTICE*; do
			[ -f "$f" ] || continue
			found=1
			printf '\n==== %s: %s ====\n\n' "$module" "$(basename "$f")"
			cat "$f"
		done
		[ -n "$found" ] || { echo "no license found for $module" >&2; exit 1; }
	done
} > dist/THIRD-PARTY-LICENSES.txt

GOBIN="$PWD/dist/build" go install "$NFPM"

for arch in amd64 arm64; do
	CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath \
		-ldflags "-s -w -X main.version=$VERSION" -o "dist/build/$arch/plakar-desktop" ./cmd/plakar-desktop
	for format in deb rpm; do
		# GOARCH is for nfpm.yaml only: nfpm itself runs on this machine.
		GOARCH=$arch dist/build/nfpm package --config packaging/nfpm.yaml --packager "$format" --target dist/
	done
	cp "dist/build/$arch/plakar-desktop" "dist/plakar-desktop-linux-$arch"
done

rm -r dist/build
cd dist
# GitHub renames release files with a "~" (pre-releases), which would break the checksums.
for f in *~*; do
	[ -e "$f" ] || continue
	mv "$f" "$(echo "$f" | tr "~" "-")"
done
sha256sum -- * > SHA256SUMS
