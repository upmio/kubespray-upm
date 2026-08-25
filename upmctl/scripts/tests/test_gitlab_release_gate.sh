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
abort "verify release-gate-status must run the source/catalog preflight" unless gate_commands.include?("make release-gate-status")
abort "verify release-gate-status cannot require archive binding before package stage" if gate_commands.any? { |command| command.include?("REQUIRE_COMPLETE") || command.include?("--checksums") }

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
require "digest"
require "yaml"

fixture_dir = ARGV.fetch(0)
expected_commit = ARGV.fetch(1)
test_run_rel = ARGV.fetch(2)
test_run_path = ARGV.fetch(3)
upmctl_archive = "upmctl_0.1.2_linux_amd64.tar.gz"
bootstrap_archive = "kubespray-upm-bootstrap_0.1.2_linux_amd64.tar.gz"
dist_dir = File.join(fixture_dir, "dist")
Dir.mkdir(dist_dir)
File.binwrite(File.join(dist_dir, upmctl_archive), "fixture upmctl archive\n")
File.binwrite(File.join(dist_dir, bootstrap_archive), "fixture bootstrap archive\n")
tested_sha = Digest::SHA256.file(File.join(dist_dir, upmctl_archive)).hexdigest
bootstrap_sha = Digest::SHA256.file(File.join(dist_dir, bootstrap_archive)).hexdigest
File.write(
  File.join(dist_dir, "SHA256SUMS"),
  "#{bootstrap_sha}  #{bootstrap_archive}\n#{tested_sha}  #{upmctl_archive}\n",
)
catalog = {
  "policy" => {
    "passRequires" => %w[
      localEvidence
      matchingScopeRealEvidence
      noUnexplainedSnapshotChange
      noSecretsInCommittedArtifacts
    ],
  },
  "groups" => {
    "G0" => "VERIFIED_READ_ONLY",
    "G1" => "VERIFIED_READ_ONLY",
    "G2" => "VERIFIED_READ_ONLY",
    "G3" => "VERIFIED_READ_ONLY",
    "G4" => "VERIFIED_REAL_E2E",
    "G5" => "VERIFIED_REAL_E2E",
    "G6" => "VERIFIED_REAL_E2E",
    "G7" => "VERIFIED_READ_ONLY",
    "G8" => "REFUSAL_ONLY",
  }.map do |group_id, status|
    {
      "id" => group_id,
      "defaultStatus" => status,
      "cases" => [{
        "id" => "#{group_id}-fixture",
        "destructive" => %w[G4 G5 G6].include?(group_id),
        "humanTTY" => %w[G4 G5 G6].include?(group_id),
        "requiresApproval" => %w[G4 G5 G6].include?(group_id),
        "approvalEvidenceMode" => %w[G4 G5 G6].include?(group_id) ? "human-local-tty" : nil,
      }],
    }
  end,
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
        "testedArtifacts" => {
          "upmctlLinuxAmd64Archive" => {
            "archive" => upmctl_archive,
            "version" => "0.1.2",
            "sha256" => tested_sha,
            "sourceCommit" => expected_commit,
          },
          "bootstrapLinuxAmd64Archive" => {
            "archive" => bootstrap_archive,
            "version" => "0.1.2",
            "sha256" => bootstrap_sha,
            "sourceCommit" => expected_commit,
          },
        },
        "testRun" => test_run_rel,
        "platform" => "linux/amd64",
        "validationTier" => "rocky9-e2e-candidate",
        "status" => "VERIFIED_REAL_E2E",
        "releaseInputPaths" => %w[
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
        ],
      },
    },
  },
}
File.write(
  test_run_path,
  <<~EVIDENCE,
    upmctlLinuxAmd64Archive: #{upmctl_archive}
    upmctlLinuxAmd64Version: 0.1.2
    upmctlLinuxAmd64Sha256: #{tested_sha}
    upmctlLinuxAmd64Commit: #{expected_commit}
    bootstrapLinuxAmd64Archive: #{bootstrap_archive}
    bootstrapLinuxAmd64Version: 0.1.2
    bootstrapLinuxAmd64Sha256: #{bootstrap_sha}
    bootstrapLinuxAmd64Commit: #{expected_commit}
  EVIDENCE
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
  "binary-only-binding" => lambda do |value|
    binding = value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
    binding.delete("testedArtifacts")
    binding["testedBinaryVersion"] = "0.1.2"
    binding["testedBinarySha256"] = tested_sha
    binding["testedSourceCommit"] = expected_commit
  end,
  "missing-upmctl-archive-sha" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("upmctlLinuxAmd64Archive").delete("sha256")
  end,
  "missing-bootstrap-archive-sha" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("bootstrapLinuxAmd64Archive").delete("sha256")
  end,
  "missing-bootstrap-archive-commit" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("bootstrapLinuxAmd64Archive").delete("sourceCommit")
  end,
  "malformed-bootstrap-archive-commit" => lambda do |value|
    artifacts = value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts")
    artifacts.fetch("upmctlLinuxAmd64Archive")["sourceCommit"] = 12
    artifacts.fetch("bootstrapLinuxAmd64Archive")["sourceCommit"] = 12
  end,
  "archive-digest-not-in-checksums" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("upmctlLinuxAmd64Archive")["sha256"] = "c" * 64
  end,
  "ci-prefixed-artifact-version" => lambda do |value|
    artifact = value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("upmctlLinuxAmd64Archive")
    artifact["version"] = "0.1.2-ci.58"
    artifact["archive"] = "upmctl_0.1.2-ci.58_linux_amd64.tar.gz"
  end,
  "missing-policy-requirement" => lambda do |value|
    value.fetch("policy").fetch("passRequires").delete("matchingScopeRealEvidence")
  end,
  "runtime-drift" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
      .fetch("testedArtifacts").fetch("upmctlLinuxAmd64Archive")["sourceCommit"] =
      "83f23da16314ed6c2ef183f64de07408e5a957bf"
  end,
  "pending-current-case" => lambda do |value|
    group = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G6" }
    group.fetch("cases").first["status"] = "PENDING_AUTHORIZED_E2E"
  end,
  "test-auto-destructive-case" => lambda do |value|
    group = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G4" }
    group.fetch("cases").first["approvalEvidenceMode"] = "test-auto"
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
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null

set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted archive bindings without the actual SHA256SUMS (exit=$incomplete_status)" >&2
	exit 1
}

for case_name in blocked unknown-status missing-group empty-statuses \
	missing-real-evidence binary-only-binding missing-upmctl-archive-sha \
	missing-bootstrap-archive-sha missing-bootstrap-archive-commit \
	malformed-bootstrap-archive-commit \
	archive-digest-not-in-checksums ci-prefixed-artifact-version \
	missing-policy-requirement runtime-drift pending-current-case \
	test-auto-destructive-case; do
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/$case_name.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted $case_name evidence (exit=$incomplete_status)" >&2
		exit 1
	}
done

set +e
checksum_mismatch_output=$("$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/archive-digest-not-in-checksums.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--expected-version 0.1.2 --expected-commit "$expected_commit" 2>&1)
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate returned an unexpected status for a catalog/SHA256SUMS mismatch (exit=$incomplete_status)" >&2
	exit 1
}
case "$checksum_mismatch_output" in
	*"sha256 does not match SHA256SUMS"*) ;;
	*) echo "complete release gate did not report the catalog/SHA256SUMS mismatch" >&2; exit 1 ;;
esac

cp "$fixture_test_run" "$fixture_dir/test-run.complete"
grep -v '^bootstrapLinuxAmd64Commit:' "$fixture_dir/test-run.complete" >"$fixture_test_run"
set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted a testRun without the bootstrap commit binding (exit=$incomplete_status)" >&2
	exit 1
}
cp "$fixture_dir/test-run.complete" "$fixture_test_run"

upmctl_archive_path="$fixture_dir/dist/upmctl_0.1.2_linux_amd64.tar.gz"
cp "$upmctl_archive_path" "$fixture_dir/upmctl-archive.complete"
printf '%s\n' tampered >>"$upmctl_archive_path"
set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--expected-version 0.1.2 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted archive bytes that differ from SHA256SUMS (exit=$incomplete_status)" >&2
	exit 1
}
cp "$fixture_dir/upmctl-archive.complete" "$upmctl_archive_path"

CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG=upmctl-v0.1.2 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" >/dev/null
CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG= UPMCTL_RELEASE_VERSION=0.1.2 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" >/dev/null
