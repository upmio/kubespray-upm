#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
ci_file=${1:-"$project_dir/ci/gitlab-ci.yml"}

ruby - "$ci_file" <<'RUBY'
require "yaml"

config = YAML.safe_load(File.read(ARGV.fetch(0)), aliases: true)

candidate = config.fetch("release-candidate")
candidate_commands = candidate.fetch("script").join("\n")
abort "tag release-candidate must read the tested artifact binding" unless candidate_commands.include?("testedArtifacts")
abort "tag release-candidate must require both tested archives to bind one source commit" unless candidate_commands.include?("upmctlLinuxAmd64Archive") && candidate_commands.include?("bootstrapLinuxAmd64Archive")
abort "tag release-candidate must derive the epoch from the tested source commit" unless candidate_commands.include?('show -s --format=%ct "$source_commit"')
abort "tag release-candidate must embed the tested source commit" unless candidate_commands.include?('GIT_COMMIT="$source_commit"')
abort "release-candidate must export the tested source commit as dotenv evidence" unless candidate_commands.include?('UPMCTL_RELEASE_SOURCE_COMMIT=%s') && candidate.dig("artifacts", "reports", "dotenv") == "upmctl/dist/release-source.env"
abort "branch release-candidate must retain the CI-qualified version" unless candidate_commands.include?('version="0.1.2-ci.${CI_PIPELINE_IID}"')

gate = config.fetch("release-artifact-gate")
abort "release-artifact-gate must run in package stage" unless gate.fetch("stage") == "package"
abort "release-artifact-gate must use complete history for R..E validation" unless gate.dig("variables", "GIT_DEPTH") == "0"
gate_candidate = gate.fetch("needs").find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "release-artifact-gate must consume release-candidate artifacts" unless gate_candidate && gate_candidate["artifacts"] == true
gate_commands = gate.fetch("script").join("\n")
abort "release-artifact-gate must reject lightweight or mismatched tags" unless gate_commands.include?('git cat-file -t "$CI_COMMIT_TAG"') && gate_commands.include?('git rev-parse "${CI_COMMIT_TAG}^{}"')
abort "release-artifact-gate must evaluate the produced checksum manifest" unless gate_commands.include?("evaluate-release-gate.sh") && gate_commands.include?("--checksums dist/SHA256SUMS")
abort "release-artifact-gate must require complete evidence" unless gate_commands.include?("--require-complete")
abort "release-artifact-gate must bind the tag version" unless gate_commands.include?('--expected-version "$version"')
abort "release-artifact-gate must validate the explicit R to E boundary" unless
  gate_commands.include?("verify-release-evidence-commit.sh") &&
    gate_commands.include?('--source-commit "$UPMCTL_RELEASE_SOURCE_COMMIT"') &&
    gate_commands.include?('--evidence-commit "$CI_COMMIT_SHA"')
abort "release-artifact-gate must bind archive evidence to R, not E" unless
  gate_commands.include?('--expected-commit "$UPMCTL_RELEASE_SOURCE_COMMIT"') &&
    !gate_commands.include?('--expected-commit "$CI_COMMIT_SHA"')

release_needs = config.fetch("gitlab-release").fetch("needs")
release_gate = release_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-artifact-gate" }
abort "gitlab-release must wait for release-artifact-gate" unless release_gate && release_gate["artifacts"] == false
release_commands = config.fetch("gitlab-release").fetch("script").join("\n")
abort "gitlab-release provenance must use the tested runtime source commit" unless release_commands.include?('--commit "$UPMCTL_RELEASE_SOURCE_COMMIT"') && !release_commands.include?('--commit "$CI_COMMIT_SHA"')

status_commands = config.fetch("release-gate-status").fetch("script").join("\n")
abort "verify release-gate-status must not claim complete archive binding" if status_commands.include?("REQUIRE_COMPLETE=1") || status_commands.include?("--checksums")

evidence = config.fetch("release-evidence-candidate")
abort "release-evidence-candidate must run in package stage" unless evidence.fetch("stage") == "package"
evidence_commands = evidence.fetch("script").join("\n")
abort "release-evidence-candidate must build v0.1.2" unless evidence_commands.include?('version="0.1.2"')
abort "release-evidence-candidate must embed its source commit" unless evidence_commands.include?('source_commit="$CI_COMMIT_SHA"') && evidence_commands.include?('GIT_COMMIT="$source_commit"')
abort "release-evidence-candidate must use its source commit time" unless evidence_commands.include?('show -s --format=%ct "$source_commit"')
evidence_rules = evidence.fetch("rules")
restricted_manual = evidence_rules.any? do |rule|
  rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "web"') &&
    rule["if"].to_s.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
    rule["if"].to_s.include?('CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH') && rule["when"] == "manual"
end
abort "release-evidence-candidate must be manual on the protected default branch in a web pipeline" unless restricted_manual

puts "release artifact pipeline binding valid"
RUBY
