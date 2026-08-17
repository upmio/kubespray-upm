#!/bin/sh
# Verify the non-recursive R (runtime) -> E (evidence) release boundary.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
repository=$(CDPATH='' cd -P "$project_dir/.." && pwd)
catalog=upmctl/doc/release-test-catalog.yaml
source_commit=
evidence_commit=
version=

while [ "$#" -gt 0 ]; do
	case "$1" in
	--repository) [ "$#" -ge 2 ] || { echo "--repository requires a path" >&2; exit 2; }; repository=$2; shift 2 ;;
	--catalog) [ "$#" -ge 2 ] || { echo "--catalog requires a path" >&2; exit 2; }; catalog=$2; shift 2 ;;
	--source-commit) [ "$#" -ge 2 ] || { echo "--source-commit requires a commit" >&2; exit 2; }; source_commit=$2; shift 2 ;;
	--evidence-commit) [ "$#" -ge 2 ] || { echo "--evidence-commit requires a commit" >&2; exit 2; }; evidence_commit=$2; shift 2 ;;
	--version) [ "$#" -ge 2 ] || { echo "--version requires a value" >&2; exit 2; }; version=$2; shift 2 ;;
	-h|--help)
		printf '%s\n' 'Usage: verify-release-evidence-commit.sh [--repository PATH] [--catalog PATH] --source-commit R --evidence-commit E --version VERSION'
		exit 0
		;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done

repository=$(CDPATH='' cd -P "$repository" && pwd)
case "$catalog" in
	upmctl/doc/release-test-catalog.yaml) ;;
	*) echo "catalog must be upmctl/doc/release-test-catalog.yaml" >&2; exit 2 ;;
esac
case "$version" in
	''|*[!0-9A-Za-z.-]*) echo "invalid release version: $version" >&2; exit 2 ;;
esac
printf '%s\n' "$source_commit" | grep -Eq '^[0-9a-f]{40}$' || {
	echo "source commit must be 40 lowercase hex" >&2
	exit 2
}
printf '%s\n' "$evidence_commit" | grep -Eq '^[0-9a-f]{40}$' || {
	echo "evidence commit must be 40 lowercase hex" >&2
	exit 2
}

git -C "$repository" cat-file -e "${source_commit}^{commit}"
git -C "$repository" cat-file -e "${evidence_commit}^{commit}"
[ "$source_commit" != "$evidence_commit" ] || {
	echo "runtime and evidence commits must differ" >&2
	exit 1
}
git -C "$repository" merge-base --is-ancestor "$source_commit" "$evidence_commit" || {
	echo "runtime commit is not an ancestor of evidence commit" >&2
	exit 1
}

test_run=$(git -C "$repository" show "$evidence_commit:$catalog" | ruby -ryaml -e '
  catalog = YAML.safe_load($stdin.read)
  value = catalog.dig("latestRun", "realEvidence", "releaseBinding", "testRun")
  abort "releaseBinding.testRun is missing" unless value.is_a?(String)
  print value
')
printf '%s\n' "$test_run" | grep -Eq '^upmctl/doc/test-run-[0-9A-Za-z._-]+\.md$' || {
	echo "releaseBinding.testRun is not a canonical test-run path: $test_run" >&2
	exit 1
}
case "${test_run#upmctl/doc/}" in
	*/*|*..*) echo "releaseBinding.testRun is not a safe direct child of upmctl/doc: $test_run" >&2; exit 1 ;;
esac

release_note="upmctl/docs/releases/upmctl-v${version}.md"
for required_path in "$catalog" "$test_run"; do
	git -C "$repository" cat-file -e "$evidence_commit:$required_path" || {
		echo "required evidence path is missing at E: $required_path" >&2
		exit 1
	}
done
git -C "$repository" cat-file -e "$source_commit:$release_note" || {
	echo "release note is missing at R: $release_note" >&2
	exit 1
}

changed_paths=$(mktemp "${TMPDIR:-/tmp}/upmctl-release-evidence-paths.XXXXXX")
trap 'rm -f "$changed_paths"' EXIT HUP INT TERM
git -C "$repository" diff --name-only --diff-filter=ACDMRTUXB "$source_commit..$evidence_commit" -- >"$changed_paths"
[ -s "$changed_paths" ] || {
	echo "evidence commit range does not contain evidence changes" >&2
	exit 1
}
while IFS= read -r path; do
	case "$path" in
		"$catalog"|"$test_run") ;;
		*) echo "non-evidence path changed between R and E: $path" >&2; exit 1 ;;
	esac
done <"$changed_paths"

echo "release evidence commit valid: R=$source_commit E=$evidence_commit"
