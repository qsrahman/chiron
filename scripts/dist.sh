#!/bin/sh
# Builds the release archives of chiron: dist.sh VERSION SOURCE OUT
#
# VERSION is the tag, such as v0.15.0, and SOURCE a checkout of it. OUT, which must be empty or new, gets an archive for
# each system, checksums.txt and notes.md (the version's section of the changelog). The release workflow runs this, and
# it can be run by hand for a tag that has no release.
set -eu

[ $# -eq 3 ] || { echo "usage: $0 VERSION SOURCE OUT" >&2; exit 2; }
version=$1 source=$2
mkdir -p "$3"
out=$(cd "$3" && pwd)
cd "$source"

awk -v heading="## [${version#v}]" 'index($0, "## [") == 1 { on = index($0, heading) == 1; next } on' CHANGELOG.md >"$out/notes.md"
grep -q . "$out/notes.md" || { echo "CHANGELOG.md has no section for $version" >&2; exit 1; }

# The systems CI tests. The shell tool needs one of them.
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
	os=${target%/*} arch=${target#*/}
	name=chiron_${version}_${os}_${arch}
	mkdir "$out/$name"
	CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/$name/chiron" ./cmd/chiron
	cp LICENSE README.md CHANGELOG.md "$out/$name/"
	# COPYFILE_DISABLE keeps macOS tar from adding files of its own.
	COPYFILE_DISABLE=1 tar -C "$out" -czf "$out/$name.tar.gz" "$name"
	rm -r "$out/$name"
done
cd "$out"
shasum -a 256 ./*.tar.gz | sed 's|\./||' >checksums.txt
