#!/usr/bin/env ruby
# frozen_string_literal: true

require "digest"
require "json"
require "pathname"
require "yaml"

API_VERSION = "upmctl.release/v1alpha1"
KIND = "ReleaseCandidate"
CHECKSUM_FILE = "SHA256SUMS"
DEFAULT_MANIFEST_FILE = "release-candidate.json"

class DuplicateJSONKeyError < StandardError; end

def reject_duplicate_json_keys!(node, path = "$")
  case node
  when Psych::Nodes::Stream, Psych::Nodes::Document
    node.children.each { |child| reject_duplicate_json_keys!(child, path) }
  when Psych::Nodes::Mapping
    seen = {}
    node.children.each_slice(2).with_index do |(key_node, value_node), index|
      unless key_node.is_a?(Psych::Nodes::Scalar)
        raise DuplicateJSONKeyError, "JSON object key at #{path}[#{index}] is not a string"
      end

      key = key_node.value
      raise DuplicateJSONKeyError, "duplicate JSON object key at #{path}: #{key}" if seen.key?(key)

      seen[key] = true
      reject_duplicate_json_keys!(value_node, "#{path}.#{key}")
    end
  when Psych::Nodes::Sequence
    node.children.each_with_index do |child, index|
      reject_duplicate_json_keys!(child, "#{path}[#{index}]")
    end
  end
end

# SemVer 2.0.0, including the pre-release form used by branch candidates
# (for example, 0.1.3-ci.42). Numeric identifiers may not have leading zeroes.
SEMVER = /\A
  (?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)
  (?:-
    (?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)
    (?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*
  )?
  (?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?
\z/x
COMMIT = /\A[0-9a-f]{40}\z/
CHECKSUM_LINE = /\A([0-9a-f]{64})  ([0-9A-Za-z][0-9A-Za-z._+-]*)\z/
RELEASE_ARCHIVE = /\A(?:upmctl_|kubespray-upm-bootstrap_).+\.tar\.gz\z/

def fail!(message)
  warn "release-candidate: #{message}"
  exit 1
end

def regular_file!(path, label)
  return if path.file? && !path.symlink?

  fail!("#{label} is missing or is not a regular non-symlink file: #{path}")
end

def read_checksums(path)
  contents = path.binread
  fail!("#{CHECKSUM_FILE} must not be empty") if contents.empty?
  fail!("#{CHECKSUM_FILE} must end with a newline") unless contents.end_with?("\n")

  entries = {}
  contents.lines(chomp: true).each_with_index do |line, index|
    number = index + 1
    match = line.match(CHECKSUM_LINE)
    fail!("invalid #{CHECKSUM_FILE} entry at line #{number}") unless match

    sha, name = match.captures
    fail!("duplicate #{CHECKSUM_FILE} entry for #{name}") if entries.key?(name)
    fail!("#{CHECKSUM_FILE} must not contain itself") if name == CHECKSUM_FILE
    if name == DEFAULT_MANIFEST_FILE
      fail!("#{CHECKSUM_FILE} must not contain #{DEFAULT_MANIFEST_FILE}")
    end

    entries[name] = sha
  end
  entries
end

def expected_artifacts(version)
  {
    "upmctlLinuxAmd64Archive" => "upmctl_#{version}_linux_amd64.tar.gz",
    "bootstrapLinuxAmd64Archive" => "kubespray-upm-bootstrap_#{version}_linux_amd64.tar.gz",
  }
end

def expected_release_archives(version)
  [
    "upmctl_#{version}_darwin_arm64.tar.gz",
    "upmctl_#{version}_linux_amd64.tar.gz",
    "upmctl_#{version}_linux_arm64.tar.gz",
    "kubespray-upm-bootstrap_#{version}_linux_amd64.tar.gz",
  ]
end

def verify_release_archive_set!(dist, entries, version)
  expected_names = expected_release_archives(version).sort
  checksum_names = entries.keys.sort
  unless checksum_names == expected_names
    fail!("#{CHECKSUM_FILE} must contain exactly the four expected release archives")
  end

  disk_names = dist.children.map { |path| path.basename.to_s }.grep(RELEASE_ARCHIVE).sort
  return if disk_names == expected_names

  fail!("dist must contain exactly the four expected release archives")
end

def verify_checksum_entries!(dist, entries)
  entries.each do |name, expected_sha|
    path = dist.join(name)
    regular_file!(path, "checksummed artifact #{name}")
    actual_sha = Digest::SHA256.file(path).hexdigest
    fail!("artifact bytes do not match #{CHECKSUM_FILE} for #{name}") unless actual_sha == expected_sha
  end
end

def candidate_id(body)
  # Hash the complete, ordered candidate body rather than a caller-selected
  # subset. The API context, filenames and every binding field are therefore
  # part of the identity as well as the archive bytes.
  canonical_body = JSON.generate(body)
  "sha256:#{Digest::SHA256.hexdigest("#{canonical_body}\n")}"
end

def build_binding(dist, version, source_commit)
  fail!("version must be valid SemVer") unless version.is_a?(String) && version.match?(SEMVER)
  unless source_commit.is_a?(String) && source_commit.match?(COMMIT)
    fail!("source commit must be 40 lowercase hex")
  end
  fail!("dist must be a directory, not a symlink: #{dist}") unless dist.directory? && !dist.symlink?

  checksums_path = dist.join(CHECKSUM_FILE)
  regular_file!(checksums_path, CHECKSUM_FILE)
  entries = read_checksums(checksums_path)
  expected = expected_artifacts(version)
  verify_release_archive_set!(dist, entries, version)
  verify_checksum_entries!(dist, entries)

  artifacts = {}
  expected.each do |name, archive|
    artifacts[name] = {
      "archive" => archive,
      "version" => version,
      "sha256" => entries.fetch(archive),
      "sourceCommit" => source_commit,
    }
  end

  body = {
    "apiVersion" => API_VERSION,
    "kind" => KIND,
    "version" => version,
    "sourceCommit" => source_commit,
    "checksums" => {
      "file" => CHECKSUM_FILE,
      "sha256" => Digest::SHA256.file(checksums_path).hexdigest,
    },
    "artifacts" => artifacts,
  }

  {
    "apiVersion" => body.fetch("apiVersion"),
    "kind" => body.fetch("kind"),
    "candidateId" => candidate_id(body),
    "version" => body.fetch("version"),
    "sourceCommit" => body.fetch("sourceCommit"),
    "checksums" => body.fetch("checksums"),
    "artifacts" => body.fetch("artifacts"),
  }
end

def verify_manifest(manifest_path, dist)
  regular_file!(manifest_path, "release candidate manifest")
  contents = manifest_path.binread
  reject_duplicate_json_keys!(Psych.parse_stream(contents))
  parsed = JSON.parse(contents)
  fail!("manifest root must be a JSON object") unless parsed.is_a?(Hash)
  fail!("manifest apiVersion is not #{API_VERSION}") unless parsed["apiVersion"] == API_VERSION
  fail!("manifest kind is not #{KIND}") unless parsed["kind"] == KIND

  expected = build_binding(dist, parsed.fetch("version", ""), parsed.fetch("sourceCommit", ""))
  fail!("manifest does not match candidate archive bytes and context") unless parsed == expected
  canonical = "#{JSON.pretty_generate(expected)}\n"
  fail!("manifest bytes are not in canonical generated form") unless contents == canonical
  expected
rescue JSON::ParserError, Psych::SyntaxError, DuplicateJSONKeyError => e
  fail!("invalid release candidate manifest JSON: #{e.message}")
end

def validate_output!(output, dist, version)
  fail!("manifest output must be a direct child of dist") unless output.dirname == dist

  reserved = [CHECKSUM_FILE, *expected_release_archives(version)]
  fail!("manifest output collides with a release input: #{output.basename}") if reserved.include?(output.basename.to_s)
  if output.basename.to_s.match?(RELEASE_ARCHIVE)
    fail!("manifest output must not use a release archive name: #{output.basename}")
  end

  return unless output.exist? || output.symlink?
  return if output.file? && !output.symlink?

  fail!("existing manifest output is not a regular non-symlink file: #{output}")
end

def write_manifest(dist, version, source_commit, output)
  validate_output!(output, dist, version)
  binding = build_binding(dist, version, source_commit)
  temporary = Pathname.new("#{output}.tmp.#{Process.pid}")
  begin
    File.open(temporary, File::WRONLY | File::CREAT | File::EXCL, 0o644) do |file|
      file.write(JSON.pretty_generate(binding))
      file.write("\n")
      file.flush
      file.fsync
    end
    File.rename(temporary, output)
  ensure
    temporary.delete if temporary.exist? || temporary.symlink?
  end
  binding
end

def main(arguments)
  command, *command_arguments = arguments
  case command
  when "write"
    unless (3..4).cover?(command_arguments.length)
      fail!("usage: release-candidate.rb write DIST VERSION SOURCE_COMMIT [OUTPUT]")
    end
    dist = Pathname.new(command_arguments.fetch(0)).expand_path
    version = command_arguments.fetch(1)
    source_commit = command_arguments.fetch(2)
    output = Pathname.new(command_arguments[3] || dist.join(DEFAULT_MANIFEST_FILE)).expand_path
    binding = write_manifest(dist, version, source_commit, output)
    puts "release candidate written: #{binding.fetch('candidateId')}"
  when "verify"
    fail!("usage: release-candidate.rb verify MANIFEST DIST") unless command_arguments.length == 2
    manifest = Pathname.new(command_arguments.fetch(0)).expand_path
    dist = Pathname.new(command_arguments.fetch(1)).expand_path
    binding = verify_manifest(manifest, dist)
    puts "release candidate verified: #{binding.fetch('candidateId')}"
  else
    fail!("usage: release-candidate.rb write DIST VERSION SOURCE_COMMIT [OUTPUT] | verify MANIFEST DIST")
  end
end

begin
  main(ARGV)
rescue SystemCallError => e
  fail!("filesystem error: #{e.message}")
end
