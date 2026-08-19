#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
gate=$project_dir/scripts/tests/verify-release-evidence-commit.sh
fixture=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-release-evidence.XXXXXX")
trap 'rm -rf "$fixture"' EXIT HUP INT TERM

git -C "$fixture" init -q
git -C "$fixture" config user.name test
git -C "$fixture" config user.email test@example.invalid
mkdir -p "$fixture/upmctl/doc" "$fixture/upmctl/docs/releases" "$fixture/upmctl/docs"
printf '%s\n' runtime >"$fixture/upmctl/Makefile"
printf '%s\n' delivery >"$fixture/upmctl/docs/user-guide.md"
printf '%s\n' release-note >"$fixture/upmctl/docs/releases/upmctl-v0.1.2.md"
printf '%s\n' 'latestRun: {}' >"$fixture/upmctl/doc/release-test-catalog.yaml"
git -C "$fixture" add .
git -C "$fixture" commit -qm R
runtime_commit=$(git -C "$fixture" rev-parse HEAD)

cat >"$fixture/upmctl/doc/release-test-catalog.yaml" <<'YAML'
latestRun:
  realEvidence:
    releaseBinding:
      testRun: upmctl/doc/test-run-192.168.20.91-20260815-v0.1.2.md
YAML
printf '%s\n' evidence >"$fixture/upmctl/doc/test-run-192.168.20.91-20260815-v0.1.2.md"
git -C "$fixture" add .
git -C "$fixture" commit -qm E
evidence_commit=$(git -C "$fixture" rev-parse HEAD)

"$gate" \
	--repository "$fixture" \
	--source-commit "$runtime_commit" \
	--evidence-commit "$evidence_commit" \
	--version 0.1.2 \
	--catalog upmctl/doc/release-test-catalog.yaml

assert_rejected() {
	name=$1
	want=$2
	shift 2
	set +e
	output=$("$gate" "$@" 2>&1)
	status=$?
	set -e
	[ "$status" -ne 0 ] || {
		echo "release evidence gate accepted $name" >&2
		exit 1
	}
	case "$output" in
		*"$want"*) ;;
		*) echo "release evidence gate reported the wrong error for $name: $output" >&2; exit 1 ;;
	esac
}

common_args="--repository $fixture --version 0.1.2 --catalog upmctl/doc/release-test-catalog.yaml"
# shellcheck disable=SC2086
assert_rejected identical-commits "runtime and evidence commits must differ" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$runtime_commit"

git -C "$fixture" checkout -q "$evidence_commit"
printf '%s\n' changed >"$fixture/upmctl/Makefile"
git -C "$fixture" add upmctl/Makefile
git -C "$fixture" commit -qm runtime-drift
runtime_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected runtime-drift "non-evidence path changed between R and E: upmctl/Makefile" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$runtime_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
printf '%s\n' changed >"$fixture/upmctl/docs/user-guide.md"
git -C "$fixture" add upmctl/docs/user-guide.md
git -C "$fixture" commit -qm delivery-document-drift
delivery_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected delivery-document-drift "non-evidence path changed between R and E: upmctl/docs/user-guide.md" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$delivery_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
printf '%s\n' changed >"$fixture/upmctl/docs/releases/upmctl-v0.1.2.md"
git -C "$fixture" add upmctl/docs/releases/upmctl-v0.1.2.md
git -C "$fixture" commit -qm release-note-drift
release_note_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected release-note-drift "non-evidence path changed between R and E: upmctl/docs/releases/upmctl-v0.1.2.md" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$release_note_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
printf '%s\n' unrelated >"$fixture/upmctl/doc/unrelated.md"
git -C "$fixture" add upmctl/doc/unrelated.md
git -C "$fixture" commit -qm unrelated-doc
unrelated_doc_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected unrelated-doc "non-evidence path changed between R and E: upmctl/doc/unrelated.md" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$unrelated_doc_commit"

git -C "$fixture" checkout -q "$runtime_commit"
printf '%s\n' sibling >"$fixture/upmctl/Makefile"
git -C "$fixture" add upmctl/Makefile
git -C "$fixture" commit -qm sibling
sibling_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected non-ancestor "runtime commit is not an ancestor of evidence commit" \
	$common_args --source-commit "$evidence_commit" --evidence-commit "$sibling_commit"

echo "release evidence commit gate tests passed"
