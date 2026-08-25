#!/bin/sh
# Validate the canonical release-gate catalog under upmctl/doc.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
doc_dir=$project_dir/doc
user_guide=$project_dir/docs/user-guide.md
cli_contract=$project_dir/specs/v1/cli-contract.md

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

command -v ruby >/dev/null 2>&1 || {
	echo "ruby is required to validate release documents" >&2
	exit 2
}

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
data = YAML.load_file(path)
abort "catalog root must be a mapping" unless data.is_a?(Hash)
abort "unexpected apiVersion" unless data["apiVersion"] == "upmctl.test/v1"
abort "unexpected kind" unless data["kind"] == "ReleaseTestCatalog"
groups = data["groups"]
abort "groups must be a non-empty array" unless groups.is_a?(Array) && !groups.empty?

group_ids = {}
case_ids = {}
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
