#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
ci_file=${1:-"$project_dir/ci/gitlab-ci.yml"}

ruby - "$ci_file" <<'RUBY'
require "yaml"

path = ARGV.fetch(0)
config = YAML.safe_load(File.read(path), aliases: true)
gate = config.fetch("release-gate-status")
gate_commands = gate.fetch("script")
abort "release-gate-status must require complete release evidence" unless gate_commands.include?("make release-gate-status REQUIRE_COMPLETE=1")

release = config.fetch("gitlab-release")
abort "gitlab-release must use complete history for ancestry validation" unless release.dig("variables", "GIT_DEPTH") == "0"
release_commands = release.fetch("script")
abort "gitlab-release must fetch the default branch" unless release_commands.include?('git fetch --no-tags origin "$CI_DEFAULT_BRANCH"')
abort "gitlab-release must require the tag commit on the default branch" unless release_commands.include?('git merge-base --is-ancestor "$CI_COMMIT_SHA" FETCH_HEAD')
needs = release.fetch("needs")
needed_jobs = needs.map { |entry| entry.is_a?(Hash) ? entry.fetch("job") : entry }
verify_jobs = config.each_with_object([]) do |(name, value), jobs|
  jobs << name if value.is_a?(Hash) && value["stage"] == "verify"
end
missing = verify_jobs - needed_jobs
abort "gitlab-release does not require verify jobs: #{missing.join(', ')}" unless missing.empty?

candidate = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "gitlab-release must consume release-candidate artifacts" unless candidate && candidate["artifacts"] == true

deploy = config.fetch("deploy-test-artifact")
deploy_needs = deploy.fetch("needs")
deploy_candidate = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "deploy-test-artifact must consume the release-candidate artifact" unless deploy_candidate && deploy_candidate["artifacts"] == true
deploy_jobs = deploy_needs.map { |entry| entry.is_a?(Hash) ? entry.fetch("job") : entry }
deploy_missing = verify_jobs - deploy_jobs
abort "deploy-test-artifact does not require verify jobs: #{deploy_missing.join(', ')}" unless deploy_missing.empty?
deploy_release = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "gitlab-release" }
abort "deploy-test-artifact must wait for tag publication when present" unless deploy_release && deploy_release["optional"] == true

delivery_commands = config.fetch("delivery-fixtures").fetch("script")
abort "delivery-fixtures must run bootstrap release packaging tests" unless delivery_commands.any? { |command| command.include?("test-release-packaging") }

puts "GitLab release gate valid: #{verify_jobs.length} verify jobs and release artifact CD"
RUBY

complete_command=$(make -s -C "$project_dir" -n release-gate-status REQUIRE_COMPLETE=1)
case "$complete_command" in
	*"evaluate-release-gate.sh --require-complete"*) ;;
	*) echo "release-gate-status does not forward REQUIRE_COMPLETE=1" >&2; exit 1 ;;
esac
case "$complete_command" in
	*"--expected-version '0.1.2'"*"--expected-commit '"*) ;;
	*) echo "release-gate-status does not bind the expected version and commit" >&2; exit 1 ;;
esac

fixture_dir=$(mktemp -d)
fixture_test_run=$(mktemp "$project_dir/doc/.release-gate-fixture.XXXXXX")
trap 'rm -rf "$fixture_dir"; rm -f "$fixture_test_run"' EXIT HUP INT TERM
expected_commit=$(git -C "$project_dir/.." rev-parse HEAD)
test_run_rel="upmctl/doc/$(basename "$fixture_test_run")"
ruby - "$fixture_dir" "$expected_commit" "$test_run_rel" "$fixture_test_run" <<'RUBY'
require "yaml"

fixture_dir = ARGV.fetch(0)
expected_commit = ARGV.fetch(1)
test_run_rel = ARGV.fetch(2)
test_run_path = ARGV.fetch(3)
tested_sha = "a" * 64
catalog = {
  "policy" => {
    "passRequires" => %w[
      localEvidence
      matchingScopeRealEvidence
      noUnexplainedSnapshotChange
      noSecretsInCommittedArtifacts
    ],
  },
  "latestRun" => {
    "runId" => "release-gate-fixture-v0.1.2",
    "verdict" => "PASS",
    "groupStatus" => {
      "G0" => "VERIFIED_READ_ONLY",
      "G1" => "VERIFIED_READ_ONLY",
      "G2" => "VERIFIED_READ_ONLY",
      "G3" => "VERIFIED_READ_ONLY",
      "G4" => "VERIFIED_REAL_E2E",
      "G5" => "VERIFIED_REAL_E2E",
      "G6" => "VERIFIED_REAL_E2E",
      "G7" => "VERIFIED_READ_ONLY",
      "G8" => "REFUSAL_ONLY",
    },
    "realEvidence" => {
      "releaseBinding" => {
        "releaseVersion" => "0.1.2",
        "testedBinaryVersion" => "0.1.2",
        "testedBinarySha256" => tested_sha,
        "testedSourceCommit" => expected_commit,
        "testRun" => test_run_rel,
        "platform" => "linux/amd64",
        "validationTier" => "rocky9-e2e-candidate",
        "status" => "VERIFIED_REAL_E2E",
        "runtimePaths" => %w[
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
        ],
      },
    },
  },
}
File.write(
  test_run_path,
  "version=0.1.2\nsha256=#{tested_sha}\ncommit=#{expected_commit}\n",
)
File.write(File.join(fixture_dir, "passing.yaml"), YAML.dump(catalog))
mutations = {
  "blocked" => lambda do |value|
    value.fetch("latestRun")["verdict"] = "NOT_RELEASE_READY"
    value.fetch("latestRun").fetch("groupStatus")["G4"] = "BLOCKED"
  end,
  "unknown-status" => lambda do |value|
    value.fetch("latestRun").fetch("groupStatus")["G4"] = "TYPO_PASS"
  end,
  "missing-group" => lambda do |value|
    value.fetch("latestRun").fetch("groupStatus").delete("G8")
  end,
  "empty-statuses" => lambda do |value|
    value.fetch("latestRun")["groupStatus"] = {}
  end,
  "missing-real-evidence" => lambda do |value|
    value.fetch("latestRun").delete("realEvidence")
  end,
  "missing-tested-version" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding").delete("testedBinaryVersion")
  end,
  "missing-tested-sha" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding").delete("testedBinarySha256")
  end,
  "missing-tested-commit" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding").delete("testedSourceCommit")
  end,
  "missing-policy-requirement" => lambda do |value|
    value.fetch("policy").fetch("passRequires").delete("matchingScopeRealEvidence")
  end,
  "runtime-drift" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")["testedSourceCommit"] =
      "83f23da16314ed6c2ef183f64de07408e5a957bf"
  end,
}
mutations.each do |name, mutate|
  value = Marshal.load(Marshal.dump(catalog))
  mutate.call(value)
  File.write(File.join(fixture_dir, "#{name}.yaml"), YAML.dump(value))
end
RUBY

"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null

for case_name in blocked unknown-status missing-group empty-statuses \
	missing-real-evidence missing-tested-version missing-tested-sha \
	missing-tested-commit missing-policy-requirement runtime-drift; do
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/$case_name.yaml" --require-complete \
		--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted $case_name evidence (exit=$incomplete_status)" >&2
		exit 1
	}
done

CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG=upmctl-v0.1.2 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete >/dev/null
CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG= UPMCTL_RELEASE_VERSION=0.1.2 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete >/dev/null
