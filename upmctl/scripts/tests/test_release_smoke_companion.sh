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

for target in darwin_arm64 linux_amd64 linux_arm64; do
	archive="$dist/upmctl_${version}_${target}.tar.gz"
	archive_members="$temp/${target}-members"
	tar -tzf "$archive" >"$archive_members"
	if grep -E '(^|/)docs/upmctl/release-gate(/|$)' "$archive_members" >/dev/null; then
		echo "platform archive contains repository-only release evidence: $archive" >&2
		exit 1
	fi
	if grep -E '(^|/)release-test-catalog\.yaml$' "$archive_members" >/dev/null; then
		echo "platform archive contains release-test-catalog.yaml: $archive" >&2
		exit 1
	fi
	if grep -E '(^|/)test-run-[^/]*\.md$' "$archive_members" >/dev/null; then
		echo "platform archive contains historical test-run evidence: $archive" >&2
		exit 1
	fi
	grep -E '(^|/)docs/upmctl/user-guide\.md$' "$archive_members" >/dev/null || {
		echo "platform archive is missing the user guide: $archive" >&2
		exit 1
	}
done

platform_package="upmctl_${version}_darwin_arm64"
platform_archive="$dist/$platform_package.tar.gz"
clean_platform_archive="$temp/$platform_package.tar.gz"
cp "$platform_archive" "$clean_platform_archive"

assert_smoke_rejects_platform_evidence() {
	relative_path=$1
	expected_error=$2
	platform_extract="$temp/platform-extract"
	rm -rf "$platform_extract"
	mkdir "$platform_extract"
	tar -xzf "$clean_platform_archive" -C "$platform_extract"
	mkdir -p "$(dirname "$platform_extract/$platform_package/$relative_path")"
	printf '%s\n' 'repository-only release evidence fixture' >"$platform_extract/$platform_package/$relative_path"
	(
		cd "$project_dir"
		go run ./scripts/package-release.go \
			-source "$platform_extract/$platform_package" -output "$platform_archive" -epoch "$epoch"
	)
	"$project_dir/scripts/write-checksums.sh" "$dist" "$dist/SHA256SUMS"
	if "$project_dir/scripts/release-smoke.sh" \
		"$dist" "$version" "$commit" "$build_date" \
		>"$temp/platform-evidence.stdout" 2>"$temp/platform-evidence.stderr"; then
		echo "release smoke accepted repository-only evidence: $relative_path" >&2
		exit 1
	fi
	grep -F "$expected_error" "$temp/platform-evidence.stderr" >/dev/null || {
		echo "release smoke did not report prohibited evidence: $relative_path" >&2
		exit 1
	}
	cp "$clean_platform_archive" "$platform_archive"
	"$project_dir/scripts/write-checksums.sh" "$dist" "$dist/SHA256SUMS"
}

assert_smoke_rejects_platform_evidence \
	"docs/upmctl/release-test-catalog.yaml" \
	"release-test-catalog.yaml is packaged"
assert_smoke_rejects_platform_evidence \
	"docs/upmctl/test-run-old.md" \
	"historical test-run evidence is packaged"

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
