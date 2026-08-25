#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-build-metadata-test.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM

repo="$temp/repo"
mkdir -p "$repo/upmctl/scripts" "$repo/vagrant_setup_scripts"
cp "$project_dir/scripts/build-metadata.sh" "$repo/upmctl/scripts/build-metadata.sh"
cp "$project_dir/RELEASE_VERSION" "$repo/upmctl/RELEASE_VERSION"
printf 'test license\n' >"$repo/LICENSE"
printf 'bootstrap source\n' >"$repo/vagrant_setup_scripts/libvirt_kubespray_setup.sh"

git -C "$repo" init -q
git -C "$repo" add LICENSE upmctl vagrant_setup_scripts
git -C "$repo" \
	-c user.name='upmctl release test' \
	-c user.email='upmctl-release-test@example.invalid' \
	commit -q -m 'release fixture'

head=$(git -C "$repo" rev-parse HEAD)
core_version=$("$repo/upmctl/scripts/build-metadata.sh" release-version)
[ "$core_version" = "0.1.3" ] || {
	echo "release version seam = $core_version, want 0.1.3" >&2
	exit 1
}
development_version=$("$repo/upmctl/scripts/build-metadata.sh" version)
[ "$development_version" = "0.1.3-dev" ] || {
	echo "development version = $development_version, want 0.1.3-dev" >&2
	exit 1
}

git -C "$repo" tag upmctl-v0.1.3
release_version=$("$repo/upmctl/scripts/build-metadata.sh" version)
[ "$release_version" = "0.1.3" ] || {
	echo "tagged version = $release_version, want 0.1.3" >&2
	exit 1
}

git -C "$repo" tag -d upmctl-v0.1.3 >/dev/null
git -C "$repo" tag upmctl-v0.1.2
if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
	echo "version metadata accepted an exact tag that disagrees with RELEASE_VERSION" >&2
	exit 1
fi
git -C "$repo" tag -d upmctl-v0.1.2 >/dev/null

git -C "$repo" tag upmctl-v0.1.3
git -C "$repo" tag upmctl-v9.9.9
if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
	echo "version metadata accepted multiple exact upmctl version tags" >&2
	exit 1
fi
git -C "$repo" tag -d upmctl-v0.1.3 upmctl-v9.9.9 >/dev/null

clean_commit=$("$repo/upmctl/scripts/build-metadata.sh" commit)
[ "$clean_commit" = "$head" ] || {
	echo "clean source commit = $clean_commit, want $head" >&2
	exit 1
}

printf 'dirty bootstrap source\n' >>"$repo/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
dirty_commit=$("$repo/upmctl/scripts/build-metadata.sh" commit)
[ "$dirty_commit" = "$head-dirty" ] || {
	echo "dirty bootstrap source commit = $dirty_commit, want $head-dirty" >&2
	exit 1
}

for invalid_version in 0.1 0.1.3-dev v0.1.3 0.1.3.4 00.1.3 0.01.3 0.1.03; do
	printf '%s\n' "$invalid_version" >"$repo/upmctl/RELEASE_VERSION"
	if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
		echo "version metadata accepted invalid RELEASE_VERSION $invalid_version" >&2
		exit 1
	fi
done

printf '0.1.3' >"$repo/upmctl/RELEASE_VERSION"
if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
	echo "version metadata accepted RELEASE_VERSION without a trailing newline" >&2
	exit 1
fi

printf '0.1.3\n\n' >"$repo/upmctl/RELEASE_VERSION"
if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
	echo "version metadata accepted a multi-line RELEASE_VERSION" >&2
	exit 1
fi

rm -f "$repo/upmctl/RELEASE_VERSION"
ln -s /dev/null "$repo/upmctl/RELEASE_VERSION"
if "$repo/upmctl/scripts/build-metadata.sh" version >/dev/null 2>&1; then
	echo "version metadata accepted a symlink RELEASE_VERSION" >&2
	exit 1
fi

echo "build metadata dirty-source test passed"
