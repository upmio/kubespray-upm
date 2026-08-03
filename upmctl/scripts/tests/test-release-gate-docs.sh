#!/bin/sh
# Validate the canonical release-gate catalog under upmctl/doc.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
doc_dir=$project_dir/doc

required='README.md functional-classification.md release-test-catalog.yaml source-map.md test-run-template.md'
for file in $required; do
	[ -f "$doc_dir/$file" ] || {
		echo "release-gate document is missing: doc/$file" >&2
		exit 1
	}
done

command -v ruby >/dev/null 2>&1 || {
	echo "ruby is required to validate release-test-catalog.yaml" >&2
	exit 2
}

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
    end
  end
end

puts "release-gate catalog valid: #{group_ids.length} groups, #{case_ids.length} cases"
RUBY

echo "release-gate documents validated under $doc_dir"
