#!/bin/sh
# Evaluate the latest status recorded in upmctl/doc/release-test-catalog.yaml.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
catalog=$project_dir/doc/release-test-catalog.yaml
require_complete=false
expected_version=
expected_commit=
checksums=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--catalog) [ "$#" -ge 2 ] || { echo "--catalog requires a path" >&2; exit 2; }; catalog=$2; shift 2 ;;
	--require-complete) require_complete=true; shift ;;
	--expected-version) [ "$#" -ge 2 ] || { echo "--expected-version requires a value" >&2; exit 2; }; expected_version=$2; shift 2 ;;
	--expected-commit) [ "$#" -ge 2 ] || { echo "--expected-commit requires a value" >&2; exit 2; }; expected_commit=$2; shift 2 ;;
	--checksums) [ "$#" -ge 2 ] || { echo "--checksums requires a path" >&2; exit 2; }; checksums=$2; shift 2 ;;
	-h|--help) printf '%s\n' 'Usage: evaluate-release-gate.sh [--catalog PATH] [--require-complete] [--expected-version VERSION] [--expected-commit COMMIT] [--checksums PATH]'; exit 0 ;;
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
ruby - "$catalog" "$require_complete" "$expected_version" "$expected_commit" "$repo_dir" "$checksums" <<'RUBY'
require "digest"
require "yaml"

catalog = YAML.load_file(ARGV.fetch(0))
require_complete = ARGV.fetch(1) == "true"
expected_version = ARGV.fetch(2)
expected_commit = ARGV.fetch(3)
repo_dir = ARGV.fetch(4)
checksums_path = ARGV.fetch(5)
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
      effective_status = test_case.key?("status") ? test_case["status"] : default_status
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
upmctl_artifact = tested_artifacts.is_a?(Hash) ? tested_artifacts["upmctlLinuxAmd64Archive"] : nil
bootstrap_artifact = tested_artifacts.is_a?(Hash) ? tested_artifacts["bootstrapLinuxAmd64Archive"] : nil
tested_commit = upmctl_artifact.is_a?(Hash) ? upmctl_artifact["sourceCommit"] : nil
puts "release-binding version=#{release_version || 'missing'} testedCommit=#{tested_commit || 'missing'} expectedCommit=#{expected_commit.empty? ? 'missing' : expected_commit}"

errors << "releaseBinding.releaseVersion must be semver" unless release_version.is_a?(String) && release_version.match?(/\A[0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?\z/)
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

if test_run.is_a?(String) && test_run.start_with?("upmctl/doc/") && !test_run.include?("..")
  test_run_path = File.join(repo_dir, test_run)
  if File.file?(test_run_path)
    contents = File.read(test_run_path)
    evidence_prefixes = {
      "upmctlLinuxAmd64Archive" => "upmctlLinuxAmd64",
      "bootstrapLinuxAmd64Archive" => "bootstrapLinuxAmd64",
    }
    evidence_prefixes.each do |name, prefix|
      artifact_values.fetch(name, {}).each do |field, value|
        next unless value.is_a?(String)
        label = "#{prefix}#{field == 'sourceCommit' ? 'Commit' : field[0].upcase + field[1..]}"
        line = /^#{Regexp.escape(label)}:\s*#{Regexp.escape(value)}\s*$/
        errors << "releaseBinding testRun does not contain #{label}: #{value}" unless contents.match?(line)
      end
    end
  else
    errors << "releaseBinding testRun does not exist: #{test_run}"
  end
else
  errors << "releaseBinding.testRun must be a safe upmctl/doc path"
end

if checksums_path.empty?
  errors << "release archive SHA256SUMS is required for complete artifact binding"
elsif !File.file?(checksums_path)
  errors << "release archive SHA256SUMS does not exist: #{checksums_path}"
else
  checksum_entries = {}
  File.foreach(checksums_path, chomp: true).with_index(1) do |line, line_number|
    match = line.match(/\A([0-9a-f]{64})  ([^\/]+)\z/)
    unless match
      errors << "invalid SHA256SUMS entry at line #{line_number}"
      next
    end
    sha, filename = match.captures
    if checksum_entries.key?(filename)
      errors << "duplicate SHA256SUMS entry for #{filename}"
    else
      checksum_entries[filename] = sha
    end
  end
  dist_dir = File.dirname(File.expand_path(checksums_path))
  artifact_values.each do |name, artifact|
    archive = artifact["archive"]
    expected_sha = artifact["sha256"]
    next unless archive.is_a?(String) && expected_sha.is_a?(String)
    checksum_sha = checksum_entries[archive]
    errors << "releaseBinding #{name} sha256 does not match SHA256SUMS" unless checksum_sha == expected_sha
    archive_path = File.join(dist_dir, archive)
    if !File.file?(archive_path) || File.symlink?(archive_path)
      errors << "release archive is missing or not a regular file: #{archive_path}"
    elsif Digest::SHA256.file(archive_path).hexdigest != expected_sha
      errors << "release archive bytes do not match releaseBinding #{name} sha256"
    end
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
