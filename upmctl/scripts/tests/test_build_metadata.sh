#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-build-metadata-test.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM

repo="$temp/repo"
mkdir -p "$repo/upmctl/scripts" "$repo/vagrant_setup_scripts"
cp "$project_dir/scripts/build-metadata.sh" "$repo/upmctl/scripts/build-metadata.sh"
printf 'test license\n' >"$repo/LICENSE"
printf 'bootstrap source\n' >"$repo/vagrant_setup_scripts/libvirt_kubespray_setup.sh"

git -C "$repo" init -q
git -C "$repo" add LICENSE upmctl vagrant_setup_scripts
git -C "$repo" \
	-c user.name='upmctl release test' \
	-c user.email='upmctl-release-test@example.invalid' \
	commit -q -m 'release fixture'

head=$(git -C "$repo" rev-parse HEAD)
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

echo "build metadata dirty-source test passed"
