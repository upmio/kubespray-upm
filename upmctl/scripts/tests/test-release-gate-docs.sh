#!/bin/sh
# Validate the canonical release-gate catalog under upmctl/doc.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
doc_dir=$project_dir/doc
user_guide=$project_dir/docs/user-guide.md
cli_contract=$project_dir/specs/v1/cli-contract.md
release_version=$project_dir/RELEASE_VERSION
v012_release_note=$project_dir/docs/releases/upmctl-v0.1.2.md
v013_release_note=$project_dir/docs/releases/upmctl-v0.1.3.md
corrective_adr=$project_dir/specs/v1/adr/0008-v013-corrective-release-and-candidate-binding.md
human_tty_runbook=$project_dir/docs/release-human-tty-e2e-runbook.md
go_version_file=$project_dir/.go-version
go_module=$project_dir/go.mod
versions_spec=$project_dir/specs/v1/versions.yaml
requirements_spec=$project_dir/specs/v1/requirements.md
acceptance_spec=$project_dir/specs/v1/acceptance.md
traceability_spec=$project_dir/specs/v1/traceability.yaml

required='README.md functional-classification.md release-test-catalog.yaml source-map.md test-run-template.md'
for file in $required; do
	[ -f "$doc_dir/$file" ] || {
		echo "release-gate document is missing: doc/$file" >&2
		exit 1
	}
done

[ -f "$user_guide" ] || {
	echo "delivery document is missing: docs/user-guide.md" >&2
	exit 1
}

[ -f "$cli_contract" ] || {
	echo "canonical contract is missing: specs/v1/cli-contract.md" >&2
	exit 1
}

for file in "$release_version" "$v012_release_note" "$v013_release_note" "$corrective_adr" "$human_tty_runbook" \
	"$go_version_file" "$go_module" "$versions_spec"; do
	[ -f "$file" ] || {
		echo "corrective-release governance document is missing: $file" >&2
		exit 1
	}
done

for file in "$requirements_spec" "$acceptance_spec" "$traceability_spec"; do
	[ -f "$file" ] || {
		echo "release toolchain governance document is missing: $file" >&2
		exit 1
	}
done

[ "$(tr -d '\n' < "$release_version")" = 0.1.3 ] || {
	echo "RELEASE_VERSION must allocate v0.1.3 to the corrective release" >&2
	exit 1
}

command -v ruby >/dev/null 2>&1 || {
	echo "ruby is required to validate release documents" >&2
	exit 2
}

ruby - "$go_version_file" "$go_module" "$versions_spec" "$v013_release_note" <<'RUBY'
go_version_path, go_module_path, versions_spec_path, release_note_path = ARGV

go_version_bytes = File.binread(go_version_path)
abort ".go-version must contain exactly one numeric patch version and a trailing newline" unless
  go_version_bytes.match?(/\A\d+\.\d+\.\d+\n\z/)
go_version = go_version_bytes.strip

module_versions = File.read(go_module_path).scan(/^toolchain go(\d+\.\d+\.\d+)$/).flatten
abort "go.mod must contain exactly one numeric toolchain directive" unless module_versions.length == 1

spec_versions = File.read(versions_spec_path)
  .scan(/^  release_toolchain: "(\d+\.\d+\.\d+)"$/).flatten
abort "versions.yaml must contain exactly one quoted release_toolchain" unless spec_versions.length == 1

pins = [go_version, module_versions.fetch(0), spec_versions.fetch(0)]
abort "release toolchain pins disagree: #{pins.join(', ')}" unless pins.uniq == [go_version]

release_note = File.read(release_note_path)
abort "v0.1.3 release note is missing the pinned toolchain upgrade" unless
  release_note.include?("精确的 `#{go_version}`") && release_note.include?("`.go-version`")

puts "release toolchain pins validated: go#{go_version}"
RUBY

grep -F '| UPMCTL-REL-005 | MUST |' "$requirements_spec" >/dev/null || {
	echo "release toolchain requirement UPMCTL-REL-005 is missing" >&2
	exit 1
}
grep -F '| AC-REL-005 |' "$acceptance_spec" >/dev/null || {
	echo "release toolchain acceptance AC-REL-005 is missing" >&2
	exit 1
}
grep -F '  UPMCTL-REL-005:' "$traceability_spec" >/dev/null || {
	echo "release toolchain traceability UPMCTL-REL-005 is missing" >&2
	exit 1
}

grep -F '已发布但不具备当前发布资格' "$v012_release_note" >/dev/null || {
	echo "v0.1.2 release note is missing the qualification withdrawal advisory" >&2
	exit 1
}
grep -F '统一顺延到 v0.1.4' "$v013_release_note" >/dev/null || {
	echo "v0.1.3 release note does not defer onboarding features to v0.1.4" >&2
	exit 1
}
grep -F 'release-evidence-candidate -> deploy-release-evidence-candidate' "$corrective_adr" >/dev/null || {
	echo "corrective release ADR does not define the dedicated evidence chain" >&2
	exit 1
}
for case_id in G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004; do
	grep -F "$case_id" "$human_tty_runbook" >/dev/null || {
		echo "human-TTY runbook does not cover $case_id" >&2
		exit 1
	}
done
for fragment in \
	'--slurpfile g4001 "$REDACTED_DIR/G4-001-vm.start.json"' \
	'--slurpfile g4002 "$REDACTED_DIR/G4-002-vm.stop.json"' \
	'--slurpfile g4003 "$REDACTED_DIR/G4-003-vm.restart.json"' \
	'"G4-001": [one($g4001)]' \
	'"G4-002": [one($g4002)]' \
	'"G4-003": [one($g4003)]' \
	'kind: "shared-execution-alias"' \
	'sourceCaseId: "G5-004"'; do
	grep -F -- "$fragment" "$human_tty_runbook" >/dev/null || {
		echo "human-TTY runbook evidence assembly drifted: $fragment" >&2
		exit 1
	}
done

for marker in releaseCandidateId releaseCandidateVersion releaseCandidateSourceCommit \
	releaseCandidateChecksumsSha256 upmctlTestLinuxAmd64Version \
	upmctlTestLinuxAmd64Sha256 upmctlTestLinuxAmd64Commit; do
	grep -F "$marker:" "$doc_dir/test-run-template.md" >/dev/null || {
		echo "release test-run template is missing candidate marker $marker" >&2
		exit 1
	}
done
ruby - "$doc_dir/test-run-template.md" <<'RUBY'
require "json"

text = File.read(ARGV.fetch(0))
start_marker = "<!-- upmctl-release-case-evidence:v1:start -->"
end_marker = "<!-- upmctl-release-case-evidence:v1:end -->"
abort "release test-run template must contain one evidence start marker" unless text.scan(start_marker).length == 1
abort "release test-run template must contain one evidence end marker" unless text.scan(end_marker).length == 1
abort "release evidence markers must occupy standalone lines" unless
  text.scan(/^#{Regexp.escape(start_marker)}[ \t]*$/).length == 1 &&
    text.scan(/^#{Regexp.escape(end_marker)}[ \t]*$/).length == 1

start_index = text.index(start_marker)
end_index = text.index(end_marker)
abort "release evidence markers are out of order" unless start_index && end_index && start_index < end_index
source = text[(start_index + start_marker.length)...end_index].strip
abort "release evidence template must contain raw JSON without a Markdown fence" if source.include?("```")
evidence = JSON.parse(source)
abort "release evidence root fields drifted" unless evidence.keys.sort == %w[apiVersion candidateId cases coverage].sort
abort "release evidence apiVersion drifted" unless evidence["apiVersion"] == "upmctl.release/evidence/v1alpha1"

expected_vectors = {
  "G4-001" => ["vm.start"],
  "G4-002" => ["vm.stop"],
  "G4-003" => ["vm.restart"],
  "G5-001" => ["cluster.deploy"],
  "G5-002" => ["cluster.destroy"],
  "G5-004" => ["cluster.stop", "cluster.start", "cluster.restart"],
  "G6-001" => ["node.add"],
  "G6-002" => ["node.remove"],
  "G6-004" => %w[PREPARED ACTIVE_MIXED ACTIVE_ALL_AFTER COMMITTED_ACTIVE COMMITTED],
}
cases = evidence.fetch("cases")
abort "release evidence case coverage drifted" unless cases.keys.sort == expected_vectors.keys.sort
expected_coverage = {
  "G5-003" => {
    "kind" => "shared-execution-alias",
    "sourceCaseId" => "G5-004",
    "vectors" => ["cluster.stop", "cluster.start", "cluster.restart"],
  },
}
abort "release evidence shared coverage drifted" unless evidence.fetch("coverage") == expected_coverage
base_fields = %w[
  vector planId planDigest approvalId approvalDigest approvalSource
  approvalAuthMethod humanPresenceMethod preflightStatus applyDecision
  executionAvailable preflightEvidenceSha256 applyExitCode claimId claimDigest
  operationId operationDigest operationStatus operationPhase journalIntegrity
  journalHeadDigest postconditionKind verifyStatus reportComplete
  evidenceManifestSha256 evidenceTrust reviewer verifiedAt
]
g6_fields = %w[
  faultExitCode mutationReceiptSetBeforeSha256 mutationReceiptSetAfterSha256
  mutationReceiptCount
]
postconditions = {
  "vm.stop" => ["STOPPED", "BLOCKED", false],
  "cluster.destroy" => ["DESTROYED", "BLOCKED", false],
  "cluster.stop" => ["STOPPED", "BLOCKED", false],
}
expected_vectors.each do |case_id, vector_names|
  vectors = cases.fetch(case_id)
  abort "release evidence #{case_id} vector order drifted" unless vectors.map { |entry| entry["vector"] } == vector_names
  vectors.each do |entry|
    expected_fields = case_id == "G6-004" ? base_fields + g6_fields : base_fields
    abort "release evidence #{case_id}/#{entry['vector']} fields drifted" unless entry.keys.sort == expected_fields.sort
    abort "release evidence Approval source drifted" unless entry["approvalSource"] == "human-cli"
    abort "release evidence Approval auth drifted" unless entry["approvalAuthMethod"] == "interactive-tty"
    abort "release evidence human-presence method drifted" unless entry["humanPresenceMethod"] == "typed-challenge"
    abort "release evidence trust boundary drifted" unless entry["evidenceTrust"] == "HUMAN_REVIEWED_PRIVATE_EVIDENCE"
    expected_postcondition = postconditions.fetch(entry.fetch("vector"), ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true])
    actual_postcondition = entry.values_at("postconditionKind", "verifyStatus", "reportComplete")
    abort "release evidence #{case_id}/#{entry['vector']} postcondition drifted" unless actual_postcondition == expected_postcondition
    next unless case_id == "G6-004"

    abort "release evidence G6-004 fault exit drifted" unless entry["faultExitCode"] == 86
    abort "release evidence G6-004 mutation receipt count drifted" unless entry["mutationReceiptCount"] == 3
  end
end
abort "legacy per-case CandidateId markers remain in the template" if text.match?(/^G[56]-[0-9]{3}CandidateId:/)

puts "release case evidence template validated"
RUBY

ruby - "$cli_contract" "$user_guide" <<'RUBY'
require "json"

text = File.read(ARGV.fetch(0))
guide = File.read(ARGV.fetch(1))
marker = "`apply`机器可读成功结果固定为"
tail = text.split(marker, 2)[1]
abort "canonical contract is missing the ApplyResult example" unless tail
block = tail.match(/```json\s*(\{.*?\})\s*```/m)
abort "canonical ApplyResult example is not a JSON code block" unless block
example = JSON.parse(block[1])
inspection = example.fetch("operation")
operation = inspection.fetch("operation")
abort "canonical ApplyResult example retains a flattened Operation ID" if inspection.key?("operationId")
abort "canonical ApplyResult example retains a flattened Plan ID" if inspection.key?("planId")
abort "canonical ApplyResult example has a flattened Operation ID" unless operation["operationId"] == "operation-..."
abort "canonical ApplyResult example has a flattened Plan ID" if operation.key?("planId")
abort "canonical ApplyResult example is missing planBinding.planId" unless operation.dig("planBinding", "planId") == "plan-..."
expected_statuses = %w[CREATED RUNNING SUCCEEDED FAILED PARTIAL INTERRUPTED BLOCKED CANCELLED]
abort "canonical ApplyResult example has an incomplete status enum" unless inspection.fetch("status").split("|") == expected_statuses

expected_guard = <<~'SH'.strip
  OPERATION_ID=$(jq -er '.data.operation.operation.operationId | select(test("^operation-[0-9a-f]{64}$"))' /tmp/upmctl-apply.json) &&
  upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json > /tmp/upmctl-operation.json &&
  cat /tmp/upmctl-operation.json &&
  jq -e '.data.operation.status == "SUCCEEDED"' /tmp/upmctl-apply.json &&
  jq -e --arg operation_id "$OPERATION_ID" '
    .data.operation.operationId == $operation_id and
    .data.status == "SUCCEEDED" and
    .data.phase == "TERMINAL" and
    .data.journal.integrity == "VALID"
  ' /tmp/upmctl-operation.json
SH
abort "user guide must preserve the complete fail-closed ApplyResult guard" unless guide.include?(expected_guard)

puts "canonical ApplyResult example validated"
RUBY

operation_id_query='.data.operation.operation.operationId | select(test("^operation-[0-9a-f]{64}$"))'
success_query='.data.operation.status == "SUCCEEDED"'
if grep -F ".data.operation.operationId' /tmp/upmctl-apply.json" "$user_guide" >/dev/null; then
	echo "delivery documents contain the invalid flattened ApplyResult Operation ID path" >&2
	exit 1
fi

grep -F 'Operation ID从`operation.operation.operationId`读取' "$cli_contract" >/dev/null || {
	echo "canonical contract must document the nested ApplyResult Operation ID" >&2
	exit 1
}

grep -F 'Plan ID从`operation.operation.planBinding.planId`读取' "$cli_contract" >/dev/null || {
	echo "canonical contract must document the nested ApplyResult Plan binding" >&2
	exit 1
}

grep -F '业务结果由`data.status`表达' "$cli_contract" >/dev/null || {
	echo "canonical contract must document the OperationInspection status path" >&2
	exit 1
}

if grep -F '业务结果由`data.operation.status`表达' "$cli_contract" >/dev/null; then
	echo "canonical contract contains the invalid OperationInspection status path" >&2
	exit 1
fi

command -v jq >/dev/null 2>&1 || {
	echo "jq is required to validate delivery document queries" >&2
	exit 2
}

fixture_dir=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-doc-gate.XXXXXX")
trap 'rm -rf "$fixture_dir"' EXIT HUP INT TERM
valid_id=operation-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

for status in SUCCEEDED CREATED RUNNING BLOCKED FAILED PARTIAL INTERRUPTED CANCELLED; do
	jq -n --arg id "$valid_id" --arg status "$status" \
		'{data:{operation:{operation:{operationId:$id},status:$status}}}' \
		>"$fixture_dir/apply-$status.json"
	jq -n --arg id "$valid_id" --arg status "$status" \
		'{data:{operation:{operationId:$id},status:$status,phase:"TERMINAL",journal:{integrity:"VALID"}}}' \
		>"$fixture_dir/operation-$status.json"
done

[ "$(jq -er "$operation_id_query" "$fixture_dir/apply-SUCCEEDED.json")" = "$valid_id" ] || {
	echo "documented ApplyResult Operation ID query rejected a valid fixture" >&2
	exit 1
}
jq -e "$success_query" "$fixture_dir/apply-SUCCEEDED.json" >/dev/null || {
	echo "documented ApplyResult success query rejected SUCCEEDED" >&2
	exit 1
}

validate_apply_fixture() {
	apply_file=$1
	operation_file=$2
	operation_id=$(jq -er "$operation_id_query" "$apply_file") &&
		jq -e "$success_query" "$apply_file" >/dev/null &&
		jq -e --arg operation_id "$operation_id" '
			.data.operation.operationId == $operation_id and
			.data.status == "SUCCEEDED" and
			.data.phase == "TERMINAL" and
			.data.journal.integrity == "VALID"
		' "$operation_file" >/dev/null
}

validate_apply_fixture "$fixture_dir/apply-SUCCEEDED.json" "$fixture_dir/operation-SUCCEEDED.json" || {
	echo "documented ApplyResult guard rejected matching successful fixtures" >&2
	exit 1
}

for status in CREATED RUNNING BLOCKED FAILED PARTIAL INTERRUPTED CANCELLED; do
	if validate_apply_fixture "$fixture_dir/apply-$status.json" "$fixture_dir/operation-$status.json"; then
		echo "documented ApplyResult guard accepted $status" >&2
		exit 1
	fi
done

if validate_apply_fixture "$fixture_dir/apply-SUCCEEDED.json" "$fixture_dir/operation-FAILED.json"; then
	echo "documented ApplyResult guard accepted inconsistent OperationInspection status" >&2
	exit 1
fi

printf '%s\n' \
	'{"data":{"operation":{"status":"SUCCEEDED"}}}' \
	'{"data":{"operation":{"operation":{"operationId":null},"status":"SUCCEEDED"}}}' \
	'{"data":{"operation":{"operation":{"operationId":7},"status":"SUCCEEDED"}}}' \
	'{"data":{"operation":{"operation":{"operationId":"operation-short"},"status":"SUCCEEDED"}}}' \
	>"$fixture_dir/invalid.jsonl"

while IFS= read -r invalid; do
	printf '%s\n' "$invalid" >"$fixture_dir/invalid.json"
	if validate_apply_fixture "$fixture_dir/invalid.json" "$fixture_dir/operation-SUCCEEDED.json" >/dev/null 2>&1; then
		echo "documented ApplyResult Operation ID query accepted an invalid fixture" >&2
		exit 1
	fi
done <"$fixture_dir/invalid.jsonl"

ruby - "$doc_dir/release-test-catalog.yaml" <<'RUBY'
require "yaml"

path = ARGV.fetch(0)
data = YAML.safe_load(File.binread(path), permitted_classes: [], permitted_symbols: [], aliases: false)
abort "release catalog root must be a mapping" unless data.is_a?(Hash)
abort "catalog root must be a mapping" unless data.is_a?(Hash)
abort "unexpected apiVersion" unless data["apiVersion"] == "upmctl.test/v1"
abort "unexpected kind" unless data["kind"] == "ReleaseTestCatalog"
groups = data["groups"]
abort "groups must be a non-empty array" unless groups.is_a?(Array) && !groups.empty?

group_ids = {}
case_ids = {}
case_groups = {}
groups.each do |group|
  abort "group must be a mapping" unless group.is_a?(Hash)
  id = group["id"]
  abort "missing or duplicate group id" unless id.is_a?(String) && !id.empty? && group_ids[id].nil?
  group_ids[id] = true
  cases = group["cases"]
  abort "group #{id} has no cases" unless cases.is_a?(Array) && !cases.empty?
  cases.each do |test_case|
    abort "case in #{id} must be a mapping" unless test_case.is_a?(Hash)
    case_id = test_case["id"]
    abort "missing or duplicate case id" unless case_id.is_a?(String) && !case_id.empty? && case_ids[case_id].nil?
    case_ids[case_id] = true
    case_groups[case_id] = id
    %w[story level command destructive expected evidence].each do |key|
      abort "#{case_id} missing #{key}" unless test_case.key?(key)
    end
    abort "#{case_id} evidence must be an array" unless test_case["evidence"].is_a?(Array)
    if test_case["destructive"]
      abort "#{case_id} destructive case must require human TTY" unless test_case["humanTTY"] == true
      abort "#{case_id} destructive case must require Approval" unless test_case["requiresApproval"] == true
      mode = test_case["approvalEvidenceMode"]
      abort "#{case_id} destructive case must declare its observed Approval mode" unless %w[human-local-tty test-auto].include?(mode)
    end
  end
end

corrective_case_groups = {
  "G4-001" => "G4", "G4-002" => "G4", "G4-003" => "G4",
  "G5-001" => "G5", "G5-002" => "G5", "G5-003" => "G5", "G5-004" => "G5",
  "G6-001" => "G6", "G6-002" => "G6", "G6-004" => "G6",
}
corrective_case_groups.each do |case_id, expected_group|
  abort "#{case_id} must belong to #{expected_group}" unless case_groups[case_id] == expected_group
end

corrective_case_ids = %w[G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004]
def corrective_state_errors(document, case_ids)
  errors = []
  groups = document.fetch("groups")
  cases_by_id = groups.flat_map { |group| group.fetch("cases") }
    .to_h { |test_case| [test_case.fetch("id"), test_case] }
  missing = case_ids - cases_by_id.keys
  errors << "missing corrective cases: #{missing.join(', ')}" unless missing.empty?
  return errors unless missing.empty?

  cases = case_ids.map { |case_id| cases_by_id.fetch(case_id) }
  states = cases.map { |test_case| test_case["status"] }.uniq
  run = document.fetch("latestRun")
  binding_test_run = run.dig("realEvidence", "releaseBinding", "testRun")
  safe_ref = lambda do |value|
    value.is_a?(String) && value.match?(/\Aupmctl\/doc\/[A-Za-z0-9._-]+\z/) && !value.include?("..")
  end

  if states == ["PENDING_AUTHORIZED_E2E"]
    cases.each do |test_case|
      case_id = test_case.fetch("id")
      errors << "#{case_id} pending evidence must remain test-auto" unless test_case["approvalEvidenceMode"] == "test-auto"
      errors << "#{case_id} pending evidenceRef must be an audit-safe upmctl/doc path" unless safe_ref.call(test_case["evidenceRef"])
    end
    errors << "pre-evidence G4 must remain pending" unless run.dig("groupStatus", "G4") == "PENDING_AUTHORIZED_E2E"
    errors << "pre-evidence G5 must remain pending" unless run.dig("groupStatus", "G5") == "PENDING_AUTHORIZED_E2E"
    errors << "pre-evidence G6 must remain pending" unless run.dig("groupStatus", "G6") == "PENDING_AUTHORIZED_E2E"
    errors << "pre-evidence verdict must remain NOT_RELEASE_READY" unless run["verdict"] == "NOT_RELEASE_READY"
  elsif states == ["VERIFIED_REAL_E2E"]
    cases.each do |test_case|
      case_id = test_case.fetch("id")
      errors << "#{case_id} verified evidence must use human-local-tty" unless test_case["approvalEvidenceMode"] == "human-local-tty"
      unless safe_ref.call(test_case["evidenceRef"]) && test_case["evidenceRef"] == binding_test_run
        errors << "#{case_id} verified evidenceRef must point to the current releaseBinding testRun"
      end
    end
    errors << "post-evidence G4 must be VERIFIED_REAL_E2E" unless run.dig("groupStatus", "G4") == "VERIFIED_REAL_E2E"
    errors << "post-evidence G5 must be VERIFIED_REAL_E2E" unless run.dig("groupStatus", "G5") == "VERIFIED_REAL_E2E"
    errors << "post-evidence G6 must be VERIFIED_REAL_E2E" unless run.dig("groupStatus", "G6") == "VERIFIED_REAL_E2E"
    errors << "post-evidence verdict must be PASS" unless run["verdict"] == "PASS"
  else
    errors << "corrective cases must transition atomically from pending to verified, got #{states.inspect}"
  end
  errors
end

state_errors = corrective_state_errors(data, corrective_case_ids)
abort "invalid corrective evidence state: #{state_errors.join('; ')}" unless state_errors.empty?

# Regression fixtures prove the document gate accepts both legal ends of the
# transition without permitting a status-only or test-auto promotion.
post_evidence = Marshal.load(Marshal.dump(data))
post_cases = post_evidence.fetch("groups").flat_map { |group| group.fetch("cases") }
  .to_h { |test_case| [test_case.fetch("id"), test_case] }
post_test_run = post_evidence.dig("latestRun", "realEvidence", "releaseBinding", "testRun")
corrective_case_ids.each do |case_id|
  post_cases.fetch(case_id)["status"] = "VERIFIED_REAL_E2E"
  post_cases.fetch(case_id)["approvalEvidenceMode"] = "human-local-tty"
  post_cases.fetch(case_id)["evidenceRef"] = post_test_run
end
post_evidence.fetch("latestRun").fetch("groupStatus")["G4"] = "VERIFIED_REAL_E2E"
post_evidence.fetch("latestRun").fetch("groupStatus")["G5"] = "VERIFIED_REAL_E2E"
post_evidence.fetch("latestRun").fetch("groupStatus")["G6"] = "VERIFIED_REAL_E2E"
post_evidence.fetch("latestRun")["verdict"] = "PASS"
abort "legal post-evidence fixture was rejected" unless corrective_state_errors(post_evidence, corrective_case_ids).empty?

fake_promotion = Marshal.load(Marshal.dump(post_evidence))
fake_case = fake_promotion.fetch("groups").flat_map { |group| group.fetch("cases") }
  .find { |test_case| test_case["id"] == "G5-001" }
fake_case["approvalEvidenceMode"] = "test-auto"
abort "status-only test-auto promotion was accepted" if corrective_state_errors(fake_promotion, corrective_case_ids).empty?

stale_reference = Marshal.load(Marshal.dump(post_evidence))
stale_case = stale_reference.fetch("groups").flat_map { |group| group.fetch("cases") }
  .find { |test_case| test_case["id"] == "G6-004" }
stale_case["evidenceRef"] = "upmctl/doc/test-run-stale-candidate.md"
abort "verified case with stale evidenceRef was accepted" if corrective_state_errors(stale_reference, corrective_case_ids).empty?

mixed_transition = Marshal.load(Marshal.dump(data))
mixed_case = mixed_transition.fetch("groups").flat_map { |group| group.fetch("cases") }
  .find { |test_case| test_case["id"] == "G5-001" }
mixed_case["status"] = "VERIFIED_REAL_E2E"
mixed_case["approvalEvidenceMode"] = "human-local-tty"
abort "partial corrective evidence transition was accepted" if corrective_state_errors(mixed_transition, corrective_case_ids).empty?

node_add = groups.flat_map { |group| group.fetch("cases") }.find { |test_case| test_case["id"] == "G6-001" }
abort "catalog is missing G6-001" unless node_add
expected = node_add.fetch("expected")
abort "G6-001 must require the R3 five-step Guest Baseline contract" unless expected.include?("risk R3") && expected.include?("five-step") && expected.include?("Guest Baseline")
abort "G6-001 must require pre-mutation safe-storage evidence" unless expected.include?("pre-mutation") && expected.include?("by-id") && expected.include?("exact count/byte-size/VG")
required_node_add_evidence = %w[storage-precondition-observation guest-baseline-observation ordered-journal vm-identity node-identity cni-daemonset-health verify report]
missing_node_add_evidence = required_node_add_evidence - node_add.fetch("evidence")
abort "G6-001 is missing Guest Baseline evidence: #{missing_node_add_evidence.join(', ')}" unless missing_node_add_evidence.empty?

puts "release-gate catalog valid: #{group_ids.length} groups, #{case_ids.length} cases"
RUBY

echo "release-gate documents validated under $doc_dir"
