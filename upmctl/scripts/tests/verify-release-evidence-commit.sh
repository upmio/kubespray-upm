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
if git -C "$repository" cat-file -e "$source_commit:$test_run" 2>/dev/null; then
	echo "releaseBinding.testRun must be newly added at E, not replace evidence present at R: $test_run" >&2
	exit 1
fi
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

git -C "$repository" diff --quiet "$source_commit..$evidence_commit" -- "$catalog" && {
	echo "canonical release catalog did not change between R and E" >&2
	exit 1
}

# E may replace current run metadata and promote the ten current-candidate
# human-TTY cases, but
# it may not rewrite the test contract that decides what evidence is required.
# This comparison is deliberately separate from the evaluator: it has both R
# and E available, so immutable policy/case definitions do not need to be
# trusted from the evidence commit itself.
runtime_catalog=$(mktemp "${TMPDIR:-/tmp}/upmctl-release-catalog-r.XXXXXX")
evidence_catalog=$(mktemp "${TMPDIR:-/tmp}/upmctl-release-catalog-e.XXXXXX")
trap 'rm -f "$changed_paths" "$runtime_catalog" "$evidence_catalog"' EXIT HUP INT TERM
git -C "$repository" show "$source_commit:$catalog" >"$runtime_catalog"
git -C "$repository" show "$evidence_commit:$catalog" >"$evidence_catalog"
ruby -rpsych - "$runtime_catalog" "$evidence_catalog" "$test_run" "$version" <<'RUBY'
CORRECTIVE_CASES = %w[G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004].freeze
MUTABLE_ROOT_FIELDS = %w[environment latestRun latestAttempt].freeze
MUTABLE_CASE_FIELDS = %w[approvalEvidenceMode evidenceRef status].freeze

def fail_contract!(message)
  warn "immutable release catalog contract changed between R and E: #{message}"
  exit 1
end

def reject_duplicate_keys!(node, location = "$")
  case node
  when Psych::Nodes::Stream, Psych::Nodes::Document, Psych::Nodes::Sequence
    node.children.each_with_index { |child, index| reject_duplicate_keys!(child, "#{location}[#{index}]") }
  when Psych::Nodes::Mapping
    seen = {}
    node.children.each_slice(2) do |key_node, value_node|
      fail_contract!("non-scalar YAML key at #{location}") unless key_node.is_a?(Psych::Nodes::Scalar)
      key = key_node.value
      fail_contract!("duplicate YAML key #{key.inspect} at #{location}") if seen[key]
      seen[key] = true
      reject_duplicate_keys!(value_node, "#{location}.#{key}")
    end
  when Psych::Nodes::Alias
    fail_contract!("YAML aliases are not allowed at #{location}")
  end
end

def load_catalog(path)
  contents = File.binread(path)
  reject_duplicate_keys!(Psych.parse_stream(contents))
  value = Psych.safe_load(contents, permitted_classes: [], permitted_symbols: [], aliases: false)
  fail_contract!("catalog root is not a mapping") unless value.is_a?(Hash)
  value
rescue Psych::SyntaxError, Psych::DisallowedClass => e
  fail_contract!("catalog YAML is unsafe or invalid: #{e.message}")
end

def corrective_cases(catalog)
  groups = catalog["groups"]
  fail_contract!("groups is not an array") unless groups.is_a?(Array)
  found = {}
  groups.each do |group|
    fail_contract!("group is not a mapping") unless group.is_a?(Hash)
    cases = group["cases"]
    fail_contract!("group #{group['id'].inspect} cases is not an array") unless cases.is_a?(Array)
    cases.each do |test_case|
      fail_contract!("case is not a mapping") unless test_case.is_a?(Hash)
      case_id = test_case["id"]
      next unless CORRECTIVE_CASES.include?(case_id)
      fail_contract!("duplicate corrective case #{case_id}") if found.key?(case_id)
      found[case_id] = test_case
    end
  end
  missing = CORRECTIVE_CASES - found.keys
  fail_contract!("missing corrective cases: #{missing.join(', ')}") unless missing.empty?
  found
end

def immutable_projection(catalog)
  copy = Marshal.load(Marshal.dump(catalog))
  MUTABLE_ROOT_FIELDS.each { |field| copy.delete(field) }
  corrective_cases(copy).each_value do |test_case|
    MUTABLE_CASE_FIELDS.each { |field| test_case.delete(field) }
  end
  copy
end

runtime = load_catalog(ARGV.fetch(0))
evidence = load_catalog(ARGV.fetch(1))
test_run = ARGV.fetch(2)
version = ARGV.fetch(3)
fail_contract!("policy, topology, cases, or non-evidence fields differ") unless immutable_projection(runtime) == immutable_projection(evidence)

if version == "0.1.3"
  corrective_cases(runtime).each do |case_id, test_case|
    fail_contract!("R #{case_id} approvalEvidenceMode is not test-auto") unless test_case["approvalEvidenceMode"] == "test-auto"
    fail_contract!("R #{case_id} status is not PENDING_AUTHORIZED_E2E") unless test_case["status"] == "PENDING_AUTHORIZED_E2E"
  end
end

evidence_cases = corrective_cases(evidence)
evidence_cases.each do |case_id, test_case|
  fail_contract!("#{case_id} approvalEvidenceMode is not human-local-tty") unless test_case["approvalEvidenceMode"] == "human-local-tty"
  fail_contract!("#{case_id} status is not VERIFIED_REAL_E2E") unless test_case["status"] == "VERIFIED_REAL_E2E"
  fail_contract!("#{case_id} evidenceRef does not equal releaseBinding.testRun") unless test_case["evidenceRef"] == test_run
end
RUBY

# The governance contract is one evidence-only commit, not merely equivalent
# endpoint bytes after an arbitrary commit range. Requiring the complete
# parent line also rejects merge commits and transient runtime edits that were
# later reverted before E.
evidence_parent_line=$(git -C "$repository" rev-list --parents -n 1 "$evidence_commit")
[ "$evidence_parent_line" = "$evidence_commit $source_commit" ] || {
	echo "evidence commit must be the single direct child of runtime commit" >&2
	exit 1
}

echo "release evidence commit valid: R=$source_commit E=$evidence_commit"
