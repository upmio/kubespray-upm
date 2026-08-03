#!/bin/sh
# Evaluate the latest status recorded in upmctl/doc/release-test-catalog.yaml.
set -eu

project_dir=$(CDPATH='' cd -P "$(dirname "$0")/../.." && pwd)
catalog=$project_dir/doc/release-test-catalog.yaml
require_complete=false
while [ "$#" -gt 0 ]; do
	case "$1" in
	--catalog) [ "$#" -ge 2 ] || { echo "--catalog requires a path" >&2; exit 2; }; catalog=$2; shift 2 ;;
	--require-complete) require_complete=true; shift ;;
	-h|--help) printf '%s\n' 'Usage: evaluate-release-gate.sh [--catalog PATH] [--require-complete]'; exit 0 ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done
[ -f "$catalog" ] || { echo "catalog not found: $catalog" >&2; exit 2; }

ruby - "$catalog" "$require_complete" <<'RUBY'
require "yaml"

catalog = YAML.load_file(ARGV.fetch(0))
require_complete = ARGV.fetch(1) == "true"
run = catalog.fetch("latestRun")
statuses = run.fetch("groupStatus")
puts "release-gate verdict=#{run.fetch('verdict')} runId=#{run.fetch('runId')}"
statuses.keys.sort.each { |group| puts "#{group}=#{statuses[group]}" }

blocking = statuses.values.select do |status|
  %w[FAIL BLOCKED PENDING_AUTHORIZED_E2E IMPLEMENTED_NOT_REAL_E2E PARTIAL_REAL_E2E].include?(status)
end
if require_complete && (run.fetch("verdict") != "PASS" || !blocking.empty?)
  warn "release gate is not complete: #{blocking.length} group(s) still require evidence"
  exit 3
end
RUBY
