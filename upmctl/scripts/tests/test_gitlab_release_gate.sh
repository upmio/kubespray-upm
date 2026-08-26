#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
ci_file=${1:-"$project_dir/ci/gitlab-ci.yml"}
dispatcher_file=$project_dir/../.gitlab/ci/dispatcher.yml
[ -f "$dispatcher_file" ] || { echo "dispatcher not found: $dispatcher_file" >&2; exit 1; }

ruby - "$ci_file" "$dispatcher_file" <<'RUBY'
require "yaml"

path = ARGV.fetch(0)
config = YAML.safe_load(File.read(path), aliases: true)
dispatcher_path = ARGV.fetch(1)
dispatcher = YAML.safe_load(File.read(dispatcher_path), aliases: true)
abort "dispatcher must define bootstrap-shell" unless dispatcher.fetch("bootstrap-shell").fetch("stage") == "bootstrap"
dispatcher_stages = dispatcher.fetch("stages")
abort "dispatcher must order bootstrap before release" unless
  dispatcher_stages.index("bootstrap") && dispatcher_stages.index("release") &&
    dispatcher_stages.index("bootstrap") < dispatcher_stages.index("release")
abort "formal CI must disable the fixture validator seam" unless config.fetch("default").fetch("before_script").include?("unset UPMCTL_VALIDATOR")
gate = config.fetch("release-gate-status")
gate_commands = gate.fetch("script")
abort "verify release-gate-status must run the source/catalog preflight" unless gate_commands.include?("make release-gate-status")
abort "verify release-gate-status cannot require artifact binding before package stage" if gate_commands.any? { |command| command.include?("REQUIRE_COMPLETE") || command.include?("--checksums") || command.include?("--candidate-manifest") }

artifact_gate_commands = config.fetch("release-artifact-gate").fetch("script")
artifact_evaluator = artifact_gate_commands.find { |command| command.include?("evaluate-release-gate.sh") }
abort "release-artifact-gate must evaluate release evidence" unless artifact_evaluator
abort "release-artifact-gate must bind the ReleaseCandidate manifest" unless artifact_evaluator.include?("--candidate-manifest dist/release-candidate.json")
abort "release-artifact-gate must compare tested R inputs through tag commit E" unless
  artifact_evaluator.include?('--expected-commit "$CI_COMMIT_SHA"') &&
    !artifact_evaluator.include?('--expected-commit "$UPMCTL_RELEASE_SOURCE_COMMIT"')

release = config.fetch("gitlab-release")
abort "gitlab-release must use complete history for ancestry validation" unless release.dig("variables", "GIT_DEPTH") == "0"
release_commands = release.fetch("script")
abort "gitlab-release must fetch the default branch" unless release_commands.include?('git fetch --no-tags origin "$CI_DEFAULT_BRANCH"')
abort "gitlab-release must require the tag commit on the default branch" unless release_commands.include?('git merge-base --is-ancestor "$CI_COMMIT_SHA" FETCH_HEAD')
release_rule = release.fetch("rules").find { |rule| rule.is_a?(Hash) && rule["when"] == "on_success" }
abort "gitlab-release must require a protected tag push pipeline" unless release_rule &&
  release_rule["if"].include?('CI_PIPELINE_SOURCE == "push"') &&
  release_rule["if"].include?('CI_COMMIT_REF_PROTECTED == "true"') &&
  release_rule["if"].include?("CI_COMMIT_TAG")
release_script = release_commands.join("\n")
abort "gitlab-release must refetch and compare the remote annotated tag before publication" unless
  release_script.include?('git fetch --force --no-tags origin "refs/tags/${CI_COMMIT_TAG}:${remote_tag_ref}"') &&
    release_script.include?('git cat-file -t "$remote_tag_ref"') &&
    release_script.include?('git rev-parse "${remote_tag_ref}^{}"')
needs = release.fetch("needs")
needed_jobs = needs.map { |entry| entry.is_a?(Hash) ? entry.fetch("job") : entry }
bootstrap = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "bootstrap-shell" }
abort "gitlab-release must explicitly wait for dispatcher bootstrap-shell" unless
  bootstrap && bootstrap["artifacts"] == false && bootstrap["optional"] != true
verify_jobs = config.each_with_object([]) do |(name, value), jobs|
  jobs << name if value.is_a?(Hash) && value["stage"] == "verify"
end
missing = verify_jobs - needed_jobs
abort "gitlab-release does not require verify jobs: #{missing.join(', ')}" unless missing.empty?

candidate = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "gitlab-release must consume release-candidate artifacts" unless candidate && candidate["artifacts"] == true
%w[build-linux-amd64 deploy-test-artifact cd-real-environment].each do |required_job|
  dependency = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == required_job }
  abort "gitlab-release must wait for #{required_job}" unless dependency && dependency["optional"] != true
end
stages = config.fetch("stages")
release_stage = stages.index(release.fetch("stage"))
deploy_stage = stages.index(config.fetch("deploy-test-artifact").fetch("stage"))
cd_stage = stages.index(config.fetch("cd-real-environment").fetch("stage"))
abort "gitlab-release must run after deploy-test-artifact" unless release_stage && deploy_stage && release_stage > deploy_stage
abort "gitlab-release must run after cd-real-environment" unless release_stage && cd_stage && release_stage > cd_stage

deploy = config.fetch("deploy-test-artifact")
deploy_needs = deploy.fetch("needs")
deploy_candidate = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "deploy-test-artifact must consume the release-candidate artifact" unless deploy_candidate && deploy_candidate["artifacts"] == true
deploy_commands = deploy.fetch("script").join("\n")
abort "deploy-test-artifact must persist candidate identity" unless deploy_commands.include?('--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"') && deploy_commands.include?('--checksums-sha256 "$UPMCTL_RELEASE_CHECKSUMS_SHA256"')
deploy_jobs = deploy_needs.map { |entry| entry.is_a?(Hash) ? entry.fetch("job") : entry }
deploy_missing = verify_jobs - deploy_jobs
abort "deploy-test-artifact does not require verify jobs: #{deploy_missing.join(', ')}" unless deploy_missing.empty?
deploy_release = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "gitlab-release" }
abort "deploy-test-artifact must run before publication" if deploy_release
deploy_build = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "build-linux-amd64" }
abort "deploy-test-artifact must wait for the linux amd64 smoke build" unless deploy_build && deploy_build["optional"] != true
deploy_gate = deploy_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-artifact-gate" }
abort "deploy-test-artifact must wait for the tag artifact gate when present" unless deploy_gate && deploy_gate["optional"] == true

blocking_tag_manual = lambda do |job|
  job.fetch("rules").any? do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?("CI_COMMIT_TAG") &&
      rule["when"] == "manual" && rule["allow_failure"] == false
  end
end
abort "tag deployment must remain a blocking manual gate" unless blocking_tag_manual.call(deploy)
abort "tag read-only CD must remain a blocking manual gate" unless blocking_tag_manual.call(config.fetch("cd-real-environment"))

protected_web_excluded_first = lambda do |job|
  rules = job.fetch("rules")
  exclusion = rules.find_index do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "web"') &&
      rule["if"].to_s.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
      rule["if"].to_s.include?('CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH') && rule["when"] == "never"
  end
  tag_gate = rules.find_index { |rule| rule.is_a?(Hash) && rule["if"].to_s.include?("CI_COMMIT_TAG") }
  exclusion && tag_gate && exclusion < tag_gate
end
abort "evidence Web pipeline must exclude ordinary deployment before tag rules" unless protected_web_excluded_first.call(deploy)
abort "evidence Web pipeline must exclude ordinary CD before tag rules" unless protected_web_excluded_first.call(config.fetch("cd-real-environment"))

dotenv_authority_names = %w[
  UPMCTL_CANDIDATE_BINARY
  UPMCTL_CANDIDATE_SHA256
  UPMCTL_CANDIDATE_COMMIT
  UPMCTL_CANDIDATE_VERSION
  UPMCTL_RELEASE_CANDIDATE_ID
  UPMCTL_RELEASE_CHECKSUMS_SHA256
]
validate_cd_binding = lambda do |job_name, deployment_job, candidate_job|
  job = config.fetch(job_name)
  needs = job.fetch("needs")
  deployment_need = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == deployment_job }
  candidate_need = needs.find { |entry| entry.is_a?(Hash) && entry["job"] == candidate_job }
  abort "#{job_name} must consume deployment.json from #{deployment_job}" unless deployment_need && deployment_need["artifacts"] == true
  abort "#{job_name} must directly consume immutable ReleaseCandidate artifacts from #{candidate_job}" unless candidate_need && candidate_need["artifacts"] == true

  commands = job.fetch("script").join("\n")
  required_fragments = [
    "deployment.json",
    "release-candidate.rb verify dist/release-candidate.json dist",
    "manifest = parse_strict_json(manifest_path, \"ReleaseCandidate\")",
    "deployment = parse_strict_json(deployment_path, \"deployment manifest\")",
    "reject_duplicate_json_keys!",
    "Digest::SHA256.file(checksums_path).hexdigest",
    "Digest::SHA256.file(binary).hexdigest",
    'deployment[field] == value',
    'deployment.fetch("sha256")',
    '--expected-commit "$candidate_commit"',
    '--expected-version "$candidate_version"',
    '--expected-sha256 "$candidate_sha"',
    '--candidate-id "$candidate_id"',
    '--checksums-sha256 "$checksums_sha"',
  ]
  missing_fragments = required_fragments.reject { |fragment| commands.include?(fragment) }
  abort "#{job_name} does not strictly bind deployment.json to ReleaseCandidate and actual bytes: #{missing_fragments.join(', ')}" unless missing_fragments.empty?
  inherited_authority = dotenv_authority_names.select { |name| commands.include?(name) }
  abort "#{job_name} trusts dotenv authority fields: #{inherited_authority.join(', ')}" unless inherited_authority.empty?
  commands
end

ordinary_cd_commands = validate_cd_binding.call(
  "cd-real-environment",
  "deploy-test-artifact",
  "release-candidate",
)

evidence_deploy = config.fetch("deploy-release-evidence-candidate")
evidence_deploy_jobs = evidence_deploy.fetch("needs").map { |entry| entry.is_a?(Hash) ? entry.fetch("job") : entry }
abort "dedicated evidence deployment must consume only the evidence candidate" unless evidence_deploy_jobs == ["release-evidence-candidate"]
evidence_cd = config.fetch("cd-release-evidence-environment")
abort "dedicated evidence CD must be read-only" unless evidence_cd.fetch("script").any? { |command| command.include?("cd-real-environment.sh") }
evidence_deploy_commands = evidence_deploy.fetch("script").join("\n")
abort "dedicated evidence deployment must persist candidate identity" unless evidence_deploy_commands.include?('--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"') && evidence_deploy_commands.include?('--checksums-sha256 "$UPMCTL_RELEASE_CHECKSUMS_SHA256"')
evidence_cd_commands = validate_cd_binding.call(
  "cd-release-evidence-environment",
  "deploy-release-evidence-candidate",
  "release-evidence-candidate",
)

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
	*"--expected-version '0.1.3'"*"--expected-commit '"*) ;;
	*) echo "release-gate-status does not bind the expected version and commit" >&2; exit 1 ;;
esac

evaluator=$project_dir/scripts/tests/evaluate-release-gate.sh
grep -F 'File.expand_path("upmctl/scripts/release-candidate.rb", repo_dir)' "$evaluator" >/dev/null || {
	echo "release evaluator does not use the fixed repository candidate verifier" >&2
	exit 1
}
grep -F 'RbConfig.ruby' "$evaluator" >/dev/null || {
	echo "release evaluator does not invoke the candidate verifier with its current Ruby" >&2
	exit 1
}
grep -F 'unsetenv_others: true' "$evaluator" >/dev/null || {
	echo "release evaluator candidate verifier call inherits an environment seam" >&2
	exit 1
}
if grep -F 'canonical_body' "$evaluator" >/dev/null || grep -F 'JSON.generate(body)' "$evaluator" >/dev/null; then
	echo "release evaluator duplicates the ReleaseCandidate identity algorithm" >&2
	exit 1
fi

fixture_dir=$(mktemp -d)
fixture_test_run=$(mktemp "$project_dir/doc/.release-gate-fixture.XXXXXX")
trap 'rm -rf "$fixture_dir"; rm -f "$fixture_test_run"' EXIT HUP INT TERM
expected_commit=$(git -C "$project_dir/.." rev-parse HEAD)
test_run_rel="upmctl/doc/$(basename "$fixture_test_run")"
ruby - "$fixture_dir" "$expected_commit" "$test_run_rel" "$fixture_test_run" \
	"$project_dir/scripts/release-candidate.rb" <<'RUBY'
require "digest"
require "json"
require "time"
require "yaml"

fixture_dir = ARGV.fetch(0)
expected_commit = ARGV.fetch(1)
test_run_rel = ARGV.fetch(2)
test_run_path = ARGV.fetch(3)
candidate_script = ARGV.fetch(4)
version = "0.1.3"
upmctl_archive = "upmctl_#{version}_linux_amd64.tar.gz"
bootstrap_archive = "kubespray-upm-bootstrap_#{version}_linux_amd64.tar.gz"
darwin_archive = "upmctl_#{version}_darwin_arm64.tar.gz"
linux_arm64_archive = "upmctl_#{version}_linux_arm64.tar.gz"
dist_dir = File.join(fixture_dir, "dist")
Dir.mkdir(dist_dir)
File.binwrite(File.join(dist_dir, upmctl_archive), "fixture upmctl archive\n")
File.binwrite(File.join(dist_dir, bootstrap_archive), "fixture bootstrap archive\n")
File.binwrite(File.join(dist_dir, darwin_archive), "fixture darwin arm64 archive\n")
File.binwrite(File.join(dist_dir, linux_arm64_archive), "fixture linux arm64 archive\n")
tested_sha = Digest::SHA256.file(File.join(dist_dir, upmctl_archive)).hexdigest
bootstrap_sha = Digest::SHA256.file(File.join(dist_dir, bootstrap_archive)).hexdigest
darwin_sha = Digest::SHA256.file(File.join(dist_dir, darwin_archive)).hexdigest
linux_arm64_sha = Digest::SHA256.file(File.join(dist_dir, linux_arm64_archive)).hexdigest
File.write(
  File.join(dist_dir, "SHA256SUMS"),
  <<~CHECKSUMS,
    #{bootstrap_sha}  #{bootstrap_archive}
    #{darwin_sha}  #{darwin_archive}
    #{tested_sha}  #{upmctl_archive}
    #{linux_arm64_sha}  #{linux_arm64_archive}
  CHECKSUMS
)
unless system(candidate_script, "write", dist_dir, version, expected_commit, out: File::NULL)
  abort "release-candidate.rb could not create the passing gate fixture"
end
release_candidate = JSON.parse(File.binread(File.join(dist_dir, "release-candidate.json")))
candidate_id = release_candidate.fetch("candidateId")
checksums_sha = release_candidate.fetch("checksums").fetch("sha256")
tested_artifacts = release_candidate.fetch("artifacts")
legacy_identity = [
  "version=#{version}",
  "sourceCommit=#{expected_commit}",
  "checksumsSha256=#{checksums_sha}",
  *tested_artifacts.sort.map { |name, value| "#{name}=#{value.fetch('sha256')}" },
].join("\n") + "\n"
legacy_candidate_id = "sha256:#{Digest::SHA256.hexdigest(legacy_identity)}"
abort "legacy and canonical candidate IDs unexpectedly match" if legacy_candidate_id == candidate_id

case_ids_by_group = {
  "G4" => %w[G4-001 G4-002 G4-003],
  "G5" => %w[G5-001 G5-002 G5-003 G5-004],
  "G6" => %w[G6-001 G6-002 G6-004],
}
corrective_levels = {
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
    destructive = %w[G4 G5 G6].include?(group_id)
    case_ids = case_ids_by_group.fetch(group_id, ["#{group_id}-fixture"])
    {
      "id" => group_id,
      "defaultStatus" => status,
      "cases" => case_ids.map do |case_id|
        {
          "id" => case_id,
          "level" => corrective_levels.fetch(case_id, "FIXTURE"),
          "status" => status,
          "destructive" => destructive,
          "humanTTY" => destructive,
          "requiresApproval" => destructive,
          "approvalEvidenceMode" => destructive ? "human-local-tty" : nil,
          "evidenceRef" => destructive ? test_run_rel : nil,
        }
      end,
    }
  end,
  "latestRun" => {
    "runId" => "release-gate-fixture-v0.1.3",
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
        "candidateId" => candidate_id,
        "checksumsSha256" => checksums_sha,
        "releaseVersion" => version,
        "testedArtifacts" => tested_artifacts,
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
        ],
      },
    },
  },
}

def evidence_hex(value)
  format("%064x", value)
end

def vector_evidence(vector, sequence, fault: false)
  offset = sequence * 16
  approval_hex = evidence_hex(offset + 3)
  claim_hex = evidence_hex(offset + 4)
  postcondition_status, verify_status, report_complete = case vector
  when "cluster.destroy"
    ["DESTROYED", "BLOCKED", false]
  when "vm.stop", "cluster.stop"
    ["STOPPED", "BLOCKED", false]
  else
    ["ACTIVE_HEALTH_VERIFIED", "VERIFIED", true]
  end
  evidence = {
    "vector" => vector,
    "planId" => "plan-#{evidence_hex(offset + 1)}",
    "planDigest" => "sha256:#{evidence_hex(offset + 2)}",
    "approvalId" => "approval-#{approval_hex}",
    "approvalDigest" => "sha256:#{approval_hex}",
    "approvalSource" => "human-cli",
    "approvalAuthMethod" => "interactive-tty",
    "humanPresenceMethod" => "typed-challenge",
    "preflightStatus" => "PASSED",
    "applyDecision" => "READY",
    "executionAvailable" => true,
    "preflightEvidenceSha256" => evidence_hex(offset + 5),
    "applyExitCode" => 0,
    "claimId" => "claim-#{claim_hex}",
    "claimDigest" => "sha256:#{claim_hex}",
    "operationId" => "operation-#{evidence_hex(offset + 6)}",
    "operationDigest" => "sha256:#{evidence_hex(offset + 7)}",
    "operationStatus" => "SUCCEEDED",
    "operationPhase" => "TERMINAL",
    "journalIntegrity" => "VALID",
    "journalHeadDigest" => "sha256:#{evidence_hex(offset + 8)}",
    "postconditionKind" => postcondition_status,
    "verifyStatus" => verify_status,
    "reportComplete" => report_complete,
    "evidenceManifestSha256" => evidence_hex(offset + 9),
    "evidenceTrust" => "HUMAN_REVIEWED_PRIVATE_EVIDENCE",
    "reviewer" => "release-reviewer-01",
    "verifiedAt" => Time.utc(2026, 8, 25, 0, 0, sequence).iso8601,
  }
  if fault
    receipt_set_sha = evidence_hex(offset + 10)
    evidence["faultExitCode"] = 86
    evidence["mutationReceiptSetBeforeSha256"] = receipt_set_sha
    evidence["mutationReceiptSetAfterSha256"] = receipt_set_sha
    evidence["mutationReceiptCount"] = 3
  end
  evidence
end

case_vectors = {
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
sequence = 0
case_evidence = {
  "apiVersion" => "upmctl.release/evidence/v1alpha1",
  "candidateId" => candidate_id,
  "cases" => case_vectors.to_h do |case_id, vectors|
    [case_id, vectors.map do |vector|
      sequence += 1
      vector_evidence(vector, sequence, fault: case_id == "G6-004")
    end]
  end,
  "coverage" => {
    "G5-003" => {
      "kind" => "shared-execution-alias",
      "sourceCaseId" => "G5-004",
      "vectors" => ["cluster.stop", "cluster.start", "cluster.restart"],
    },
  },
}

test_run_metadata = <<~EVIDENCE
  releaseCandidateId: #{candidate_id}
  releaseCandidateVersion: #{version}
  releaseCandidateSourceCommit: #{expected_commit}
  releaseCandidateChecksumsSha256: #{checksums_sha}
  upmctlLinuxAmd64Archive: #{upmctl_archive}
  upmctlLinuxAmd64Version: #{version}
  upmctlLinuxAmd64Sha256: #{tested_sha}
  upmctlLinuxAmd64Commit: #{expected_commit}
  bootstrapLinuxAmd64Archive: #{bootstrap_archive}
  bootstrapLinuxAmd64Version: #{version}
  bootstrapLinuxAmd64Sha256: #{bootstrap_sha}
  bootstrapLinuxAmd64Commit: #{expected_commit}
  upmctlTestLinuxAmd64Version: #{version}
  upmctlTestLinuxAmd64Sha256: #{"f" * 64}
  upmctlTestLinuxAmd64Commit: #{expected_commit}
EVIDENCE
test_run_contents = [
  test_run_metadata,
  "<!-- upmctl-release-case-evidence:v1:start -->\n",
  JSON.pretty_generate(case_evidence),
  "\n<!-- upmctl-release-case-evidence:v1:end -->\n",
].join
File.write(test_run_path, test_run_contents)
File.write(File.join(fixture_dir, "passing.yaml"), YAML.dump(catalog))

# Model the superseded v0.1.3 WIP identity algorithm coherently across every
# evidence surface. The evaluator must still reject it because only the
# complete canonical candidate body defines candidateId.
legacy_catalog = Marshal.load(Marshal.dump(catalog))
legacy_catalog.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")["candidateId"] = legacy_candidate_id
File.write(File.join(fixture_dir, "legacy-candidate-id.yaml"), YAML.dump(legacy_catalog))
legacy_candidate = Marshal.load(Marshal.dump(release_candidate))
legacy_candidate["candidateId"] = legacy_candidate_id
File.write(
  File.join(dist_dir, "manifest-legacy-candidate-id.json"),
  JSON.pretty_generate(legacy_candidate) + "\n",
)
File.write(File.join(fixture_dir, "test-run.legacy"), test_run_contents.gsub(candidate_id, legacy_candidate_id))

render_evidence_run = lambda do |json|
  [
    test_run_metadata,
    "<!-- upmctl-release-case-evidence:v1:start -->\n",
    json,
    "\n<!-- upmctl-release-case-evidence:v1:end -->\n",
  ].join
end
evidence_mutations = {
  "missing-g4-case-evidence" => lambda do |value|
    value.fetch("cases").delete("G4-001")
  end,
  "missing-g5-003-coverage" => lambda do |value|
    value.fetch("coverage").delete("G5-003")
  end,
  "wrong-g5-003-source-case" => lambda do |value|
    value.fetch("coverage").fetch("G5-003")["sourceCaseId"] = "G5-002"
  end,
  "missing-approval" => lambda do |value|
    value.fetch("cases").fetch("G5-001").first.delete("approvalId")
  end,
  "non-tty-approval" => lambda do |value|
    value.fetch("cases").fetch("G5-001").first["approvalAuthMethod"] = "test-auto"
  end,
  "approval-id-digest-mismatch" => lambda do |value|
    value.fetch("cases").fetch("G5-001").first["approvalId"] = "approval-#{'a' * 64}"
  end,
  "claim-id-digest-mismatch" => lambda do |value|
    value.fetch("cases").fetch("G5-002").first["claimId"] = "claim-#{'b' * 64}"
  end,
  "preflight-blocked" => lambda do |value|
    value.fetch("cases").fetch("G5-001").first["preflightStatus"] = "BLOCKED"
  end,
  "operation-failed" => lambda do |value|
    value.fetch("cases").fetch("G5-002").first["operationStatus"] = "FAILED"
  end,
  "journal-invalid" => lambda do |value|
    value.fetch("cases").fetch("G5-004").first["journalIntegrity"] = "INVALID"
  end,
  "verify-missing" => lambda do |value|
    value.fetch("cases").fetch("G6-001").first.delete("verifyStatus")
  end,
  "g6-vector-missing" => lambda do |value|
    value.fetch("cases").fetch("G6-004").pop
  end,
  "fault-exit-not-86" => lambda do |value|
    value.fetch("cases").fetch("G6-004").first["faultExitCode"] = 0
  end,
  "mutation-receipt-set-changed" => lambda do |value|
    value.fetch("cases").fetch("G6-004").first["mutationReceiptSetAfterSha256"] = "f" * 64
  end,
  "mutation-receipt-count-not-three" => lambda do |value|
    value.fetch("cases").fetch("G6-004").first["mutationReceiptCount"] = 2
  end,
  "mutation-receipt-set-reused" => lambda do |value|
    vectors = value.fetch("cases").fetch("G6-004")
    reused_sha = vectors.first.fetch("mutationReceiptSetBeforeSha256")
    vectors[1]["mutationReceiptSetBeforeSha256"] = reused_sha
    vectors[1]["mutationReceiptSetAfterSha256"] = reused_sha
  end,
  "duplicate-vector" => lambda do |value|
    vectors = value.fetch("cases").fetch("G5-004")
    vectors << Marshal.load(Marshal.dump(vectors.first))
  end,
  "unexpected-vector-field" => lambda do |value|
    value.fetch("cases").fetch("G6-002").first["unreviewed"] = true
  end,
  "destroy-postcondition-active" => lambda do |value|
    vector = value.fetch("cases").fetch("G5-002").first
    vector["postconditionKind"] = "ACTIVE_HEALTH_VERIFIED"
    vector["verifyStatus"] = "VERIFIED"
    vector["reportComplete"] = true
  end,
  "stop-postcondition-active" => lambda do |value|
    vector = value.fetch("cases").fetch("G5-004").first
    vector["postconditionKind"] = "ACTIVE_HEALTH_VERIFIED"
    vector["verifyStatus"] = "VERIFIED"
    vector["reportComplete"] = true
  end,
  "reused-evidence-manifest-sha" => lambda do |value|
    first = value.fetch("cases").fetch("G5-001").first
    second = value.fetch("cases").fetch("G5-002").first
    second["evidenceManifestSha256"] = first.fetch("evidenceManifestSha256")
  end,
  "unreviewed-private-evidence" => lambda do |value|
    value.fetch("cases").fetch("G6-001").first["evidenceTrust"] = "UNREVIEWED"
  end,
  "missing-reviewer" => lambda do |value|
    value.fetch("cases").fetch("G6-002").first.delete("reviewer")
  end,
  "non-utc-review-time" => lambda do |value|
    value.fetch("cases").fetch("G6-004").first["verifiedAt"] = "2026-08-25T08:00:00+08:00"
  end,
}
evidence_mutations.each do |name, mutate|
  value = Marshal.load(Marshal.dump(case_evidence))
  mutate.call(value)
  File.write(
    File.join(fixture_dir, "test-run-evidence-#{name}"),
    render_evidence_run.call(JSON.pretty_generate(value)),
  )
end

canonical_evidence_json = JSON.pretty_generate(case_evidence)
duplicate_json_variants = {
  "duplicate-root-field" => canonical_evidence_json.sub(
    %Q{  "apiVersion": "upmctl.release/evidence/v1alpha1",\n},
    %Q{  "apiVersion": "upmctl.release/evidence/v1alpha1",\n  "apiVersion": "upmctl.release/evidence/v1alpha1",\n},
  ),
  "duplicate-case-field" => canonical_evidence_json.sub(
    %Q{    "G5-001": [\n},
    %Q{    "G5-001": [],\n    "G5-001": [\n},
  ),
  "duplicate-vector-field" => canonical_evidence_json.sub(
    %Q{        "vector": "cluster.deploy",\n},
    %Q{        "vector": "cluster.deploy",\n        "vector": "cluster.deploy",\n},
  ),
}
duplicate_json_variants.each do |name, json|
  abort "duplicate-key fixture #{name} was not constructed" if json == canonical_evidence_json
  File.write(File.join(fixture_dir, "test-run-evidence-#{name}"), render_evidence_run.call(json))
end
File.write(File.join(fixture_dir, "test-run-evidence-invalid-json"), render_evidence_run.call("{not-json"))
File.write(
  File.join(fixture_dir, "test-run-evidence-duplicate-marker"),
  test_run_contents + render_evidence_run.call(canonical_evidence_json),
)
File.write(
  File.join(fixture_dir, "test-run-evidence-marker-out-of-order"),
  [
    test_run_metadata,
    "<!-- upmctl-release-case-evidence:v1:end -->\n",
    canonical_evidence_json,
    "\n<!-- upmctl-release-case-evidence:v1:start -->\n",
  ].join,
)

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
    binding["testedBinaryVersion"] = version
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
    artifact["version"] = "#{version}-ci.58"
    artifact["archive"] = "upmctl_#{version}-ci.58_linux_amd64.tar.gz"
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
    group = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G5" }
    group.fetch("cases").first["approvalEvidenceMode"] = "test-auto"
  end,
  "missing-candidate-id" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding").delete("candidateId")
  end,
  "malformed-candidate-id" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")["candidateId"] = "sha256:short"
  end,
  "wrong-checksums-sha" => lambda do |value|
    value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")["checksumsSha256"] = "d" * 64
  end,
  "numeric-prerelease-leading-zero" => lambda do |value|
    binding = value.fetch("latestRun").fetch("realEvidence").fetch("releaseBinding")
    invalid_version = "0.1.3-01"
    binding["releaseVersion"] = invalid_version
    binding.fetch("testedArtifacts").each do |name, artifact|
      artifact["version"] = invalid_version
      artifact["archive"] = if name == "upmctlLinuxAmd64Archive"
        "upmctl_#{invalid_version}_linux_amd64.tar.gz"
      else
        "kubespray-upm-bootstrap_#{invalid_version}_linux_amd64.tar.gz"
      end
    end
  end,
  "stale-corrective-evidence-ref" => lambda do |value|
    group = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G6" }
    group.fetch("cases").first["evidenceRef"] = "upmctl/doc/test-run-stale-candidate.md"
  end,
  "missing-corrective-case" => lambda do |value|
    group = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G6" }
    group.fetch("cases").reject! { |test_case| test_case.fetch("id") == "G6-004" }
  end,
  "corrective-case-wrong-group" => lambda do |value|
    g4 = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G4" }
    g5 = value.fetch("groups").find { |candidate| candidate.fetch("id") == "G5" }
    moved = g4.fetch("cases").find { |test_case| test_case.fetch("id") == "G4-001" }
    g4.fetch("cases").delete(moved)
    g5.fetch("cases") << moved
  end,
  "corrective-destructive-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G5-001" }
    test_case["destructive"] = false
  end,
  "corrective-status-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G5-002" }
    test_case["status"] = "VERIFIED_LOCAL"
  end,
  "corrective-level-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G5-004" }
    test_case["level"] = "HOST_SAFE"
  end,
  "corrective-human-tty-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G6-001" }
    test_case["humanTTY"] = false
  end,
  "corrective-approval-requirement-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G6-002" }
    test_case["requiresApproval"] = false
  end,
  "corrective-approval-mode-downgrade" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G6-004" }
    test_case["approvalEvidenceMode"] = "test-auto"
  end,
  "corrective-implicit-status" => lambda do |value|
    test_case = value.fetch("groups").flat_map { |group| group.fetch("cases") }
      .find { |candidate| candidate["id"] == "G5-001" }
    test_case.delete("status")
  end,
}
mutations.each do |name, mutate|
  value = Marshal.load(Marshal.dump(catalog))
  mutate.call(value)
  File.write(File.join(fixture_dir, "#{name}.yaml"), YAML.dump(value))
end

manifest_mutations = {
  "manifest-wrong-candidate-id" => lambda { |value| value["candidateId"] = "sha256:#{'e' * 64}" },
  "manifest-wrong-source-commit" => lambda { |value| value["sourceCommit"] = "#{'a' * 40}" },
  "manifest-wrong-checksums-sha" => lambda { |value| value.fetch("checksums")["sha256"] = "#{'b' * 64}" },
  "manifest-wrong-artifact" => lambda do |value|
    value.fetch("artifacts").fetch("upmctlLinuxAmd64Archive")["sha256"] = "#{'c' * 64}"
  end,
}
manifest_mutations.each do |name, mutate|
  value = Marshal.load(Marshal.dump(release_candidate))
  mutate.call(value)
  File.write(File.join(dist_dir, "#{name}.json"), JSON.pretty_generate(value) + "\n")
end
canonical_candidate_json = JSON.pretty_generate(release_candidate) + "\n"
duplicate_candidate_json = canonical_candidate_json.sub(
  %Q{  "candidateId": "#{candidate_id}",\n},
  %Q{  "candidateId": "sha256:#{'e' * 64}",\n  "candidateId": "#{candidate_id}",\n},
)
abort "duplicate candidateId fixture was not constructed" if duplicate_candidate_json == canonical_candidate_json
File.write(File.join(dist_dir, "manifest-duplicate-candidate-id.json"), duplicate_candidate_json)
File.write(File.join(dist_dir, "manifest-invalid-json.json"), "{not-json\n")
RUBY

"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null

cp "$fixture_test_run" "$fixture_dir/test-run.canonical"
cp "$fixture_dir/test-run.legacy" "$fixture_test_run"
set +e
legacy_identity_output=$("$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/legacy-candidate-id.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/manifest-legacy-candidate-id.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" 2>&1)
incomplete_status=$?
set -e
cp "$fixture_dir/test-run.canonical" "$fixture_test_run"
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted the superseded line-concatenation candidateId (exit=$incomplete_status)" >&2
	exit 1
}
case "$legacy_identity_output" in
	*"release candidate deep verification failed:"*"manifest does not match candidate archive bytes and context"*) ;;
	*) echo "complete release gate did not delegate legacy candidateId rejection to release-candidate.rb" >&2; exit 1 ;;
esac

for evidence_case in missing-g4-case-evidence missing-g5-003-coverage \
	wrong-g5-003-source-case missing-approval non-tty-approval \
	approval-id-digest-mismatch claim-id-digest-mismatch preflight-blocked \
	operation-failed journal-invalid verify-missing g6-vector-missing \
	fault-exit-not-86 mutation-receipt-set-changed \
	mutation-receipt-count-not-three mutation-receipt-set-reused \
	duplicate-vector unexpected-vector-field \
	destroy-postcondition-active stop-postcondition-active \
	reused-evidence-manifest-sha unreviewed-private-evidence missing-reviewer \
	non-utc-review-time duplicate-root-field duplicate-case-field \
	duplicate-vector-field invalid-json duplicate-marker marker-out-of-order; do
	cp "$fixture_dir/test-run-evidence-$evidence_case" "$fixture_test_run"
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
		--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted invalid $evidence_case case evidence (exit=$incomplete_status)" >&2
		exit 1
	}
done
cp "$fixture_dir/test-run.canonical" "$fixture_test_run"

set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted archive bindings without the actual SHA256SUMS (exit=$incomplete_status)" >&2
	exit 1
}

set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted archive bindings without release-candidate.json (exit=$incomplete_status)" >&2
	exit 1
}

for case_name in blocked unknown-status missing-group empty-statuses \
	missing-real-evidence binary-only-binding missing-upmctl-archive-sha \
	missing-bootstrap-archive-sha missing-bootstrap-archive-commit \
	malformed-bootstrap-archive-commit \
	archive-digest-not-in-checksums ci-prefixed-artifact-version \
	missing-policy-requirement runtime-drift pending-current-case \
	test-auto-destructive-case missing-candidate-id malformed-candidate-id \
	wrong-checksums-sha stale-corrective-evidence-ref missing-corrective-case \
	corrective-case-wrong-group \
	corrective-destructive-downgrade corrective-status-downgrade \
	corrective-level-downgrade corrective-human-tty-downgrade \
	corrective-approval-requirement-downgrade corrective-approval-mode-downgrade \
	corrective-implicit-status; do
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/$case_name.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
		--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted $case_name evidence (exit=$incomplete_status)" >&2
		exit 1
	}
done

set +e
strict_semver_output=$("$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/numeric-prerelease-leading-zero.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3-01 --expected-commit "$expected_commit" 2>&1)
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted a numeric prerelease identifier with a leading zero (exit=$incomplete_status)" >&2
	exit 1
}
case "$strict_semver_output" in
	*"releaseBinding.releaseVersion must be strict SemVer"*) ;;
	*) echo "complete release gate did not apply strict ReleaseCandidate SemVer rules" >&2; exit 1 ;;
esac

for manifest_name in manifest-wrong-candidate-id manifest-wrong-source-commit \
	manifest-wrong-checksums-sha manifest-wrong-artifact \
	manifest-duplicate-candidate-id manifest-invalid-json; do
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/$manifest_name.json" \
		--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted $manifest_name candidate manifest (exit=$incomplete_status)" >&2
		exit 1
	}
done

ln -s release-candidate.json "$fixture_dir/dist/manifest-symlink.json"
set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/manifest-symlink.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted a symlink candidate manifest (exit=$incomplete_status)" >&2
	exit 1
}

set +e
checksum_mismatch_output=$("$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/archive-digest-not-in-checksums.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" 2>&1)
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate returned an unexpected status for a catalog/SHA256SUMS mismatch (exit=$incomplete_status)" >&2
	exit 1
}
case "$checksum_mismatch_output" in
	*"release candidate artifact upmctlLinuxAmd64Archive does not match releaseBinding"*) ;;
	*) echo "complete release gate did not report the catalog/verified-candidate mismatch" >&2; exit 1 ;;
esac

cp "$fixture_test_run" "$fixture_dir/test-run.complete"
grep -v '^bootstrapLinuxAmd64Commit:' "$fixture_dir/test-run.complete" >"$fixture_test_run"
set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted a testRun without the bootstrap commit binding (exit=$incomplete_status)" >&2
	exit 1
}
cp "$fixture_dir/test-run.complete" "$fixture_test_run"

for marker in releaseCandidateId releaseCandidateChecksumsSha256 \
	upmctlTestLinuxAmd64Version upmctlTestLinuxAmd64Sha256 upmctlTestLinuxAmd64Commit; do
	grep -v "^$marker:" "$fixture_dir/test-run.complete" >"$fixture_test_run"
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
		--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted a testRun without $marker (exit=$incomplete_status)" >&2
		exit 1
	}
done
for evidence_marker in '<!-- upmctl-release-case-evidence:v1:start -->' \
	'<!-- upmctl-release-case-evidence:v1:end -->'; do
	grep -Fv "$evidence_marker" "$fixture_dir/test-run.complete" >"$fixture_test_run"
	set +e
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
		--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
	incomplete_status=$?
	set -e
	[ "$incomplete_status" -eq 3 ] || {
		echo "complete release gate accepted a testRun without $evidence_marker (exit=$incomplete_status)" >&2
		exit 1
	}
done
cp "$fixture_dir/test-run.complete" "$fixture_test_run"

upmctl_archive_path="$fixture_dir/dist/upmctl_0.1.3_linux_amd64.tar.gz"
cp "$upmctl_archive_path" "$fixture_dir/upmctl-archive.complete"
printf '%s\n' tampered >>"$upmctl_archive_path"
set +e
"$project_dir/scripts/tests/evaluate-release-gate.sh" \
	--catalog "$fixture_dir/passing.yaml" --require-complete \
	--checksums "$fixture_dir/dist/SHA256SUMS" \
	--candidate-manifest "$fixture_dir/dist/release-candidate.json" \
	--expected-version 0.1.3 --expected-commit "$expected_commit" >/dev/null 2>&1
incomplete_status=$?
set -e
[ "$incomplete_status" -eq 3 ] || {
	echo "complete release gate accepted archive bytes that differ from SHA256SUMS (exit=$incomplete_status)" >&2
	exit 1
}
cp "$fixture_dir/upmctl-archive.complete" "$upmctl_archive_path"

CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG=upmctl-v0.1.3 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" >/dev/null
CI_COMMIT_SHA=$expected_commit CI_COMMIT_TAG='' UPMCTL_RELEASE_VERSION=0.1.3 \
	"$project_dir/scripts/tests/evaluate-release-gate.sh" \
		--catalog "$fixture_dir/passing.yaml" --require-complete \
		--checksums "$fixture_dir/dist/SHA256SUMS" \
		--candidate-manifest "$fixture_dir/dist/release-candidate.json" >/dev/null
