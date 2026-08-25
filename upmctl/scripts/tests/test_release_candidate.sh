#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
candidate_script=$project_dir/scripts/release-candidate.rb
checksum_script=$project_dir/scripts/write-checksums.sh
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT HUP INT TERM

version=0.1.3
source_commit=0123456789abcdef0123456789abcdef01234567
other_commit=89abcdef0123456789abcdef0123456789abcdef

die() {
	echo "$*" >&2
	exit 1
}

assert_rejected() {
	label=$1
	shift
	output=$temp/rejected.out
	if "$@" >"$output" 2>&1; then
		die "release candidate accepted $label"
	fi
	grep -F 'release-candidate:' "$output" >/dev/null || {
		echo "release candidate did not explain rejection for $label" >&2
		sed -n '1,20p' "$output" >&2
		exit 1
	}
}

make_dist() {
	target=$1
	release_version=$2
	mkdir -p "$target"
	printf 'upmctl darwin/arm64 %s\n' "$release_version" >"$target/upmctl_${release_version}_darwin_arm64.tar.gz"
	printf 'upmctl linux/amd64 %s\n' "$release_version" >"$target/upmctl_${release_version}_linux_amd64.tar.gz"
	printf 'upmctl linux/arm64 %s\n' "$release_version" >"$target/upmctl_${release_version}_linux_arm64.tar.gz"
	printf 'bootstrap linux/amd64 %s\n' "$release_version" >"$target/kubespray-upm-bootstrap_${release_version}_linux_amd64.tar.gz"
	"$checksum_script" "$target" "$target/SHA256SUMS"
}

clone_dist() {
	target=$1
	cp -R "$dist" "$target"
	rm -f "$target/release-candidate.json"
}

manifest_id() {
	ruby -rjson -e 'print JSON.parse(File.binread(ARGV.fetch(0))).fetch("candidateId")' "$1"
}

dist=$temp/dist
make_dist "$dist" "$version"
manifest=$dist/release-candidate.json

# The happy path is deterministic and remains verifiable after rewriting an
# existing regular manifest.
"$candidate_script" write "$dist" "$version" "$source_commit" >/dev/null
cp "$manifest" "$temp/first.json"
"$candidate_script" verify "$manifest" "$dist" >/dev/null
"$candidate_script" write "$dist" "$version" "$source_commit" >/dev/null
cmp "$temp/first.json" "$manifest"
baseline_id=$(manifest_id "$manifest")

ruby -rjson - "$manifest" "$version" "$source_commit" <<'RUBY'
manifest = JSON.parse(File.binread(ARGV.fetch(0)))
abort "wrong apiVersion" unless manifest["apiVersion"] == "upmctl.release/v1alpha1"
abort "wrong candidate kind" unless manifest["kind"] == "ReleaseCandidate"
abort "wrong candidate version" unless manifest["version"] == ARGV.fetch(1)
abort "wrong candidate commit" unless manifest["sourceCommit"] == ARGV.fetch(2)
abort "invalid candidate id" unless manifest["candidateId"].match?(/\Asha256:[0-9a-f]{64}\z/)
expected = %w[bootstrapLinuxAmd64Archive upmctlLinuxAmd64Archive]
abort "missing tested archives" unless manifest.fetch("artifacts").keys.sort == expected
abort "wrong checksum file" unless manifest.dig("checksums", "file") == "SHA256SUMS"
RUBY

# Full SemVer is accepted for CI candidates, while malformed or ambiguous
# versions and non-canonical source commits fail before archive selection.
prerelease_version=1.2.3-rc.1+build.7
prerelease_dist=$temp/prerelease
make_dist "$prerelease_dist" "$prerelease_version"
"$candidate_script" write "$prerelease_dist" "$prerelease_version" "$source_commit" >/dev/null
"$candidate_script" verify "$prerelease_dist/release-candidate.json" "$prerelease_dist" >/dev/null

for invalid_version in 1.2 01.2.3 1.02.3 1.2.03 1.2.3- 1.2.3-01 1.2.3+ 1.2.3_bad v1.2.3; do
	assert_rejected "invalid version $invalid_version" \
		"$candidate_script" write "$dist" "$invalid_version" "$source_commit" "$dist/invalid-version.json"
done

uppercase_commit=$(printf '%s' "$source_commit" | tr 'a-f' 'A-F')
assert_rejected 'uppercase source commit' "$candidate_script" write "$dist" "$version" "$uppercase_commit" "$dist/uppercase.json"
assert_rejected 'short source commit' "$candidate_script" write "$dist" "$version" "${source_commit%?}" "$dist/short.json"
assert_rejected 'non-hex source commit' "$candidate_script" write "$dist" "$version" "z${source_commit#?}" "$dist/nonhex.json"

# SHA256SUMS is a strict four-archive contract: exact syntax, no duplicates,
# no missing/extra entries, and every declared digest is checked against bytes.
bad=$temp/checksum-duplicate
clone_dist "$bad"
sed -n '1p;p' "$bad/SHA256SUMS" >"$bad/SHA256SUMS.new"
mv "$bad/SHA256SUMS.new" "$bad/SHA256SUMS"
assert_rejected 'duplicate checksum entry' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-format
clone_dist "$bad"
printf '%s\n' 'not-a-checksum' >>"$bad/SHA256SUMS"
assert_rejected 'malformed checksum line' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-path
clone_dist "$bad"
printf '%064d  nested/archive.tar.gz\n' 0 >>"$bad/SHA256SUMS"
assert_rejected 'checksum path instead of basename' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-empty-line
clone_dist "$bad"
printf '\n' >>"$bad/SHA256SUMS"
assert_rejected 'blank checksum line' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-no-newline
clone_dist "$bad"
ruby -e 'path=ARGV.fetch(0); File.binwrite(path, File.binread(path).chomp)' "$bad/SHA256SUMS"
assert_rejected 'checksum file without trailing newline' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-missing
clone_dist "$bad"
grep -v "upmctl_${version}_linux_amd64.tar.gz" "$bad/SHA256SUMS" >"$bad/SHA256SUMS.new"
mv "$bad/SHA256SUMS.new" "$bad/SHA256SUMS"
assert_rejected 'missing critical checksum entry' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-extra
clone_dist "$bad"
printf '%064d  upmctl_9.9.9_linux_amd64.tar.gz\n' 0 >>"$bad/SHA256SUMS"
assert_rejected 'extra critical checksum entry' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/archive-missing
clone_dist "$bad"
rm -f "$bad/upmctl_${version}_linux_amd64.tar.gz"
assert_rejected 'missing critical archive' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/archive-extra
clone_dist "$bad"
cp "$bad/upmctl_${version}_linux_amd64.tar.gz" "$bad/upmctl_9.9.9_linux_amd64.tar.gz"
assert_rejected 'extra critical archive' "$candidate_script" write "$bad" "$version" "$source_commit"

# A non-amd64 archive is part of the top-level checksum binding too. Replacing
# it after manifest creation without updating SHA256SUMS must invalidate verify.
bad=$temp/non-amd64-tamper
clone_dist "$bad"
cp "$manifest" "$bad/release-candidate.json"
printf '%s\n' tampered >>"$bad/upmctl_${version}_darwin_arm64.tar.gz"
assert_rejected 'tampered non-amd64 archive bytes' \
	"$candidate_script" verify "$bad/release-candidate.json" "$bad"

# Every filesystem input is constrained to the expected regular, non-symlink
# type. Directories stand in for other non-regular types without risking FIFO
# blocking in the test suite.
ln -s "$dist" "$temp/dist-link"
assert_rejected 'symlink dist' "$candidate_script" write "$temp/dist-link" "$version" "$source_commit"
printf '%s\n' not-a-directory >"$temp/dist-file"
assert_rejected 'non-directory dist' "$candidate_script" write "$temp/dist-file" "$version" "$source_commit"

bad=$temp/checksum-symlink
clone_dist "$bad"
mv "$bad/SHA256SUMS" "$temp/real-checksums"
ln -s "$temp/real-checksums" "$bad/SHA256SUMS"
assert_rejected 'symlink SHA256SUMS' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/checksum-directory
clone_dist "$bad"
rm -f "$bad/SHA256SUMS"
mkdir "$bad/SHA256SUMS"
assert_rejected 'non-regular SHA256SUMS' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/archive-symlink
clone_dist "$bad"
archive=$bad/upmctl_${version}_linux_amd64.tar.gz
mv "$archive" "$temp/real-archive"
ln -s "$temp/real-archive" "$archive"
assert_rejected 'symlink archive' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/archive-directory
clone_dist "$bad"
archive=$bad/upmctl_${version}_linux_amd64.tar.gz
rm -f "$archive"
mkdir "$archive"
assert_rejected 'non-regular archive' "$candidate_script" write "$bad" "$version" "$source_commit"

ln -s "$manifest" "$temp/manifest-link.json"
assert_rejected 'symlink manifest' "$candidate_script" verify "$temp/manifest-link.json" "$dist"
mkdir "$temp/manifest-directory.json"
assert_rejected 'non-regular manifest' "$candidate_script" verify "$temp/manifest-directory.json" "$dist"

bad=$temp/output-symlink
clone_dist "$bad"
ln -s "$temp/first.json" "$bad/release-candidate.json"
assert_rejected 'symlink manifest output' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/output-directory
clone_dist "$bad"
mkdir "$bad/release-candidate.json"
assert_rejected 'non-regular manifest output' "$candidate_script" write "$bad" "$version" "$source_commit"

bad=$temp/output-boundary
clone_dist "$bad"
assert_rejected 'manifest output outside dist' \
	"$candidate_script" write "$bad" "$version" "$source_commit" "$temp/outside.json"
assert_rejected 'manifest output colliding with SHA256SUMS' \
	"$candidate_script" write "$bad" "$version" "$source_commit" "$bad/SHA256SUMS"
assert_rejected 'manifest output colliding with non-amd64 archive' \
	"$candidate_script" write "$bad" "$version" "$source_commit" "$bad/upmctl_${version}_darwin_arm64.tar.gz"
assert_rejected 'manifest output using another archive name' \
	"$candidate_script" write "$bad" "$version" "$source_commit" "$bad/upmctl_notes.tar.gz"

# Exact manifest equality protects the API context and every binding field,
# including candidateId. A caller cannot repair one shallow field and bypass
# recomputation by the deep module.
tamper_manifest() {
	mutation=$1
	tampered=$temp/manifest-$mutation.json
	ruby -rjson - "$manifest" "$tampered" "$mutation" <<'RUBY'
manifest = JSON.parse(File.binread(ARGV.fetch(0)))
case ARGV.fetch(2)
when "api-version" then manifest["apiVersion"] = "upmctl.release/v9"
when "kind" then manifest["kind"] = "OtherCandidate"
when "candidate-id" then manifest["candidateId"] = "sha256:#{"0" * 64}"
when "version-type" then manifest["version"] = 13
when "source-commit" then manifest["sourceCommit"] = "f" * 40
when "checksum-file" then manifest["checksums"]["file"] = "OTHER"
when "checksum-sha" then manifest["checksums"]["sha256"] = "0" * 64
when "archive-name" then manifest["artifacts"]["upmctlLinuxAmd64Archive"]["archive"] = "other.tar.gz"
when "archive-sha" then manifest["artifacts"]["upmctlLinuxAmd64Archive"]["sha256"] = "0" * 64
when "archive-commit" then manifest["artifacts"]["upmctlLinuxAmd64Archive"]["sourceCommit"] = "f" * 40
when "extra-field" then manifest["unexpected"] = true
when "missing-field" then manifest.delete("candidateId")
else abort "unknown mutation"
end
File.binwrite(ARGV.fetch(1), JSON.pretty_generate(manifest) + "\n")
RUBY
	assert_rejected "tampered manifest field $mutation" "$candidate_script" verify "$tampered" "$dist"
}

for mutation in api-version kind candidate-id version-type source-commit checksum-file checksum-sha archive-name archive-sha archive-commit extra-field missing-field; do
	tamper_manifest "$mutation"
done
printf '{\n' >"$temp/malformed.json"
assert_rejected 'malformed manifest JSON' "$candidate_script" verify "$temp/malformed.json" "$dist"
printf '[]\n' >"$temp/array.json"
assert_rejected 'non-object manifest JSON' "$candidate_script" verify "$temp/array.json" "$dist"

# The persisted manifest is a byte-canonical artifact, not merely a parsed
# JSON object. Duplicate keys (including a shadowed valid final value) and
# alternate serialization must not create a second raw-byte representation
# for the same candidate identity.
ruby -rjson - "$manifest" "$temp/noncanonical.json" <<'RUBY'
value = JSON.parse(File.binread(ARGV.fetch(0)))
File.binwrite(ARGV.fetch(1), "#{JSON.generate(value)}\n")
RUBY
assert_rejected 'non-canonical manifest serialization' \
	"$candidate_script" verify "$temp/noncanonical.json" "$dist"

ruby - "$manifest" "$temp/duplicate-key.json" <<'RUBY'
contents = File.binread(ARGV.fetch(0))
needle = %(  "kind": "ReleaseCandidate",)
replacement = %(  "kind": "ShadowedCandidate",\n  "kind": "ReleaseCandidate",)
abort "kind line not found" unless contents.sub!(needle, replacement)
File.binwrite(ARGV.fetch(1), contents)
RUBY
assert_rejected 'duplicate manifest JSON key' \
	"$candidate_script" verify "$temp/duplicate-key.json" "$dist"

# candidateId is a domain-separated digest of the complete candidate body.
# Each independent identity input changes it, while the resulting candidate
# remains internally verifiable.
source_dist=$temp/source-change
clone_dist "$source_dist"
"$candidate_script" write "$source_dist" "$version" "$other_commit" >/dev/null
source_id=$(manifest_id "$source_dist/release-candidate.json")
[ "$source_id" != "$baseline_id" ] || die 'source commit did not change candidateId'
"$candidate_script" verify "$source_dist/release-candidate.json" "$source_dist" >/dev/null

version_dist=$temp/version-change
other_version=0.1.4
make_dist "$version_dist" "$other_version"
"$candidate_script" write "$version_dist" "$other_version" "$source_commit" >/dev/null
version_id=$(manifest_id "$version_dist/release-candidate.json")
[ "$version_id" != "$baseline_id" ] || die 'version did not change candidateId'
"$candidate_script" verify "$version_dist/release-candidate.json" "$version_dist" >/dev/null

checksum_dist=$temp/checksum-change
clone_dist "$checksum_dist"
awk '{ lines[NR] = $0 } END { for (i = NR; i >= 1; i--) print lines[i] }' \
	"$checksum_dist/SHA256SUMS" >"$checksum_dist/SHA256SUMS.new"
mv "$checksum_dist/SHA256SUMS.new" "$checksum_dist/SHA256SUMS"
"$candidate_script" write "$checksum_dist" "$version" "$source_commit" >/dev/null
checksum_id=$(manifest_id "$checksum_dist/release-candidate.json")
[ "$checksum_id" != "$baseline_id" ] || die 'SHA256SUMS digest did not change candidateId'
"$candidate_script" verify "$checksum_dist/release-candidate.json" "$checksum_dist" >/dev/null

archive_dist=$temp/archive-change
clone_dist "$archive_dist"
printf '%s\n' changed >>"$archive_dist/upmctl_${version}_linux_amd64.tar.gz"
"$checksum_script" "$archive_dist" "$archive_dist/SHA256SUMS"
"$candidate_script" write "$archive_dist" "$version" "$source_commit" >/dev/null
archive_id=$(manifest_id "$archive_dist/release-candidate.json")
[ "$archive_id" != "$baseline_id" ] || die 'archive bytes did not change candidateId'
"$candidate_script" verify "$archive_dist/release-candidate.json" "$archive_dist" >/dev/null

assert_rejected 'old manifest against changed archive candidate' \
	"$candidate_script" verify "$manifest" "$archive_dist"

echo "release candidate manifest tests passed"
