#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
binary=${UPMCTL_BIN:-"$project_dir/bin/upmctl"}

case "$binary" in
/*) ;;
*) binary=$(CDPATH= cd -P "$(dirname "$binary")" && pwd)/$(basename "$binary") ;;
esac

test -x "$binary"
outside=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-audit-outside.XXXXXX")
trap 'rm -rf "$outside"' EXIT HUP INT TERM

(
	cd "$outside"
	UPMCTL_BIN="$binary" "$script_dir/audit-cli-contract.sh"
)
