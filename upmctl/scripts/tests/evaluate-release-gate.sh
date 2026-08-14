#!/bin/sh
# Evaluate the latest status recorded in upmctl/doc/release-test-catalog.yaml.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
catalog=$project_dir/doc/release-test-catalog.yaml
require_complete=false
expected_version=
expected_commit=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--catalog) [ "$#" -ge 2 ] || { echo "--catalog requires a path" >&2; exit 2; }; catalog=$2; shift 2 ;;
	--require-complete) require_complete=true; shift ;;
	--expected-version) [ "$#" -ge 2 ] || { echo "--expected-version requires a value" >&2; exit 2; }; expected_version=$2; shift 2 ;;
	--expected-commit) [ "$#" -ge 2 ] || { echo "--expected-commit requires a value" >&2; exit 2; }; expected_commit=$2; shift 2 ;;
	-h|--help) printf '%s\n' 'Usage: evaluate-release-gate.sh [--catalog PATH] [--require-complete] [--expected-version VERSION] [--expected-commit COMMIT]'; exit 0 ;;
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
ruby - "$catalog" "$require_complete" "$expected_version" "$expected_commit" "$repo_dir" <<'RUBY'
require "yaml"

catalog = YAML.load_file(ARGV.fetch(0))
require_complete = ARGV.fetch(1) == "true"
expected_version = ARGV.fetch(2)
expected_commit = ARGV.fetch(3)
repo_dir = ARGV.fetch(4)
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

runtime_paths = %w[
  upmctl/.go-version
  upmctl/go.mod
  upmctl/go.sum
  upmctl/cmd
  upmctl/internal
  upmctl/vendor
  vagrant_setup_scripts/libvirt_kubespray_setup.sh
  vagrant_setup_scripts/upm_setup.sh
  vagrant_setup_scripts/Vagrantfile
  vagrant_setup_scripts/vagrant-config
]
binding = catalog.dig("latestRun", "realEvidence", "releaseBinding")
unless binding.is_a?(Hash)
  errors << "latestRun.realEvidence.releaseBinding is required"
  binding = {}
end

release_version = binding["releaseVersion"]
tested_version = binding["testedBinaryVersion"]
tested_sha = binding["testedBinarySha256"]
tested_commit = binding["testedSourceCommit"]
test_run = binding["testRun"]
puts "release-binding version=#{release_version || 'missing'} testedCommit=#{tested_commit || 'missing'} expectedCommit=#{expected_commit.empty? ? 'missing' : expected_commit}"

errors << "releaseBinding.releaseVersion must be semver" unless release_version.is_a?(String) && release_version.match?(/\A[0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?\z/)
errors << "releaseBinding.testedBinaryVersion must bind releaseVersion" unless tested_version.is_a?(String) && release_version.is_a?(String) && (tested_version == release_version || tested_version.start_with?("#{release_version}-"))
errors << "releaseBinding.testedBinarySha256 must be 64 lowercase hex" unless tested_sha.is_a?(String) && tested_sha.match?(/\A[0-9a-f]{64}\z/)
errors << "releaseBinding.testedSourceCommit must be 40 lowercase hex" unless tested_commit.is_a?(String) && tested_commit.match?(/\A[0-9a-f]{40}\z/)
errors << "releaseBinding.status must be VERIFIED_REAL_E2E" unless binding["status"] == "VERIFIED_REAL_E2E"
errors << "releaseBinding.platform must be linux/amd64" unless binding["platform"] == "linux/amd64"
errors << "releaseBinding.validationTier must be rocky9-e2e-candidate" unless binding["validationTier"] == "rocky9-e2e-candidate"
errors << "releaseBinding.runtimePaths do not match the enforced runtime scope" unless binding["runtimePaths"] == runtime_paths

if test_run.is_a?(String) && test_run.start_with?("upmctl/doc/") && !test_run.include?("..")
  test_run_path = File.join(repo_dir, test_run)
  if File.file?(test_run_path)
    contents = File.read(test_run_path)
    [tested_version, tested_sha, tested_commit].compact.each do |value|
      errors << "releaseBinding testRun does not contain #{value}" unless contents.include?(value)
    end
  else
    errors << "releaseBinding testRun does not exist: #{test_run}"
  end
else
  errors << "releaseBinding.testRun must be a safe upmctl/doc path"
end

errors << "expected release version is required" if expected_version.empty?
errors << "expected release commit must be 40 lowercase hex" unless expected_commit.match?(/\A[0-9a-f]{40}\z/)
if !expected_version.empty? && release_version.is_a?(String) && release_version != expected_version
  errors << "releaseBinding version #{release_version} does not match expected #{expected_version}"
end

if tested_commit.is_a?(String) && tested_commit.match?(/\A[0-9a-f]{40}\z/) && expected_commit.match?(/\A[0-9a-f]{40}\z/)
  commit_exists = system("git", "-C", repo_dir, "cat-file", "-e", "#{tested_commit}^{commit}", out: File::NULL, err: File::NULL)
  expected_exists = system("git", "-C", repo_dir, "cat-file", "-e", "#{expected_commit}^{commit}", out: File::NULL, err: File::NULL)
  if !commit_exists || !expected_exists
    errors << "releaseBinding tested/expected commit is unavailable in this checkout"
  elsif !system("git", "-C", repo_dir, "merge-base", "--is-ancestor", tested_commit, expected_commit, out: File::NULL, err: File::NULL)
    errors << "testedSourceCommit is not an ancestor of expected commit"
  elsif !system("git", "-C", repo_dir, "diff", "--quiet", "#{tested_commit}..#{expected_commit}", "--", *runtime_paths, out: File::NULL, err: File::NULL)
    errors << "runtime scope changed after testedSourceCommit"
  end
end

errors << "latestRun.verdict must be PASS" unless run["verdict"] == "PASS"
if require_complete && !errors.empty?
  warn "release gate is not complete: #{errors.join('; ')}"
  exit 3
end
RUBY
