#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)

tagged_files=$(cd "$project_dir" && go list -tags upmctl_test -f '{{range .GoFiles}}{{println .}}{{end}}' ./internal/noderecovery)
normal_files=$(cd "$project_dir" && go list -f '{{range .GoFiles}}{{println .}}{{end}}' ./internal/noderecovery)

printf '%s\n' "$tagged_files" | grep -Fx 'publication_fault_upmctl.go' >/dev/null || {
	echo 'tagged upmctl_test candidate does not compile the publication fault injector' >&2
	exit 1
}
if printf '%s\n' "$normal_files" | grep -Fx 'publication_fault_upmctl.go' >/dev/null; then
	echo 'normal release build unexpectedly compiles the publication fault injector' >&2
	exit 1
fi

echo 'test candidate source partition valid'
