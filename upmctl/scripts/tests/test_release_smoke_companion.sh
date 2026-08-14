#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-release-smoke-companion-test.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM

version=0.1.2
commit=0123456789abcdef0123456789abcdef01234567
build_date=2026-08-14T00:00:00Z
epoch=1786665600
package="kubespray-upm-bootstrap_${version}_linux_amd64"
dist="$temp/dist"

make -C "$project_dir" release-artifacts \
	VERSION="$version" GIT_COMMIT="$commit" BUILD_DATE="$build_date" \
	SOURCE_DATE_EPOCH="$epoch" DIST_DIR="$dist" >/dev/null
"$project_dir/scripts/write-checksums.sh" "$dist" "$dist/SHA256SUMS"
"$project_dir/scripts/release-smoke.sh" "$dist" "$version" "$commit" "$build_date" >/dev/null

mkdir "$temp/extract"
tar -xzf "$dist/$package.tar.gz" -C "$temp/extract"
rm "$temp/extract/$package/Vagrantfile"
(
	cd "$project_dir"
	go run ./scripts/package-release.go \
		-source "$temp/extract/$package" -output "$dist/$package.tar.gz" -epoch "$epoch"
)
"$project_dir/scripts/write-checksums.sh" "$dist" "$dist/SHA256SUMS"

if "$project_dir/scripts/release-smoke.sh" "$dist" "$version" "$commit" "$build_date" >/dev/null 2>&1; then
	echo "release smoke accepted a bootstrap companion with a missing Vagrantfile" >&2
	exit 1
fi

echo "release smoke companion negative test passed"
