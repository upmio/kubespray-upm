#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
ci_file=${1:-"$project_dir/ci/gitlab-ci.yml"}

ruby - "$ci_file" <<'RUBY'
require "yaml"

path = ARGV.fetch(0)
config = YAML.safe_load(File.read(path), aliases: true)
release = config.fetch("gitlab-release")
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

puts "GitLab release gate valid: #{verify_jobs.length} verify jobs and release artifact CD"
RUBY
