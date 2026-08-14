#!/usr/bin/env bash

set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPOSITORY_ROOT="$(cd "${TEST_DIR}/../.." && pwd)"
DISPATCHER="${REPOSITORY_ROOT}/.gitlab/ci/dispatcher.yml"

ruby - "$DISPATCHER" <<'RUBY'
require "yaml"

dispatcher = YAML.safe_load(File.read(ARGV.fetch(0)))
bootstrap = dispatcher.fetch("bootstrap-shell")

unless bootstrap.key?("before_script") && bootstrap.fetch("before_script") == []
  abort "bootstrap-shell must explicitly reset inherited before_script with []"
end

puts "ok - bootstrap-shell ignores included global before_script"
RUBY
