#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-amd64-baseline-test.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM

# A release must not inherit a runner-specific GOAMD64 value. The archive name
# promises generic linux/amd64 compatibility, so the embedded build setting is
# required to remain at the Go v1 baseline even when the caller exports v2.
GOAMD64=v2 "$project_dir/scripts/build-release.sh" \
	linux amd64 0.1.2-test 0123456789abcdef0123456789abcdef01234567 \
	2026-08-21T16:17:56Z 1787329076 "$temp/dist"

mkdir -p "$temp/extracted"
tar -xzf "$temp/dist/upmctl_0.1.2-test_linux_amd64.tar.gz" -C "$temp/extracted"
binary="$temp/extracted/upmctl_0.1.2-test_linux_amd64/upmctl"

go version -m "$binary" | awk '$1 == "build" && $2 == "GOAMD64=v1" { found = 1 } END { exit !found }' || {
	echo 'linux/amd64 release inherited GOAMD64 instead of enforcing v1' >&2
	go version -m "$binary" >&2
	exit 1
}

echo 'linux/amd64 release baseline is GOAMD64=v1'
