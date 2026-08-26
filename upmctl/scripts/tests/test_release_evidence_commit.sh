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
printf '%s\n' release-note >"$fixture/upmctl/docs/releases/upmctl-v0.1.3.md"
printf '%s\n' historical >"$fixture/upmctl/doc/test-run-historical.md"
cat >"$fixture/upmctl/doc/release-test-catalog.yaml" <<'YAML'
---
apiVersion: upmctl.test/v1
kind: ReleaseTestCatalog
metadata:
  name: upmctl-release-gate
policy:
  passRequires: [localEvidence, matchingScopeRealEvidence]
environment:
  host: runtime-host
latestRun:
  verdict: NOT_RELEASE_READY
  realEvidence:
    releaseBinding:
      testRun: upmctl/doc/test-run-historical.md
latestAttempt:
  verdict: NOT_RELEASE_READY
historicalAttempts: []
localVerification:
  fixture: VERIFIED_LOCAL
groups:
  - id: G4
    name: vm-lifecycle
    cases:
      - id: G4-001
        story: start
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G4-002
        story: stop
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G4-003
        story: restart
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
  - id: G5
    name: cluster-lifecycle
    cases:
      - id: G5-001
        story: deploy
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G5-002
        story: destroy
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G5-003
        story: cluster lifecycle
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G5-004
        story: lifecycle
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
  - id: G6
    name: node-scale
    cases:
      - id: G6-001
        story: add
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G6-002
        story: remove
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
      - id: G6-004
        story: crash continuation
        destructive: true
        humanTTY: true
        requiresApproval: true
        approvalEvidenceMode: test-auto
        status: PENDING_AUTHORIZED_E2E
        evidenceRef: upmctl/doc/test-run-historical.md
  - id: G7
    name: delivery
    cases:
      - id: G7-001
        story: immutable read-only evidence contract
        destructive: false
        status: VERIFIED_READ_ONLY
YAML
git -C "$fixture" add .
git -C "$fixture" commit -qm R
runtime_commit=$(git -C "$fixture" rev-parse HEAD)

test_run=upmctl/doc/test-run-192.168.20.91-20260825-v0.1.3.md
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" "$test_run" <<'RUBY'
path = ARGV.fetch(0)
test_run = ARGV.fetch(1)
catalog = YAML.safe_load(File.binread(path), aliases: false)
catalog["environment"] = {"host" => "evidence-host"}
catalog["latestRun"] = {
  "verdict" => "PASS",
  "realEvidence" => {"releaseBinding" => {"testRun" => test_run}},
}
catalog["latestAttempt"] = {"verdict" => "PASS"}
catalog.fetch("groups").each do |group|
  group.fetch("cases").each do |test_case|
    next unless %w[G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004].include?(test_case["id"])
    test_case["approvalEvidenceMode"] = "human-local-tty"
    test_case["status"] = "VERIFIED_REAL_E2E"
    test_case["evidenceRef"] = test_run
  end
end
File.binwrite(path, YAML.dump(catalog))
RUBY
printf '%s\n' evidence >"$fixture/$test_run"
git -C "$fixture" add .
git -C "$fixture" commit -qm E
evidence_commit=$(git -C "$fixture" rev-parse HEAD)

"$gate" \
	--repository "$fixture" \
	--source-commit "$runtime_commit" \
	--evidence-commit "$evidence_commit" \
	--version 0.1.3 \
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

common_args="--repository $fixture --version 0.1.3 --catalog upmctl/doc/release-test-catalog.yaml"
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
printf '%s\n' changed >"$fixture/upmctl/docs/releases/upmctl-v0.1.3.md"
git -C "$fixture" add upmctl/docs/releases/upmctl-v0.1.3.md
git -C "$fixture" commit -qm release-note-drift
release_note_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected release-note-drift "non-evidence path changed between R and E: upmctl/docs/releases/upmctl-v0.1.3.md" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$release_note_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
printf '%s\n' unrelated >"$fixture/upmctl/doc/unrelated.md"
git -C "$fixture" add upmctl/doc/unrelated.md
git -C "$fixture" commit -qm unrelated-doc
unrelated_doc_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected unrelated-doc "non-evidence path changed between R and E: upmctl/doc/unrelated.md" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$unrelated_doc_commit"

git -C "$fixture" checkout -q "$evidence_commit"
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
catalog = YAML.safe_load(File.binread(path), aliases: false)
test_case = catalog.fetch("groups").flat_map { |group| group.fetch("cases") }.find { |entry| entry["id"] == "G5-001" }
test_case["destructive"] = false
File.binwrite(path, YAML.dump(catalog))
RUBY
git -C "$fixture" add upmctl/doc/release-test-catalog.yaml
git -C "$fixture" commit -qm contract-downgrade
contract_downgrade_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected contract-downgrade "immutable release catalog contract changed between R and E" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$contract_downgrade_commit"

git -C "$fixture" checkout -q "$evidence_commit"
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
catalog = YAML.safe_load(File.binread(path), aliases: false)
catalog.fetch("policy").fetch("passRequires") << "weakenedPolicy"
File.binwrite(path, YAML.dump(catalog))
RUBY
git -C "$fixture" add upmctl/doc/release-test-catalog.yaml
git -C "$fixture" commit -qm policy-drift
policy_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected policy-drift "immutable release catalog contract changed between R and E" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$policy_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
catalog = YAML.safe_load(File.binread(path), aliases: false)
test_case = catalog.fetch("groups").flat_map { |group| group.fetch("cases") }.find { |entry| entry["id"] == "G7-001" }
test_case["status"] = "VERIFIED_LOCAL"
File.binwrite(path, YAML.dump(catalog))
RUBY
git -C "$fixture" add upmctl/doc/release-test-catalog.yaml
git -C "$fixture" commit -qm unrelated-case-drift
unrelated_case_drift_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected unrelated-case-drift "immutable release catalog contract changed between R and E" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$unrelated_case_drift_commit"

git -C "$fixture" checkout -q "$evidence_commit"
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
catalog = YAML.safe_load(File.binread(path), aliases: false)
group = catalog.fetch("groups").find { |entry| entry["id"] == "G6" }
group["cases"].reject! { |entry| entry["id"] == "G6-004" }
File.binwrite(path, YAML.dump(catalog))
RUBY
git -C "$fixture" add upmctl/doc/release-test-catalog.yaml
git -C "$fixture" commit -qm missing-corrective-case
missing_case_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected missing-corrective-case "immutable release catalog contract changed between R and E" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$missing_case_commit"

git -C "$fixture" checkout -q "$evidence_commit"
ruby - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
contents = File.binread(path)
needle = "policy:\n"
abort "policy key not found" unless contents.sub!(needle, "policy: {}\npolicy:\n")
File.binwrite(path, contents)
RUBY
git -C "$fixture" add upmctl/doc/release-test-catalog.yaml
git -C "$fixture" commit -qm duplicate-catalog-key
duplicate_key_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected duplicate-catalog-key "duplicate YAML key" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$duplicate_key_commit"

# Endpoint-only comparison must not hide an intermediate runtime edit that is
# reverted while the final tree is made byte-equivalent to a valid E.
git -C "$fixture" checkout -q "$runtime_commit"
printf '%s\n' transient-runtime-edit >"$fixture/upmctl/Makefile"
git -C "$fixture" add upmctl/Makefile
git -C "$fixture" commit -qm transient-runtime-edit
git -C "$fixture" show "$runtime_commit:upmctl/Makefile" >"$fixture/upmctl/Makefile"
git -C "$fixture" show "$evidence_commit:upmctl/doc/release-test-catalog.yaml" >"$fixture/upmctl/doc/release-test-catalog.yaml"
git -C "$fixture" show "$evidence_commit:$test_run" >"$fixture/$test_run"
git -C "$fixture" add upmctl/Makefile upmctl/doc
git -C "$fixture" commit -qm multi-commit-evidence-endpoint
multi_commit_evidence=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected multi-commit-evidence "evidence commit must be the single direct child of runtime commit" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$multi_commit_evidence"

git -C "$fixture" checkout -q "$runtime_commit"
ruby -ryaml - "$fixture/upmctl/doc/release-test-catalog.yaml" <<'RUBY'
path = ARGV.fetch(0)
catalog = YAML.safe_load(File.binread(path), aliases: false)
test_run = "upmctl/doc/test-run-historical.md"
catalog["environment"] = {"host" => "evidence-host"}
catalog["latestRun"] = {"verdict" => "PASS", "realEvidence" => {"releaseBinding" => {"testRun" => test_run}}}
catalog["latestAttempt"] = {"verdict" => "PASS"}
catalog.fetch("groups").each do |group|
  group.fetch("cases").each do |test_case|
    next unless %w[G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004].include?(test_case["id"])
    test_case["approvalEvidenceMode"] = "human-local-tty"
    test_case["status"] = "VERIFIED_REAL_E2E"
    test_case["evidenceRef"] = test_run
  end
end
File.binwrite(path, YAML.dump(catalog))
RUBY
printf '%s\n' overwritten >"$fixture/upmctl/doc/test-run-historical.md"
git -C "$fixture" add upmctl/doc
git -C "$fixture" commit -qm overwrite-historical-test-run
overwrite_historical_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected overwrite-historical-test-run "releaseBinding.testRun must be newly added at E" \
	$common_args --source-commit "$runtime_commit" --evidence-commit "$overwrite_historical_commit"

git -C "$fixture" checkout -q "$runtime_commit"
printf '%s\n' sibling >"$fixture/upmctl/Makefile"
git -C "$fixture" add upmctl/Makefile
git -C "$fixture" commit -qm sibling
sibling_commit=$(git -C "$fixture" rev-parse HEAD)
# shellcheck disable=SC2086
assert_rejected non-ancestor "runtime commit is not an ancestor of evidence commit" \
	$common_args --source-commit "$evidence_commit" --evidence-commit "$sibling_commit"

echo "release evidence commit gate tests passed"
