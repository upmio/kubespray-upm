#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
ci_file=${1:-"$project_dir/ci/gitlab-ci.yml"}
dispatcher_file="$project_dir/../.gitlab/ci/dispatcher.yml"

ruby - "$ci_file" "$dispatcher_file" <<'RUBY'
require "yaml"

config = YAML.safe_load(File.read(ARGV.fetch(0)), aliases: true)
dispatcher = YAML.safe_load(File.read(ARGV.fetch(1)), aliases: true)

def validate_dispatcher_order!(entrypoint, included_config)
  expected_stages = ["bootstrap", *included_config.fetch("stages")]
  raise "dispatcher must preserve bootstrap then the included upmctl stage order" unless entrypoint.fetch("stages") == expected_stages
  includes = entrypoint.fetch("include")
  raise "dispatcher must keep the conditional upmctl include" unless includes.any? { |entry| entry.is_a?(Hash) && entry["local"] == "/upmctl/ci/gitlab-ci.yml" }
  raise "dispatcher bootstrap job must remain in bootstrap stage" unless entrypoint.dig("bootstrap-shell", "stage") == "bootstrap"
end

validate_dispatcher_order!(dispatcher, config)
invalid_dispatcher = Marshal.load(Marshal.dump(dispatcher))
invalid_dispatcher["stages"] = %w[bootstrap verify package release deploy-test environment-readonly]
begin
  validate_dispatcher_order!(invalid_dispatcher, config)
rescue KeyError, RuntimeError
  invalid_dispatcher = nil
end
abort "dispatcher release-before-CD negative fixture was accepted" unless invalid_dispatcher.nil?

def release_need(job, dependency)
  job.fetch("needs").find do |entry|
    entry.is_a?(Hash) && entry["job"] == dependency
  end
end

def blocking_tag_manual?(job)
  job.fetch("rules").any? do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?("CI_COMMIT_TAG") &&
      rule["if"].to_s.include?("upmctl-") && rule["when"] == "manual" &&
      rule["allow_failure"] == false
  end
end

def excludes_protected_default_web_before_tag?(job)
  rules = job.fetch("rules")
  exclusion = rules.find_index do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "web"') &&
      rule["if"].to_s.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
      rule["if"].to_s.include?('CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH') &&
      rule["when"] == "never"
  end
  tag_gate = rules.find_index do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?("CI_COMMIT_TAG") &&
      rule["when"] == "manual" && rule["allow_failure"] == false
  end
  exclusion && tag_gate && exclusion < tag_gate
end

def protected_tag_push_release?(job)
  rules = job.fetch("rules")
  release_rules = rules.select do |rule|
    rule.is_a?(Hash) && rule["when"] == "on_success"
  end
  return false unless release_rules.length == 1

  condition = release_rules.fetch(0)["if"].to_s
  condition.include?('CI_PIPELINE_SOURCE == "push"') &&
    condition.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
    condition.include?("CI_COMMIT_TAG") && condition.include?("upmctl-v") &&
    rules.last == { "when" => "never" }
end

def validates_remote_tag_immediately_before_publish?(job)
  commands = job.fetch("script")
  publish_index = commands.index { |command| command.include?("go run ./scripts/gitlabrelease") }
  return false unless publish_index && publish_index >= 5

  checks = commands[(publish_index - 5)...publish_index].join("\n")
  checks.include?('remote_tag_ref="refs/upmctl-release-remote-tags/${CI_COMMIT_TAG}"') &&
    checks.include?('git fetch --force --no-tags origin "refs/tags/${CI_COMMIT_TAG}:${remote_tag_ref}"') &&
    checks.include?('git cat-file -t "$remote_tag_ref"') && checks.include?("= tag") &&
    checks.include?('git rev-parse "$remote_tag_ref"') &&
    checks.include?('git rev-parse "refs/tags/${CI_COMMIT_TAG}"') &&
    checks.include?('git rev-parse "${remote_tag_ref}^{}"') && checks.include?('= "$CI_COMMIT_SHA"')
end

def validates_deployment_artifact_binding?(job, candidate_job)
  need = release_need(job, candidate_job)
  return false unless need && need["artifacts"] == true

  commands = job.fetch("script").join("\n")
  required = [
    "deployment.json",
    "release-candidate.rb verify dist/release-candidate.json dist",
    "reject_duplicate_json_keys!(Psych.parse_stream(contents))",
    "duplicate JSON key",
    "deployment manifest fields do not match the contract",
    "Digest::SHA256.file(checksums_path).hexdigest",
    "SHA256SUMS does not match ReleaseCandidate",
    'deployment #{field} does not match ReleaseCandidate',
    "Digest::SHA256.file(binary).hexdigest",
    "deployed binary SHA-256 mismatch",
    '--binary "$deployed_binary"',
    '--expected-commit "$candidate_commit"',
    '--expected-version "$candidate_version"',
    '--expected-sha256 "$candidate_sha"',
    '--candidate-id "$candidate_id"',
    '--checksums-sha256 "$checksums_sha"'
  ]
  return false unless required.all? { |token| commands.include?(token) }

  forbidden_authority = %w[
    UPMCTL_DEPLOYED_BINARY
    UPMCTL_CANDIDATE_SHA256
    UPMCTL_CANDIDATE_COMMIT
    UPMCTL_CANDIDATE_VERSION
    UPMCTL_RELEASE_CANDIDATE_ID
    UPMCTL_RELEASE_CHECKSUMS_SHA256
  ]
  forbidden_authority.none? { |name| commands.include?(name) }
end

def validate_release_publication_order!(candidate_config)
  stages = candidate_config.fetch("stages")
  release = candidate_config.fetch("gitlab-release")
  deploy = candidate_config.fetch("deploy-test-artifact")
  cd = candidate_config.fetch("cd-real-environment")

  release_stage = stages.index(release.fetch("stage"))
  deploy_stage = stages.index(deploy.fetch("stage"))
  cd_stage = stages.index(cd.fetch("stage"))
  raise "release stage must follow deploy-test" unless release_stage && deploy_stage && release_stage > deploy_stage
  raise "release stage must follow environment-readonly" unless release_stage && cd_stage && release_stage > cd_stage

  required_release_gates = %w[
    bootstrap-shell
    release-artifact-gate
    go-test
    go-race
    go-vet
    fmt-check
    cli-contract
    delivery-fixtures
    release-gate-status
    skill-static-contract
    build-linux-amd64
    deploy-test-artifact
    cd-real-environment
  ]
  required_release_gates.each do |dependency|
    need = release_need(release, dependency)
    raise "gitlab-release must wait for #{dependency}" unless need && need["optional"] != true
  end

  raise "deploy-test-artifact must not wait for an already-published Release" if release_need(deploy, "gitlab-release")
  raise "deploy-test-artifact must wait for build-linux-amd64" unless release_need(deploy, "build-linux-amd64")
  gate_need = release_need(deploy, "release-artifact-gate")
  raise "deploy-test-artifact must wait for release-artifact-gate when it exists" unless gate_need && gate_need["optional"] == true
  cd_need = release_need(cd, "deploy-test-artifact")
  raise "cd-real-environment must consume the candidate deployment" unless cd_need && cd_need["artifacts"] == true
  raise "tag deployment must be a blocking manual gate" unless blocking_tag_manual?(deploy)
  raise "tag read-only CD must be a blocking manual gate" unless blocking_tag_manual?(cd)
  raise "protected default-branch Web evidence pipelines must exclude ordinary deployment" unless excludes_protected_default_web_before_tag?(deploy)
  raise "protected default-branch Web evidence pipelines must exclude ordinary CD" unless excludes_protected_default_web_before_tag?(cd)
  raise "gitlab-release must only run for protected tag push pipelines" unless protected_tag_push_release?(release)
  raise "gitlab-release must re-fetch and verify the annotated remote tag immediately before publication" unless validates_remote_tag_immediately_before_publish?(release)
  raise "ordinary CD must derive authority from deployment.json and ReleaseCandidate artifacts" unless validates_deployment_artifact_binding?(cd, "release-candidate")
  evidence_cd = candidate_config.fetch("cd-release-evidence-environment")
  raise "evidence CD must derive authority from deployment.json and ReleaseCandidate artifacts" unless validates_deployment_artifact_binding?(evidence_cd, "release-evidence-candidate")

  before_commands = candidate_config.fetch("default").fetch("before_script")
  raise "formal CI must disable the fixture validator seam" unless before_commands.include?("unset UPMCTL_VALIDATOR")
  %w[deploy-test-artifact deploy-release-evidence-candidate].each do |job_name|
    commands = candidate_config.fetch(job_name).fetch("script").join("\n")
    raise "#{job_name} must preserve candidate identity" unless
      commands.include?('--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"') &&
        commands.include?('--checksums-sha256 "$UPMCTL_RELEASE_CHECKSUMS_SHA256"')
  end
  external_publish_tokens = %w[scripts/gitlabrelease CI_API_V4_URL packages/generic]
  publisher_jobs = candidate_config.each_with_object([]) do |(name, job), jobs|
    next unless job.is_a?(Hash) && job["script"].is_a?(Array)
    jobs << name if external_publish_tokens.any? { |token| job["script"].join("\n").include?(token) }
  end
  raise "external publication must be isolated to final gitlab-release job" unless publisher_jobs == ["gitlab-release"]
end

validate_release_publication_order!(config)

negative_cases = {
  "early release stage" => lambda do |invalid|
    invalid["stages"] = %w[verify package release deploy-test environment-readonly]
  end,
  "missing CD dependency" => lambda do |invalid|
    invalid.fetch("gitlab-release").fetch("needs").reject! { |entry| entry["job"] == "cd-real-environment" }
  end,
  "missing dispatcher bootstrap dependency" => lambda do |invalid|
    invalid.fetch("gitlab-release").fetch("needs").reject! { |entry| entry["job"] == "bootstrap-shell" }
  end,
  "optional deployment gate" => lambda do |invalid|
    release_need(invalid.fetch("gitlab-release"), "deploy-test-artifact")["optional"] = true
  end,
  "non-blocking tag CD" => lambda do |invalid|
    rule = invalid.fetch("cd-real-environment").fetch("rules").find { |entry| entry["if"].to_s.include?("CI_COMMIT_TAG") }
    rule["allow_failure"] = true
  end,
  "ordinary deployment in evidence Web pipeline" => lambda do |invalid|
    invalid.fetch("deploy-test-artifact").fetch("rules").shift
  end,
  "publication-before-deployment cycle" => lambda do |invalid|
    invalid.fetch("deploy-test-artifact").fetch("needs") << { "job" => "gitlab-release", "artifacts" => false, "optional" => true }
  end,
  "external publication in deployment" => lambda do |invalid|
    invalid.fetch("deploy-test-artifact").fetch("script") << "go run ./scripts/gitlabrelease"
  end,
  "fixture validator enabled in formal CI" => lambda do |invalid|
    invalid.fetch("default").fetch("before_script").delete("unset UPMCTL_VALIDATOR")
  end,
  "CD missing deployed byte binding" => lambda do |invalid|
    invalid.fetch("cd-real-environment").fetch("script").map! do |command|
      command.gsub("Digest::SHA256.file(binary).hexdigest", "Digest::SHA256.hexdigest('untrusted')")
    end
  end,
  "release allowed from a non-push pipeline" => lambda do |invalid|
    invalid.fetch("gitlab-release").fetch("rules").fetch(0)["if"].sub!('$CI_PIPELINE_SOURCE == "push" && ', "")
  end,
  "release allowed from an unprotected tag" => lambda do |invalid|
    invalid.fetch("gitlab-release").fetch("rules").fetch(0)["if"].sub!('$CI_COMMIT_REF_PROTECTED == "true" && ', "")
  end,
  "release skips remote tag object comparison" => lambda do |invalid|
    invalid.fetch("gitlab-release").fetch("script").reject! { |command| command.include?('git rev-parse "$remote_tag_ref"') }
  end,
  "CD trusts dotenv candidate identity" => lambda do |invalid|
    invalid.fetch("cd-real-environment").fetch("script").map! do |command|
      command.gsub('--candidate-id "$candidate_id"', '--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"')
    end
  end,
  "CD omits immutable candidate artifact" => lambda do |invalid|
    invalid.fetch("cd-real-environment").fetch("needs").reject! { |entry| entry["job"] == "release-candidate" }
  end
}
negative_cases.each do |description, mutate|
  invalid = Marshal.load(Marshal.dump(config))
  mutate.call(invalid)
  begin
    validate_release_publication_order!(invalid)
  rescue KeyError, RuntimeError
    next
  end
  abort "release publication order negative fixture was accepted: #{description}"
end

before_commands = config.fetch("default").fetch("before_script").join("\n")
abort "CI must use the strict release-version metadata interface" unless before_commands.include?('UPMCTL_RELEASE_VERSION="$(./scripts/build-metadata.sh release-version)"')
abort "CI must not collapse malformed multi-line RELEASE_VERSION input" if before_commands.include?("tr -d")

candidate = config.fetch("release-candidate")
candidate_commands = candidate.fetch("script").join("\n")
abort "tag release-candidate must read the tested artifact binding" unless candidate_commands.include?("testedArtifacts")
abort "tag release-candidate must require both tested archives to bind one source commit" unless candidate_commands.include?("upmctlLinuxAmd64Archive") && candidate_commands.include?("bootstrapLinuxAmd64Archive")
abort "tag release-candidate must derive the epoch from the tested source commit" unless candidate_commands.include?('show -s --format=%ct "$source_commit"')
abort "tag release-candidate must embed the tested source commit" unless candidate_commands.include?('GIT_COMMIT="$source_commit"')
abort "release-candidate must export the tested source commit as dotenv evidence" unless candidate_commands.include?("UPMCTL_RELEASE_SOURCE_COMMIT") && candidate.dig("artifacts", "reports", "dotenv") == "upmctl/dist/release-source.env"
abort "branch release-candidate must derive the CI-qualified version from RELEASE_VERSION" unless candidate_commands.include?('version="${UPMCTL_RELEASE_VERSION}-ci.${CI_PIPELINE_IID}"')
abort "release-candidate must emit an immutable candidate binding" unless candidate_commands.include?('release-candidate.rb write dist "$version" "$source_commit"')
abort "release-candidate dotenv must propagate candidate identity" unless candidate_commands.include?("UPMCTL_RELEASE_CANDIDATE_ID") && candidate_commands.include?("UPMCTL_RELEASE_CHECKSUMS_SHA256")
abort "release-candidate must run in detached merge request pipelines" unless candidate.fetch("rules").any? { |rule| rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "merge_request_event"') }
tag_rule = candidate.fetch("rules").find { |rule| rule.is_a?(Hash) && rule["if"].to_s.include?("CI_COMMIT_TAG") }
abort "release-candidate must restrict tag builds to upmctl version tags" unless tag_rule && tag_rule["if"].include?("upmctl-") && tag_rule["if"].include?("=~")
abort "release-candidate must not run for every repository tag" if candidate.fetch("rules").any? { |rule| rule.is_a?(Hash) && rule["if"] == "$CI_COMMIT_TAG" }

gate = config.fetch("release-artifact-gate")
abort "release-artifact-gate must run in package stage" unless gate.fetch("stage") == "package"
abort "release-artifact-gate must use complete history for R..E validation" unless gate.dig("variables", "GIT_DEPTH") == "0"
gate_candidate = gate.fetch("needs").find { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
abort "release-artifact-gate must consume release-candidate artifacts" unless gate_candidate && gate_candidate["artifacts"] == true
gate_commands = gate.fetch("script").join("\n")
abort "release-artifact-gate must reject lightweight or mismatched tags" unless gate_commands.include?('git cat-file -t "$CI_COMMIT_TAG"') && gate_commands.include?('git rev-parse "${CI_COMMIT_TAG}^{}"')
abort "release-artifact-gate must evaluate the produced checksum manifest" unless gate_commands.include?("evaluate-release-gate.sh") && gate_commands.include?("--checksums dist/SHA256SUMS")
abort "release-artifact-gate must verify the ReleaseCandidate binding" unless gate_commands.include?("release-candidate.rb verify dist/release-candidate.json dist")
abort "release-artifact-gate must compare the manifest with tested evidence" unless gate_commands.include?("--candidate-manifest dist/release-candidate.json") && gate_commands.include?("UPMCTL_RELEASE_CANDIDATE_ID")
abort "release-artifact-gate must require complete evidence" unless gate_commands.include?("--require-complete")
abort "release-artifact-gate must bind the tag version" unless gate_commands.include?('--expected-version "$version"')
abort "release-artifact-gate must validate the explicit R to E boundary" unless
  gate_commands.include?("verify-release-evidence-commit.sh") &&
    gate_commands.include?('--source-commit "$UPMCTL_RELEASE_SOURCE_COMMIT"') &&
    gate_commands.include?('--evidence-commit "$CI_COMMIT_SHA"')
abort "release-artifact-gate must compare the tested R release-input scope through tag commit E" unless
  gate_commands.include?('--expected-commit "$CI_COMMIT_SHA"') &&
    !gate_commands.include?('--expected-commit "$UPMCTL_RELEASE_SOURCE_COMMIT"')

release_needs = config.fetch("gitlab-release").fetch("needs")
release_gate = release_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "release-artifact-gate" }
abort "gitlab-release must wait for release-artifact-gate" unless release_gate && release_gate["artifacts"] == false
release_build = release_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "build-linux-amd64" }
abort "gitlab-release must wait for the linux amd64 smoke build" unless release_build && release_build["artifacts"] == false
release_deploy = release_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "deploy-test-artifact" }
abort "gitlab-release must wait for candidate deployment" unless release_deploy && release_deploy["artifacts"] == false
release_cd = release_needs.find { |entry| entry.is_a?(Hash) && entry["job"] == "cd-real-environment" }
abort "gitlab-release must wait for real-environment read-only CD" unless release_cd && release_cd["artifacts"] == false
release_commands = config.fetch("gitlab-release").fetch("script").join("\n")
abort "gitlab-release provenance must use the tested runtime source commit" unless release_commands.include?('--commit "$UPMCTL_RELEASE_SOURCE_COMMIT"') && !release_commands.include?('--commit "$CI_COMMIT_SHA"')
abort "gitlab-release must verify the ReleaseCandidate binding before upload" unless release_commands.include?("release-candidate.rb verify dist/release-candidate.json dist")
abort "gitlab-release must only run for a protected tag push pipeline" unless protected_tag_push_release?(config.fetch("gitlab-release"))
abort "gitlab-release must revalidate the remote annotated tag immediately before upload" unless validates_remote_tag_immediately_before_publish?(config.fetch("gitlab-release"))

status_commands = config.fetch("release-gate-status").fetch("script").join("\n")
abort "verify release-gate-status must not claim complete archive binding" if status_commands.include?("REQUIRE_COMPLETE=1") || status_commands.include?("--checksums")

evidence = config.fetch("release-evidence-candidate")
abort "release-evidence-candidate must run in package stage" unless evidence.fetch("stage") == "package"
evidence_commands = evidence.fetch("script").join("\n")
abort "release-evidence-candidate must build the exact version from RELEASE_VERSION" unless evidence_commands.include?('version="$UPMCTL_RELEASE_VERSION"')
abort "release-evidence-candidate must embed its source commit" unless evidence_commands.include?('source_commit="$CI_COMMIT_SHA"') && evidence_commands.include?('GIT_COMMIT="$source_commit"')
abort "release-evidence-candidate must use its source commit time" unless evidence_commands.include?('show -s --format=%ct "$source_commit"')
abort "release-evidence-candidate must emit an immutable candidate binding" unless evidence_commands.include?('release-candidate.rb write dist "$version" "$source_commit"')
abort "release-evidence-candidate must build the isolated G6-004 test candidate" unless evidence_commands.include?("build-linux-amd64-test") && evidence.fetch("artifacts").fetch("paths").include?("upmctl/bin/upmctl-linux-amd64-test")
abort "release-evidence-candidate must validate and bind the test candidate" unless evidence_commands.include?("test candidate version mismatch") && evidence_commands.include?("test candidate commit mismatch") && evidence_commands.include?("UPMCTL_TEST_BINARY_SHA256")
abort "release-evidence-candidate must export machine-readable evidence metadata" unless evidence.dig("artifacts", "reports", "dotenv") == "upmctl/dist/release-evidence.env"
evidence_rules = evidence.fetch("rules")
restricted_manual = evidence_rules.any? do |rule|
  rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "web"') &&
    rule["if"].to_s.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
    rule["if"].to_s.include?('CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH') && rule["when"] == "manual"
end
abort "release-evidence-candidate must be manual on the protected default branch in a web pipeline" unless restricted_manual

protected_manual = lambda do |job|
  job.fetch("rules").any? do |rule|
    rule.is_a?(Hash) && rule["if"].to_s.include?('CI_PIPELINE_SOURCE == "web"') &&
      rule["if"].to_s.include?('CI_COMMIT_REF_PROTECTED == "true"') &&
      rule["if"].to_s.include?('CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH') &&
      rule["when"] == "manual" && rule["allow_failure"] == false
  end
end

evidence_deploy = config.fetch("deploy-release-evidence-candidate")
abort "evidence deployment must be protected and manual" unless protected_manual.call(evidence_deploy)
evidence_deploy_need = evidence_deploy.fetch("needs").find { |entry| entry.is_a?(Hash) && entry["job"] == "release-evidence-candidate" }
abort "evidence deployment must consume only release-evidence-candidate artifacts" unless evidence_deploy_need && evidence_deploy_need["artifacts"] == true
abort "evidence deployment must not consume the ordinary release-candidate" if evidence_deploy.fetch("needs").any? { |entry| entry.is_a?(Hash) && entry["job"] == "release-candidate" }
evidence_deploy_commands = evidence_deploy.fetch("script").join("\n")
abort "evidence deployment must verify ReleaseCandidate before extraction" unless evidence_deploy_commands.include?("release-candidate.rb verify dist/release-candidate.json dist")
abort "evidence deployment must use the exact release version" unless evidence_deploy_commands.include?('version="$UPMCTL_RELEASE_VERSION"')
abort "evidence deployment must recheck candidate and test-binary identities" unless evidence_deploy_commands.include?("UPMCTL_RELEASE_CANDIDATE_ID") && evidence_deploy_commands.include?("UPMCTL_TEST_BINARY_SHA256")
abort "evidence deployment must persist candidate identity for CD" unless evidence_deploy_commands.include?('--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"') && evidence_deploy_commands.include?('--checksums-sha256 "$UPMCTL_RELEASE_CHECKSUMS_SHA256"')

evidence_cd = config.fetch("cd-release-evidence-environment")
abort "evidence read-only CD must be protected and manual" unless protected_manual.call(evidence_cd)
evidence_cd_need = evidence_cd.fetch("needs").find { |entry| entry.is_a?(Hash) && entry["job"] == "deploy-release-evidence-candidate" }
abort "evidence read-only CD must consume the dedicated evidence deployment" unless evidence_cd_need && evidence_cd_need["artifacts"] == true
evidence_cd_commands = evidence_cd.fetch("script").join("\n")
abort "evidence read-only CD must run the read-only environment suite" unless evidence_cd_commands.include?("cd-real-environment.sh")
abort "evidence read-only CD must validate the deployment artifact without dotenv authority" unless validates_deployment_artifact_binding?(evidence_cd, "release-evidence-candidate")

deploy_commands = config.fetch("deploy-test-artifact").fetch("script").join("\n")
abort "ordinary deployment must verify ReleaseCandidate before extraction" unless deploy_commands.include?("release-candidate.rb verify dist/release-candidate.json dist")
abort "ordinary deployment must bind the embedded source commit" unless deploy_commands.include?('source_commit="$UPMCTL_RELEASE_SOURCE_COMMIT"') && deploy_commands.include?('--commit "$source_commit"')
abort "ordinary deployment must preserve candidate identity" unless deploy_commands.include?("UPMCTL_RELEASE_CANDIDATE_ID")
abort "ordinary deployment must persist candidate identity for CD" unless deploy_commands.include?('--candidate-id "$UPMCTL_RELEASE_CANDIDATE_ID"') && deploy_commands.include?('--checksums-sha256 "$UPMCTL_RELEASE_CHECKSUMS_SHA256"')

cd_commands = config.fetch("cd-real-environment").fetch("script").join("\n")
abort "ordinary CD must validate the deployment artifact without dotenv authority" unless validates_deployment_artifact_binding?(config.fetch("cd-real-environment"), "release-candidate")

fmt = config.fetch("fmt-check")
abort "fmt-check must be a verify-stage gate" unless fmt.fetch("stage") == "verify" && fmt.fetch("script").include?("make fmt-check")

puts "release artifact pipeline binding valid"
RUBY

# Execute the deployment.json validator embedded in the CI job. Static DAG
# checks above lock its presence; these fixtures lock its fail-closed behavior
# when dotenv-style pipeline variables disagree with the downloaded artifacts.
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-ci-binding.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM
validator=$temp/validate-deployment-binding.sh
ruby -ryaml - "$ci_file" "$validator" <<'RUBY'
config = YAML.safe_load(File.read(ARGV.fetch(0)), aliases: true)
command = config.fetch("cd-real-environment").fetch("script").find do |entry|
  entry.include?("reject_duplicate_json_keys!(Psych.parse_stream(contents))")
end
abort "embedded deployment binding validator is missing" unless command
File.write(ARGV.fetch(1), "#!/bin/sh\nset -eu\n#{command}")
RUBY
chmod 0700 "$validator"

fixture_project=$temp/project
fixture_dist=$fixture_project/upmctl/dist
deployment_root=$temp/deploy-root
deployment_dir=$deployment_root/releases/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/42
mkdir -p "$fixture_dist" "$deployment_dir"
printf 'candidate bytes\n' >"$deployment_dir/upmctl"
chmod 0700 "$deployment_dir/upmctl"
printf 'fixture checksum manifest\n' >"$fixture_dist/SHA256SUMS"
binary_sha=$(sha256sum "$deployment_dir/upmctl" | awk '{print $1}')
checksums_sha=$(sha256sum "$fixture_dist/SHA256SUMS" | awk '{print $1}')
candidate_id=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
commit=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

cat >"$fixture_dist/release-candidate.json" <<EOF
{
  "candidateId": "$candidate_id",
  "version": "0.1.3",
  "sourceCommit": "$commit",
  "checksums": {"sha256": "$checksums_sha"}
}
EOF
valid_deployment=$temp/deployment.json
cat >"$valid_deployment" <<EOF
{
  "kind": "UpmctlTestArtifactDeployment",
  "deploymentRoot": "$deployment_root",
  "deploymentDirectory": "$deployment_dir",
  "binary": "$deployment_dir/upmctl",
  "sha256": "$binary_sha",
  "candidateId": "$candidate_id",
  "checksumsSha256": "$checksums_sha",
  "commit": "$commit",
  "version": "0.1.3",
  "platform": "linux/amd64",
  "pipelineId": "42"
}
EOF

run_binding_validator() {
	deployment=$1
	output_binding=$2
	output=$3
	set +e
	UPMCTL_DEPLOYED_BINARY=/pipeline/override \
	UPMCTL_CANDIDATE_SHA256=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff \
	UPMCTL_CANDIDATE_COMMIT=ffffffffffffffffffffffffffffffffffffffff \
	UPMCTL_CANDIDATE_VERSION=9.9.9 \
	UPMCTL_RELEASE_CANDIDATE_ID=sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff \
	UPMCTL_RELEASE_CHECKSUMS_SHA256=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff \
	CI_PROJECT_DIR=$fixture_project CI_PIPELINE_ID=42 deployment_json=$deployment binding_file=$output_binding \
		"$validator" >"$output" 2>&1
	rc=$?
	set -e
	return "$rc"
}

positive_binding=$temp/positive.binding
run_binding_validator "$valid_deployment" "$positive_binding" "$temp/positive.out" || {
	cat "$temp/positive.out" >&2
	echo "deployment binding validator rejected valid downloaded artifacts" >&2
	exit 1
}
expected_binding="$deployment_dir/upmctl	$binary_sha	$commit	0.1.3	$candidate_id	$checksums_sha"
[ "$(sed -n '1p' "$positive_binding")" = "$(printf '%b' "$expected_binding")" ] || {
	echo "deployment binding validator trusted pipeline overrides or emitted wrong fields" >&2
	exit 1
}

expect_binding_rejected() {
	label=$1
	deployment=$2
	if run_binding_validator "$deployment" "$temp/$label.binding" "$temp/$label.out"; then
		echo "deployment binding validator accepted $label" >&2
		exit 1
	fi
}

duplicate_deployment=$temp/duplicate-deployment.json
ruby - "$valid_deployment" "$duplicate_deployment" <<'RUBY'
raw = File.binread(ARGV.fetch(0))
File.binwrite(ARGV.fetch(1), raw.sub('"kind":', '"kind": "shadow", "kind":'))
RUBY
expect_binding_rejected duplicate-key "$duplicate_deployment"

mismatched_candidate=$temp/mismatched-candidate.json
ruby -rjson - "$valid_deployment" "$mismatched_candidate" <<'RUBY'
data = JSON.parse(File.binread(ARGV.fetch(0)))
data["candidateId"] = "sha256:" + "c" * 64
File.binwrite(ARGV.fetch(1), JSON.pretty_generate(data) + "\n")
RUBY
expect_binding_rejected candidate-mismatch "$mismatched_candidate"

printf 'replaced candidate bytes\n' >"$deployment_dir/upmctl"
expect_binding_rejected replaced-binary "$valid_deployment"

echo "release artifact deployment binding fixtures passed"
