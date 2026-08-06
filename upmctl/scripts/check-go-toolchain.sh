#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/.." && pwd)
version_file="$project_dir/.go-version"

if [ ! -f "$version_file" ]; then
	printf '%s\n' "missing pinned Go version file: $version_file" >&2
	exit 2
fi

expected=$(sed -n '1p' "$version_file")
case "$expected" in
	''|*[!0-9.]*)
		printf '%s\n' "invalid pinned Go version: $expected" >&2
		exit 2
		;;
esac

actual=$(GOTOOLCHAIN=local go env GOVERSION 2>/dev/null || true)
actual_version=${actual%% *}
if [ "$actual_version" != "go$expected" ]; then
	printf '%s\n' "Go toolchain mismatch: expected go$expected, found ${actual:-unavailable}" >&2
	printf '%s\n' "install/select the pinned toolchain before building release artifacts" >&2
	exit 1
fi

printf 'Go toolchain: %s\n' "$actual"
