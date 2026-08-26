#!/bin/sh
# Evaluate the latest status recorded in upmctl/doc/release-test-catalog.yaml.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
catalog=$project_dir/doc/release-test-catalog.yaml
require_complete=false
expected_version=
expected_commit=
checksums=
candidate_manifest=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--catalog) [ "$#" -ge 2 ] || { echo "--catalog requires a path" >&2; exit 2; }; catalog=$2; shift 2 ;;
	--require-complete) require_complete=true; shift ;;
	--expected-version) [ "$#" -ge 2 ] || { echo "--expected-version requires a value" >&2; exit 2; }; expected_version=$2; shift 2 ;;
	--expected-commit) [ "$#" -ge 2 ] || { echo "--expected-commit requires a value" >&2; exit 2; }; expected_commit=$2; shift 2 ;;
	--checksums) [ "$#" -ge 2 ] || { echo "--checksums requires a path" >&2; exit 2; }; checksums=$2; shift 2 ;;
	--candidate-manifest) [ "$#" -ge 2 ] || { echo "--candidate-manifest requires a path" >&2; exit 2; }; candidate_manifest=$2; shift 2 ;;
	-h|--help) printf '%s\n' 'Usage: evaluate-release-gate.sh [--catalog PATH] [--require-complete] [--expected-version VERSION] [--expected-commit COMMIT] [--checksums PATH] [--candidate-manifest PATH]'; exit 0 ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done
[ -f "$catalog" ] || { echo "catalog not found: $catalog" >&2; exit 2; }

if [ -z "$expected_commit" ]; then
	expected_commit=${CI_COMMIT_SHA:-}
fi
if [ -z "$expected_version" ]; then
	case ${CI_COMMIT_TAG:-} in
	upmctl-v*) expected_version=${CI_COMMIT_TAG#upmctl-v} ;;
	*) expected_version=${UPMCTL_RELEASE_VERSION:-} ;;
	esac
fi

repo_dir=$(CDPATH='' cd -P "$project_dir/.." && pwd)
ruby - "$catalog" "$require_complete" "$expected_version" "$expected_commit" "$repo_dir" "$checksums" "$candidate_manifest" <<'RUBY'
require "json"
require "open3"
require "rbconfig"
require "time"
require "yaml"

class DuplicateJSONKeyError < StandardError; end

def reject_duplicate_json_keys!(node, path = "$")
  case node
  when Psych::Nodes::Stream, Psych::Nodes::Document
    node.children.each { |child| reject_duplicate_json_keys!(child, path) }
  when Psych::Nodes::Mapping
    seen = {}
    node.children.each_slice(2).with_index do |(key_node, value_node), index|
      unless key_node.is_a?(Psych::Nodes::Scalar)
        raise DuplicateJSONKeyError, "JSON object key at #{path}[#{index}] is not a string"
      end

      key = key_node.value
      raise DuplicateJSONKeyError, "duplicate JSON object key at #{path}: #{key}" if seen.key?(key)

      seen[key] = true
      reject_duplicate_json_keys!(value_node, "#{path}.#{key}")
    end
  when Psych::Nodes::Sequence
    node.children.each_with_index do |child, index|
      reject_duplicate_json_keys!(child, "#{path}[#{index}]")
    end
  end
end

catalog_path = ARGV.fetch(0)
begin
  catalog_contents = File.binread(catalog_path)
  reject_duplicate_json_keys!(Psych.parse_stream(catalog_contents))
  catalog = YAML.safe_load(catalog_contents, permitted_classes: [], permitted_symbols: [], aliases: false)
  raise Psych::SyntaxError.new(catalog_path, 0, 0, 0, "catalog root must be a mapping", "") unless catalog.is_a?(Hash)
rescue SystemCallError, Psych::Exception, DuplicateJSONKeyError => e
  warn "release catalog is unsafe or invalid: #{e.message}"
  exit 2
end
require_complete = ARGV.fetch(1) == "true"
expected_version = ARGV.fetch(2)
expected_commit = ARGV.fetch(3)
repo_dir = ARGV.fetch(4)
checksums_path = ARGV.fetch(5)
candidate_manifest_path = ARGV.fetch(6)
run = catalog.fetch("latestRun")
statuses = run.fetch("groupStatus")
puts "release-gate verdict=#{run.fetch('verdict')} runId=#{run.fetch('runId')}"
statuses.keys.sort.each { |group| puts "#{group}=#{statuses[group]}" } if statuses.is_a?(Hash)

release_complete = {
  "G0" => "VERIFIED_READ_ONLY",
  "G1" => "VERIFIED_READ_ONLY",
  "G2" => "VERIFIED_READ_ONLY",
  "G3" => "VERIFIED_READ_ONLY",
  "G4" => "VERIFIED_REAL_E2E",
  "G5" => "VERIFIED_REAL_E2E",
  "G6" => "VERIFIED_REAL_E2E",
  "G7" => "VERIFIED_READ_ONLY",
  "G8" => "REFUSAL_ONLY",
}
errors = []
unless statuses.is_a?(Hash)
  errors << "groupStatus must be a mapping"
else
  missing = release_complete.keys - statuses.keys
  unexpected = statuses.keys - release_complete.keys
  errors << "missing groups: #{missing.sort.join(', ')}" unless missing.empty?
  errors << "unexpected groups: #{unexpected.sort.join(', ')}" unless unexpected.empty?
  release_complete.each do |group, expected|
    actual = statuses[group]
    errors << "#{group}=#{actual.inspect}, expected #{expected}" unless actual == expected
  end
end

# A group-level PASS from an older test run must never conceal a newly added
# or explicitly pending case in the canonical catalog. Complete publication
# therefore requires every current case to resolve to a terminal evidence
# status; destructive cases require matching-scope real E2E evidence.
complete_case_statuses = %w[
  VERIFIED_REAL_E2E
  VERIFIED_READ_ONLY
  VERIFIED_LOCAL
  REFUSAL_ONLY
]
groups = catalog["groups"]
cases_by_id = {}
case_groups_by_id = {}
case_effective_statuses = {}
if !groups.is_a?(Array) || groups.empty?
  errors << "groups must be a non-empty array"
else
  seen_case_ids = {}
  groups.each do |group|
    unless group.is_a?(Hash) && group["id"].is_a?(String) && group["cases"].is_a?(Array) && !group["cases"].empty?
      errors << "each release group must contain an id and non-empty cases"
      next
    end
    default_status = group["defaultStatus"]
    group["cases"].each do |test_case|
      unless test_case.is_a?(Hash) && test_case["id"].is_a?(String)
        errors << "release case must contain an id"
        next
      end
      case_id = test_case["id"]
      if seen_case_ids[case_id]
        errors << "duplicate release case id: #{case_id}"
        next
      end
      seen_case_ids[case_id] = true
      cases_by_id[case_id] = test_case
      case_groups_by_id[case_id] = group["id"]
      effective_status = test_case.key?("status") ? test_case["status"] : default_status
      case_effective_statuses[case_id] = effective_status
      unless complete_case_statuses.include?(effective_status)
        errors << "#{case_id}=#{effective_status.inspect} is not complete"
      end
      if test_case["destructive"] == true && effective_status != "VERIFIED_REAL_E2E"
        errors << "#{case_id} destructive case requires VERIFIED_REAL_E2E"
      end
      if test_case["destructive"] == true
        errors << "#{case_id} destructive case must require human TTY" unless test_case["humanTTY"] == true
        errors << "#{case_id} destructive case must require Approval" unless test_case["requiresApproval"] == true
        unless test_case["approvalEvidenceMode"] == "human-local-tty"
          errors << "#{case_id} destructive case requires human-local-tty approval evidence"
        end
      end
    end
  end
end

required_policy = %w[
  localEvidence
  matchingScopeRealEvidence
  noUnexplainedSnapshotChange
  noSecretsInCommittedArtifacts
]
pass_requires = catalog.dig("policy", "passRequires")
unless pass_requires.is_a?(Array) && pass_requires.uniq.length == pass_requires.length &&
    pass_requires.sort == required_policy.sort
  errors << "policy.passRequires must be exactly: #{required_policy.join(', ')}"
end

release_input_paths = %w[
  .gitlab/ci/dispatcher.yml
  LICENSE
  upmctl/.go-version
  upmctl/Makefile
  upmctl/README.md
  upmctl/RELEASE_VERSION
  upmctl/ci
  upmctl/cmd
  upmctl/docs
  upmctl/go.mod
  upmctl/go.sum
  upmctl/internal
  upmctl/scripts
  upmctl/skills
  upmctl/vendor
  vagrant_setup_scripts
]
binding = catalog.dig("latestRun", "realEvidence", "releaseBinding")
unless binding.is_a?(Hash)
  errors << "latestRun.realEvidence.releaseBinding is required"
  binding = {}
end

release_version = binding["releaseVersion"]
tested_artifacts = binding["testedArtifacts"]
test_run = binding["testRun"]
candidate_id = binding["candidateId"]
binding_checksums_sha = binding["checksumsSha256"]
upmctl_artifact = tested_artifacts.is_a?(Hash) ? tested_artifacts["upmctlLinuxAmd64Archive"] : nil
bootstrap_artifact = tested_artifacts.is_a?(Hash) ? tested_artifacts["bootstrapLinuxAmd64Archive"] : nil
tested_commit = upmctl_artifact.is_a?(Hash) ? upmctl_artifact["sourceCommit"] : nil
puts "release-binding candidateId=#{candidate_id || 'missing'} version=#{release_version || 'missing'} testedCommit=#{tested_commit || 'missing'} expectedCommit=#{expected_commit.empty? ? 'missing' : expected_commit}"

release_semver = /\A
  (?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)
  (?:-
    (?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)
    (?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*
  )?
  (?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?
\z/x
errors << "releaseBinding.releaseVersion must be strict SemVer" unless release_version.is_a?(String) && release_version.match?(release_semver)
errors << "releaseBinding.candidateId must be sha256:<64 lowercase hex>" unless candidate_id.is_a?(String) && candidate_id.match?(/\Asha256:[0-9a-f]{64}\z/)
errors << "releaseBinding.checksumsSha256 must be 64 lowercase hex" unless binding_checksums_sha.is_a?(String) && binding_checksums_sha.match?(/\A[0-9a-f]{64}\z/)
required_artifacts = {
  "upmctlLinuxAmd64Archive" => "upmctl_%s_linux_amd64.tar.gz",
  "bootstrapLinuxAmd64Archive" => "kubespray-upm-bootstrap_%s_linux_amd64.tar.gz",
}
unless tested_artifacts.is_a?(Hash) && tested_artifacts.keys.sort == required_artifacts.keys.sort
  errors << "releaseBinding.testedArtifacts must contain exactly: #{required_artifacts.keys.join(', ')}"
end

artifact_values = {}
required_artifacts.each do |name, archive_pattern|
  artifact = tested_artifacts.is_a?(Hash) ? tested_artifacts[name] : nil
  unless artifact.is_a?(Hash)
    errors << "releaseBinding.testedArtifacts.#{name} is required"
    next
  end
  version = artifact["version"]
  sha = artifact["sha256"]
  commit = artifact["sourceCommit"]
  archive = artifact["archive"]
  errors << "releaseBinding.testedArtifacts.#{name}.version must equal releaseVersion" unless version.is_a?(String) && release_version.is_a?(String) && version == release_version
  errors << "releaseBinding.testedArtifacts.#{name}.sha256 must be 64 lowercase hex" unless sha.is_a?(String) && sha.match?(/\A[0-9a-f]{64}\z/)
  errors << "releaseBinding.testedArtifacts.#{name}.sourceCommit must be 40 lowercase hex" unless commit.is_a?(String) && commit.match?(/\A[0-9a-f]{40}\z/)
  expected_archive = version.is_a?(String) ? format(archive_pattern, version) : nil
  errors << "releaseBinding.testedArtifacts.#{name}.archive must be #{expected_archive || 'version-derived archive name'}" unless archive == expected_archive
  artifact_values[name] = {
    "archive" => archive,
    "version" => version,
    "sha256" => sha,
    "sourceCommit" => commit,
  }
end
artifact_commits = artifact_values.values.map { |value| value["sourceCommit"] }.compact.uniq
errors << "releaseBinding tested archives must bind the same sourceCommit" unless artifact_commits.length == 1
errors << "releaseBinding.status must be VERIFIED_REAL_E2E" unless binding["status"] == "VERIFIED_REAL_E2E"
errors << "releaseBinding.platform must be linux/amd64" unless binding["platform"] == "linux/amd64"
errors << "releaseBinding.validationTier must be rocky9-e2e-candidate" unless binding["validationTier"] == "rocky9-e2e-candidate"
errors << "releaseBinding.releaseInputPaths do not match the enforced release input scope" unless binding["releaseInputPaths"] == release_input_paths

checksums_is_regular = false
candidate_dist_dir = nil
if checksums_path.empty?
  errors << "release archive SHA256SUMS is required for complete artifact binding"
elsif !File.file?(checksums_path) || File.symlink?(checksums_path)
  errors << "release archive SHA256SUMS does not exist or is not a regular file: #{checksums_path}"
else
  expanded_checksums_path = File.expand_path(checksums_path)
  if File.basename(expanded_checksums_path) != "SHA256SUMS"
    errors << "release archive checksum path must name SHA256SUMS"
  else
    checksums_is_regular = true
    candidate_dist_dir = File.dirname(expanded_checksums_path)
  end
end

candidate = nil
candidate_manifest_is_regular = false
candidate_manifest_expanded = nil
if candidate_manifest_path.empty?
  errors << "release candidate manifest is required for complete artifact binding"
elsif !File.file?(candidate_manifest_path) || File.symlink?(candidate_manifest_path)
  errors << "release candidate manifest is missing or not a regular file: #{candidate_manifest_path}"
else
  candidate_manifest_is_regular = true
  candidate_manifest_expanded = File.expand_path(candidate_manifest_path)
end

if candidate_manifest_is_regular && checksums_is_regular
  if File.dirname(candidate_manifest_expanded) != candidate_dist_dir
    errors << "release candidate manifest and SHA256SUMS must be direct siblings"
  else
    candidate_helper = File.expand_path("upmctl/scripts/release-candidate.rb", repo_dir)
    if !File.file?(candidate_helper) || File.symlink?(candidate_helper)
      errors << "release candidate verifier is missing or not a regular repository file"
    else
      # Use this process' Ruby and the fixed repository helper path. Clearing
      # the child environment prevents RUBYOPT/RUBYLIB or CI variables from
      # becoming an alternate candidate-validation seam.
      _helper_stdout, helper_stderr, helper_status = Open3.capture3(
        {},
        RbConfig.ruby,
        candidate_helper,
        "verify",
        candidate_manifest_expanded,
        candidate_dist_dir,
        unsetenv_others: true,
      )
      if helper_status.success?
        begin
          parsed_candidate = JSON.parse(File.binread(candidate_manifest_expanded))
          if parsed_candidate.is_a?(Hash)
            candidate = parsed_candidate
          else
            errors << "verified release candidate manifest root must be an object"
          end
        rescue JSON::ParserError, SystemCallError => e
          errors << "verified release candidate manifest could not be read: #{e.message}"
        end
      else
        helper_message = helper_stderr.lines.first.to_s.strip
        helper_message = "candidate verifier exited #{helper_status.exitstatus || 'without status'}" if helper_message.empty?
        errors << "release candidate deep verification failed: #{helper_message.byteslice(0, 512)}"
      end
    end
  end
end

if candidate
  manifest_candidate_id = candidate.fetch("candidateId")
  manifest_version = candidate.fetch("version")
  manifest_source_commit = candidate.fetch("sourceCommit")
  manifest_checksums = candidate.fetch("checksums")
  manifest_artifacts = candidate.fetch("artifacts")
  errors << "release candidate candidateId does not match releaseBinding" unless manifest_candidate_id == candidate_id
  errors << "release candidate version does not match releaseBinding" unless manifest_version == release_version
  errors << "release candidate sourceCommit must match both tested archives" unless artifact_commits.length == 1 && manifest_source_commit == artifact_commits.first
  errors << "release candidate checksums sha256 does not match releaseBinding" unless manifest_checksums.fetch("sha256") == binding_checksums_sha
  required_artifacts.each_key do |name|
    unless manifest_artifacts.fetch(name) == artifact_values[name]
      errors << "release candidate artifact #{name} does not match releaseBinding"
    end
  end
end

doc_root = File.join(repo_dir, "upmctl", "doc")
safe_test_run = test_run.is_a?(String) &&
  test_run.match?(/\Aupmctl\/doc\/[A-Za-z0-9._-]+\z/) &&
  !test_run.include?("..") &&
  File.dirname(File.expand_path(test_run, repo_dir)) == doc_root
test_run_contents = nil
if safe_test_run
  test_run_path = File.join(repo_dir, test_run)
  if File.file?(test_run_path) && !File.symlink?(test_run_path)
    test_run_contents = File.read(test_run_path)
    evidence_prefixes = {
      "upmctlLinuxAmd64Archive" => "upmctlLinuxAmd64",
      "bootstrapLinuxAmd64Archive" => "bootstrapLinuxAmd64",
    }
    evidence_prefixes.each do |name, prefix|
      artifact_values.fetch(name, {}).each do |field, value|
        next unless value.is_a?(String)
        label = "#{prefix}#{field == 'sourceCommit' ? 'Commit' : field[0].upcase + field[1..]}"
        line = /^#{Regexp.escape(label)}:\s*#{Regexp.escape(value)}\s*$/
        errors << "releaseBinding testRun does not contain #{label}: #{value}" unless test_run_contents.match?(line)
      end
    end
    candidate_markers = {
      "releaseCandidateId" => candidate_id,
      "releaseCandidateVersion" => release_version,
      "releaseCandidateSourceCommit" => artifact_commits.length == 1 ? artifact_commits.first : nil,
      "releaseCandidateChecksumsSha256" => binding_checksums_sha,
    }
    candidate_markers.each do |label, value|
      next unless value.is_a?(String)
      line = /^#{Regexp.escape(label)}:\s*#{Regexp.escape(value)}\s*$/
      errors << "releaseBinding testRun does not contain #{label}: #{value}" unless test_run_contents.match?(line)
    end
  else
    errors << "releaseBinding testRun does not exist or is not a regular file: #{test_run}"
  end
else
  errors << "releaseBinding.testRun must be a safe direct child of upmctl/doc"
end

corrective_case_ids = %w[G4-001 G4-002 G4-003 G5-001 G5-002 G5-003 G5-004 G6-001 G6-002 G6-004]
corrective_case_groups = {
  "G4-001" => "G4",
  "G4-002" => "G4",
  "G4-003" => "G4",
  "G5-001" => "G5",
  "G5-002" => "G5",
  "G5-003" => "G5",
  "G5-004" => "G5",
  "G6-001" => "G6",
  "G6-002" => "G6",
  "G6-004" => "G6",
}
corrective_case_levels = {
  "G4-001" => "DESTRUCTIVE_E2E",
  "G4-002" => "DESTRUCTIVE_E2E",
  "G4-003" => "DESTRUCTIVE_E2E",
  "G5-001" => "REAL_E2E",
  "G5-002" => "DESTRUCTIVE_E2E",
  "G5-003" => "DESTRUCTIVE_E2E",
  "G5-004" => "DESTRUCTIVE_E2E",
  "G6-001" => "DESTRUCTIVE_E2E",
  "G6-002" => "DESTRUCTIVE_E2E",
  "G6-004" => "DESTRUCTIVE_FAULT_INJECTION_E2E",
}
missing_corrective_cases = corrective_case_ids - cases_by_id.keys
errors << "catalog is missing corrective cases: #{missing_corrective_cases.join(', ')}" unless missing_corrective_cases.empty?
corrective_case_ids.each do |case_id|
  test_case = cases_by_id[case_id]
  next unless test_case

  errors << "#{case_id} must belong to #{corrective_case_groups.fetch(case_id)}" unless
    case_groups_by_id[case_id] == corrective_case_groups.fetch(case_id)
  errors << "#{case_id} must declare status VERIFIED_REAL_E2E" unless test_case["status"] == "VERIFIED_REAL_E2E"
  errors << "#{case_id} level must remain #{corrective_case_levels.fetch(case_id)}" unless test_case["level"] == corrective_case_levels.fetch(case_id)
  errors << "#{case_id} must remain destructive" unless test_case["destructive"] == true
  errors << "#{case_id} must require human TTY" unless test_case["humanTTY"] == true
  errors << "#{case_id} must require Approval" unless test_case["requiresApproval"] == true
  errors << "#{case_id} must use human-local-tty evidence" unless test_case["approvalEvidenceMode"] == "human-local-tty"
  errors << "#{case_id} complete status must be VERIFIED_REAL_E2E" unless case_effective_statuses[case_id] == "VERIFIED_REAL_E2E"

  evidence_ref = test_case["evidenceRef"]
  errors << "#{case_id} verified evidenceRef must point to the releaseBinding testRun" unless evidence_ref == test_run && safe_test_run
end

case_evidence = nil
if test_run_contents
  evidence_start_marker = "<!-- upmctl-release-case-evidence:v1:start -->"
  evidence_end_marker = "<!-- upmctl-release-case-evidence:v1:end -->"
  start_occurrences = test_run_contents.scan(evidence_start_marker).length
  end_occurrences = test_run_contents.scan(evidence_end_marker).length
  start_lines = test_run_contents.scan(/^#{Regexp.escape(evidence_start_marker)}[ \t]*\r?$/).length
  end_lines = test_run_contents.scan(/^#{Regexp.escape(evidence_end_marker)}[ \t]*\r?$/).length
  errors << "release case evidence start marker must occur exactly once" unless start_occurrences == 1
  errors << "release case evidence end marker must occur exactly once" unless end_occurrences == 1
  errors << "release case evidence markers must each occupy their own line" unless start_lines == 1 && end_lines == 1

  if start_occurrences == 1 && end_occurrences == 1
    start_index = test_run_contents.index(evidence_start_marker)
    end_index = test_run_contents.index(evidence_end_marker)
    if start_index && end_index && start_index < end_index
      evidence_json = test_run_contents[(start_index + evidence_start_marker.length)...end_index].strip
      if evidence_json.empty?
        errors << "release case evidence JSON must not be empty"
      else
        begin
          reject_duplicate_json_keys!(Psych.parse(evidence_json))
          parsed_evidence = JSON.parse(evidence_json)
          if parsed_evidence.is_a?(Hash)
            case_evidence = parsed_evidence
          else
            errors << "release case evidence root must be a JSON object"
          end
        rescue JSON::ParserError, Psych::SyntaxError, DuplicateJSONKeyError => e
          errors << "release case evidence is invalid strict JSON: #{e.message}"
        end
      end
    else
      errors << "release case evidence markers are out of order"
    end
  end
end

if case_evidence
  expected_root_fields = %w[apiVersion candidateId cases coverage]
  unless case_evidence.keys.sort == expected_root_fields.sort
    errors << "release case evidence root fields must be exactly: #{expected_root_fields.join(', ')}"
  end
  errors << "release case evidence apiVersion must be upmctl.release/evidence/v1alpha1" unless case_evidence["apiVersion"] == "upmctl.release/evidence/v1alpha1"
  errors << "release case evidence candidateId must match ReleaseCandidate" unless case_evidence["candidateId"] == candidate_id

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
  evidence_cases = case_evidence["cases"]
  unless evidence_cases.is_a?(Hash)
    errors << "release case evidence cases must be a JSON object"
    evidence_cases = {}
  end
  unless evidence_cases.keys.sort == expected_vectors.keys.sort
    errors << "release case evidence cases must contain exactly: #{expected_vectors.keys.join(', ')}"
  end

  expected_coverage = {
    "G5-003" => {
      "kind" => "shared-execution-alias",
      "sourceCaseId" => "G5-004",
      "vectors" => ["cluster.stop", "cluster.start", "cluster.restart"],
    },
  }
  unless case_evidence["coverage"] == expected_coverage
    errors << "release case evidence coverage must bind G5-003 exactly to G5-004 cluster.stop/start/restart"
  end

  base_vector_fields = %w[
    vector
    planId
    planDigest
    approvalId
    approvalDigest
    approvalSource
    approvalAuthMethod
    humanPresenceMethod
    preflightStatus
    applyDecision
    executionAvailable
    preflightEvidenceSha256
    applyExitCode
    claimId
    claimDigest
    operationId
    operationDigest
    operationStatus
    operationPhase
    journalIntegrity
    journalHeadDigest
    postconditionKind
    verifyStatus
    reportComplete
    evidenceManifestSha256
    evidenceTrust
    reviewer
    verifiedAt
  ]
  id_patterns = {
    "planId" => /\Aplan-[0-9a-f]{64}\z/,
    "approvalId" => /\Aapproval-[0-9a-f]{64}\z/,
    "claimId" => /\Aclaim-[0-9a-f]{64}\z/,
    "operationId" => /\Aoperation-[0-9a-f]{64}\z/,
  }
  digest_fields = %w[
    planDigest
    approvalDigest
    claimDigest
    operationDigest
    journalHeadDigest
  ]
  fixed_values = {
    "approvalSource" => "human-cli",
    "approvalAuthMethod" => "interactive-tty",
    "humanPresenceMethod" => "typed-challenge",
    "preflightStatus" => "PASSED",
    "applyDecision" => "READY",
    "operationStatus" => "SUCCEEDED",
    "operationPhase" => "TERMINAL",
    "journalIntegrity" => "VALID",
    "evidenceTrust" => "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
  }
  postcondition_contract = {
    "vm.start" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "vm.stop" => ["STOPPED", "BLOCKED", false],
    "vm.restart" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "cluster.deploy" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "cluster.destroy" => ["DESTROYED", "BLOCKED", false],
    "cluster.stop" => ["STOPPED", "BLOCKED", false],
    "cluster.start" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "cluster.restart" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "node.add" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "node.remove" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "PREPARED" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "ACTIVE_MIXED" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "ACTIVE_ALL_AFTER" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "COMMITTED_ACTIVE" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
    "COMMITTED" => ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true],
  }
  seen_ids = id_patterns.keys.to_h { |field| [field, {}] }
  seen_evidence_manifest_shas = {}
  seen_preflight_evidence_shas = {}
  seen_mutation_receipt_shas = {}

  expected_vectors.each do |case_id, expected_case_vectors|
    vectors = evidence_cases[case_id]
    unless vectors.is_a?(Array)
      errors << "release case evidence #{case_id} must be an array"
      next
    end
    vector_names = vectors.map { |entry| entry.is_a?(Hash) ? entry["vector"] : nil }
    if vector_names.compact.uniq.length != vector_names.compact.length
      errors << "release case evidence #{case_id} contains a duplicate vector"
    end
    unless vector_names == expected_case_vectors
      errors << "release case evidence #{case_id} vectors must be exactly: #{expected_case_vectors.join(', ')}"
    end

    vectors.each_with_index do |vector_evidence, index|
      unless vector_evidence.is_a?(Hash)
        errors << "release case evidence #{case_id}[#{index}] must be a JSON object"
        next
      end
      expected_fields = if case_id == "G6-004"
        base_vector_fields + %w[
          faultExitCode
          mutationReceiptSetBeforeSha256
          mutationReceiptSetAfterSha256
          mutationReceiptCount
        ]
      else
        base_vector_fields
      end
      unless vector_evidence.keys.sort == expected_fields.sort
        errors << "release case evidence #{case_id}[#{index}] fields are not exact"
      end
      expected_vector = expected_case_vectors[index]
      errors << "release case evidence #{case_id}[#{index}].vector is invalid" unless vector_evidence["vector"] == expected_vector

      id_patterns.each do |field, pattern|
        value = vector_evidence[field]
        unless value.is_a?(String) && value.match?(pattern)
          errors << "release case evidence #{case_id}[#{index}].#{field} has an invalid ID"
          next
        end
        if seen_ids.fetch(field).key?(value)
          errors << "release case evidence #{field} is reused across vectors: #{value}"
        else
          seen_ids.fetch(field)[value] = true
        end
      end
      digest_fields.each do |field|
        value = vector_evidence[field]
        unless value.is_a?(String) && value.match?(/\Asha256:[0-9a-f]{64}\z/)
          errors << "release case evidence #{case_id}[#{index}].#{field} has an invalid digest"
        end
      end
      approval_digest = vector_evidence["approvalDigest"]
      expected_approval_id = if approval_digest.is_a?(String) && approval_digest.match?(/\Asha256:[0-9a-f]{64}\z/)
        "approval-#{approval_digest.delete_prefix('sha256:')}"
      end
      unless expected_approval_id && vector_evidence["approvalId"] == expected_approval_id
        errors << "release case evidence #{case_id}[#{index}].approvalId must derive from approvalDigest"
      end
      claim_digest = vector_evidence["claimDigest"]
      expected_claim_id = if claim_digest.is_a?(String) && claim_digest.match?(/\Asha256:[0-9a-f]{64}\z/)
        "claim-#{claim_digest.delete_prefix('sha256:')}"
      end
      unless expected_claim_id && vector_evidence["claimId"] == expected_claim_id
        errors << "release case evidence #{case_id}[#{index}].claimId must derive from claimDigest"
      end
      fixed_values.each do |field, expected_value|
        unless vector_evidence[field] == expected_value
          errors << "release case evidence #{case_id}[#{index}].#{field} must be #{expected_value}"
        end
      end
      unless vector_evidence["executionAvailable"] == true
        errors << "release case evidence #{case_id}[#{index}].executionAvailable must be true"
      end
      unless vector_evidence["applyExitCode"].is_a?(Integer) && vector_evidence["applyExitCode"] == 0
        errors << "release case evidence #{case_id}[#{index}].applyExitCode must be integer 0"
      end
      expected_postcondition = postcondition_contract[expected_vector]
      if expected_postcondition
        expected_postcondition_status, expected_verify_status, expected_report_complete = expected_postcondition
        unless vector_evidence["postconditionKind"] == expected_postcondition_status
          errors << "release case evidence #{case_id}[#{index}].postconditionKind must be #{expected_postcondition_status}"
        end
        unless vector_evidence["verifyStatus"] == expected_verify_status
          errors << "release case evidence #{case_id}[#{index}].verifyStatus must be #{expected_verify_status}"
        end
        unless vector_evidence["reportComplete"] == expected_report_complete
          errors << "release case evidence #{case_id}[#{index}].reportComplete must be #{expected_report_complete}"
        end
      end
      evidence_manifest_sha = vector_evidence["evidenceManifestSha256"]
      unless evidence_manifest_sha.is_a?(String) && evidence_manifest_sha.match?(/\A[0-9a-f]{64}\z/)
        errors << "release case evidence #{case_id}[#{index}].evidenceManifestSha256 must be 64 lowercase hex"
      end
      preflight_evidence_sha = vector_evidence["preflightEvidenceSha256"]
      unless preflight_evidence_sha.is_a?(String) && preflight_evidence_sha.match?(/\A[0-9a-f]{64}\z/)
        errors << "release case evidence #{case_id}[#{index}].preflightEvidenceSha256 must be 64 lowercase hex"
      end
      if evidence_manifest_sha.is_a?(String) && evidence_manifest_sha.match?(/\A[0-9a-f]{64}\z/)
        if seen_evidence_manifest_shas.key?(evidence_manifest_sha)
          errors << "release case evidence manifest sha256 is reused across vectors: #{evidence_manifest_sha}"
        else
          seen_evidence_manifest_shas[evidence_manifest_sha] = true
        end
      end
      if preflight_evidence_sha.is_a?(String) && preflight_evidence_sha.match?(/\A[0-9a-f]{64}\z/)
        if seen_preflight_evidence_shas.key?(preflight_evidence_sha)
          errors << "release case preflight evidence sha256 is reused across vectors: #{preflight_evidence_sha}"
        else
          seen_preflight_evidence_shas[preflight_evidence_sha] = true
        end
      end
      reviewer = vector_evidence["reviewer"]
      unless reviewer.is_a?(String) && reviewer.match?(/\A[A-Za-z0-9][A-Za-z0-9._@-]{1,127}\z/)
        errors << "release case evidence #{case_id}[#{index}].reviewer must be a stable non-PII handle"
      end
      verified_at = vector_evidence["verifiedAt"]
      verified_at_format = /\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?Z\z/
      begin
        parsed_verified_at = Time.iso8601(verified_at.to_s)
        unless verified_at.is_a?(String) && verified_at.match?(verified_at_format) && parsed_verified_at.utc?
          errors << "release case evidence #{case_id}[#{index}].verifiedAt must be UTC RFC3339"
        end
      rescue ArgumentError
        errors << "release case evidence #{case_id}[#{index}].verifiedAt must be UTC RFC3339"
      end
      if case_id == "G6-004" &&
          (!vector_evidence["faultExitCode"].is_a?(Integer) || vector_evidence["faultExitCode"] != 86)
        errors << "release case evidence #{case_id}[#{index}].faultExitCode must be integer 86"
      end
      if case_id == "G6-004"
        receipt_before = vector_evidence["mutationReceiptSetBeforeSha256"]
        receipt_after = vector_evidence["mutationReceiptSetAfterSha256"]
        unless receipt_before.is_a?(String) && receipt_before.match?(/\A[0-9a-f]{64}\z/)
          errors << "release case evidence #{case_id}[#{index}].mutationReceiptSetBeforeSha256 must be 64 lowercase hex"
        end
        unless receipt_after.is_a?(String) && receipt_after.match?(/\A[0-9a-f]{64}\z/)
          errors << "release case evidence #{case_id}[#{index}].mutationReceiptSetAfterSha256 must be 64 lowercase hex"
        end
        unless receipt_before == receipt_after
          errors << "release case evidence #{case_id}[#{index}] mutation receipt set must be unchanged after continuation"
        end
        if receipt_before.is_a?(String) && receipt_before.match?(/\A[0-9a-f]{64}\z/)
          if seen_mutation_receipt_shas.key?(receipt_before)
            errors << "release case evidence G6-004 mutation receipt sha256 is reused across checkpoints: #{receipt_before}"
          else
            seen_mutation_receipt_shas[receipt_before] = true
          end
        end
        unless vector_evidence["mutationReceiptCount"].is_a?(Integer) &&
            vector_evidence["mutationReceiptCount"] == 3
          errors << "release case evidence #{case_id}[#{index}].mutationReceiptCount must be integer 3"
        end
      end
    end
  end
end

if cases_by_id["G6-004"] && case_effective_statuses["G6-004"] == "VERIFIED_REAL_E2E" && test_run_contents
  test_binary_markers = {
    "upmctlTestLinuxAmd64Version" => [release_version, /\A[0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?\z/],
    "upmctlTestLinuxAmd64Commit" => [artifact_commits.length == 1 ? artifact_commits.first : nil, /\A[0-9a-f]{40}\z/],
    "upmctlTestLinuxAmd64Sha256" => [nil, /\A[0-9a-f]{64}\z/],
  }
  test_binary_markers.each do |label, (expected_value, format)|
    match = test_run_contents.match(/^#{Regexp.escape(label)}:\s*(\S+)\s*$/)
    errors << "G6-004 testRun does not contain #{label}" unless match
    next unless match
    value = match[1]
    errors << "G6-004 #{label} has an invalid value" unless value.match?(format)
    errors << "G6-004 #{label} does not match the release candidate" if expected_value && value != expected_value
  end
end

errors << "expected release version is required" if expected_version.empty?
errors << "expected release commit must be 40 lowercase hex" unless expected_commit.match?(/\A[0-9a-f]{40}\z/)
if !expected_version.empty? && release_version.is_a?(String) && release_version != expected_version
  errors << "releaseBinding version #{release_version} does not match expected #{expected_version}"
end

if artifact_commits.length == 1 && artifact_commits.first.is_a?(String) &&
    artifact_commits.first.match?(/\A[0-9a-f]{40}\z/) && expected_commit.match?(/\A[0-9a-f]{40}\z/)
  tested_commit = artifact_commits.first
  commit_exists = system("git", "-C", repo_dir, "cat-file", "-e", "#{tested_commit}^{commit}", out: File::NULL, err: File::NULL)
  expected_exists = system("git", "-C", repo_dir, "cat-file", "-e", "#{expected_commit}^{commit}", out: File::NULL, err: File::NULL)
  if !commit_exists || !expected_exists
    errors << "releaseBinding tested/expected commit is unavailable in this checkout"
  elsif !system("git", "-C", repo_dir, "merge-base", "--is-ancestor", tested_commit, expected_commit, out: File::NULL, err: File::NULL)
    errors << "testedSourceCommit is not an ancestor of expected commit"
  elsif !system("git", "-C", repo_dir, "diff", "--quiet", "#{tested_commit}..#{expected_commit}", "--", *release_input_paths, out: File::NULL, err: File::NULL)
    errors << "release input scope changed after tested source commit"
  end
end

errors << "latestRun.verdict must be PASS" unless run["verdict"] == "PASS"
if require_complete && !errors.empty?
  warn "release gate is not complete: #{errors.join('; ')}"
  exit 3
end
RUBY
