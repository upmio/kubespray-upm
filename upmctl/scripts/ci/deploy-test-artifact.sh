#!/bin/sh
# Deploy a CI-built Linux amd64 candidate into an immutable, runner-owned
# test-host directory. It never touches /usr/local/bin/upmctl or the managed
# Vagrant/Kubernetes workspace.
set -eu

usage() {
	cat <<'EOF'
Usage: deploy-test-artifact.sh --artifact PATH --deployment-root PATH --commit SHA --version VERSION --candidate-id ID --checksums-sha256 SHA [options]

Options:
  --artifact PATH         Linux amd64 executable produced by the build job
  --deployment-root PATH Runner-owned root, for example /var/lib/upmctl/ci
  --commit SHA            Expected embedded runtime source commit (40 hexadecimal characters)
  --pipeline-id ID        CI pipeline ID used in the versioned directory
  --version VERSION       Expected version embedded in the executable
  --candidate-id ID       ReleaseCandidate identity (sha256:<64 lowercase hex>)
  --checksums-sha256 SHA  SHA-256 of the candidate SHA256SUMS bytes
  --report-dir PATH       Directory for deployment evidence (default: deployment-report)
  -h, --help              Show this help
EOF
}

die() {
	echo "deploy-test-artifact: $*" >&2
	exit 2
}

contains_control() {
	case "$1" in
	*[[:cntrl:]]*) return 0 ;;
	*) return 1 ;;
	esac
}

sha256_file() {
	sha256_file_output=
	if command -v sha256sum >/dev/null 2>&1; then
		sha256_file_output=$(sha256sum <"$1") || return 1
	elif command -v shasum >/dev/null 2>&1; then
		sha256_file_output=$(shasum -a 256 <"$1") || return 1
	else
		return 1
	fi
	sha256_file_digest=$(printf '%s\n' "$sha256_file_output" | awk '
		NR == 1 { digest = $1 }
		END {
			if (NR != 1 || length(digest) != 64 || digest ~ /[^0-9a-f]/) {
				exit 1
			}
			print digest
		}
	') || return 1
	[ -n "$sha256_file_digest" ] || return 1
	printf '%s\n' "$sha256_file_digest"
}

artifact=
deployment_root=
commit=
pipeline_id=${CI_PIPELINE_ID:-manual}
expected_version=
candidate_id=
checksums_sha256=
report_dir=deployment-report

while [ "$#" -gt 0 ]; do
	case "$1" in
	--artifact) [ "$#" -ge 2 ] || die "--artifact requires a value"; artifact=$2; shift 2 ;;
	--deployment-root) [ "$#" -ge 2 ] || die "--deployment-root requires a value"; deployment_root=$2; shift 2 ;;
	--commit) [ "$#" -ge 2 ] || die "--commit requires a value"; commit=$2; shift 2 ;;
	--pipeline-id) [ "$#" -ge 2 ] || die "--pipeline-id requires a value"; pipeline_id=$2; shift 2 ;;
	--version) [ "$#" -ge 2 ] || die "--version requires a value"; expected_version=$2; shift 2 ;;
	--candidate-id) [ "$#" -ge 2 ] || die "--candidate-id requires a value"; candidate_id=$2; shift 2 ;;
	--checksums-sha256) [ "$#" -ge 2 ] || die "--checksums-sha256 requires a value"; checksums_sha256=$2; shift 2 ;;
	--report-dir) [ "$#" -ge 2 ] || die "--report-dir requires a value"; report_dir=$2; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	*) die "unknown argument: $1" ;;
	esac
done

[ -n "$artifact" ] || die "--artifact is required"
[ -n "$deployment_root" ] || die "--deployment-root is required"
[ -n "$commit" ] || die "--commit is required"
[ -n "$expected_version" ] || die "--version is required"
[ -n "$candidate_id" ] || die "--candidate-id is required"
[ -n "$checksums_sha256" ] || die "--checksums-sha256 is required"
case "$artifact" in /*) ;; *) die "--artifact must be absolute" ;; esac
case "$deployment_root" in /*) ;; *) die "--deployment-root must be absolute" ;; esac
case "$report_dir" in /*) ;; *) die "--report-dir must be absolute" ;; esac
contains_control "$artifact" && die "--artifact contains a control character"
contains_control "$deployment_root" && die "--deployment-root contains a control character"
contains_control "$commit" && die "--commit contains a control character"
contains_control "$pipeline_id" && die "--pipeline-id contains a control character"
contains_control "$report_dir" && die "--report-dir contains a control character"
contains_control "$expected_version" && die "--version contains a control character"
contains_control "$candidate_id" && die "--candidate-id contains a control character"
contains_control "$checksums_sha256" && die "--checksums-sha256 contains a control character"
case "$commit" in
	????????????????????????????????????????) ;;
	*) die "--commit must be a 40-character hexadecimal SHA" ;;
esac
case "$commit" in *[!0123456789abcdef]*) die "--commit must be lowercase hexadecimal" ;; esac
case "$pipeline_id" in ''|*[!0123456789A-Za-z._-]*) die "--pipeline-id contains unsupported characters" ;; esac
case "$expected_version" in ''|*[!0123456789A-Za-z._+-]*) die "--version contains unsupported characters" ;; esac
printf '%s\n' "$candidate_id" | grep -Eq '^sha256:[0-9a-f]{64}$' || die "--candidate-id must be sha256:<64 lowercase hex>"
printf '%s\n' "$checksums_sha256" | grep -Eq '^[0-9a-f]{64}$' || die "--checksums-sha256 must be 64 lowercase hex"

[ -f "$artifact" ] || die "artifact is not a regular file: $artifact"
[ ! -L "$artifact" ] || die "artifact must not be a symlink: $artifact"
[ -x "$artifact" ] || die "artifact is not executable: $artifact"
[ ! -e "$deployment_root" ] || [ ! -L "$deployment_root" ] || die "deployment root must not be a symlink"

mkdir -p "$deployment_root/releases"
[ ! -L "$deployment_root/releases" ] || die "releases directory must not be a symlink"
report_parent=$(dirname "$report_dir")
mkdir -p "$report_parent"
[ ! -L "$report_parent" ] || die "report parent must not be a symlink"
[ ! -e "$report_dir" ] && [ ! -L "$report_dir" ] || die "report directory already exists: $report_dir"

artifact_sha=$(sha256_file "$artifact") || die "unable to hash source artifact with sha256sum or shasum"
release_dir="$deployment_root/releases/$commit/$pipeline_id"
release_parent=$(dirname "$release_dir")
mkdir -p "$release_parent"
[ ! -L "$release_parent" ] || die "release parent must not be a symlink"

umask 077
stage=$(mktemp -d "$deployment_root/.deploy.XXXXXX")
cleanup() { [ -z "${stage:-}" ] || rm -rf "$stage"; }
trap cleanup EXIT HUP INT TERM

install -m 0755 "$artifact" "$stage/upmctl"
stage_sha=$(sha256_file "$stage/upmctl") || die "unable to hash staged artifact"
if [ "$stage_sha" != "$artifact_sha" ]; then
	artifact_sha_after=$(sha256_file "$artifact" 2>/dev/null || printf unavailable)
	artifact_bytes=$(wc -c <"$artifact" | tr -d '[:space:]')
	stage_bytes=$(wc -c <"$stage/upmctl" | tr -d '[:space:]')
	if cmp -s "$artifact" "$stage/upmctl"; then
		byte_equal=yes
	else
		byte_equal=no
	fi
	install_path=$(command -v install 2>/dev/null || printf unavailable)
	if command -v sha256sum >/dev/null 2>&1; then
		checksum_path=$(command -v sha256sum)
	elif command -v shasum >/dev/null 2>&1; then
		checksum_path=$(command -v shasum)
	else
		checksum_path=unavailable
	fi
	die "staged artifact checksum differs from source: source-before=$artifact_sha source-after=$artifact_sha_after staged=$stage_sha source-bytes=$artifact_bytes staged-bytes=$stage_bytes byte-equal=$byte_equal install=$install_path checksum=$checksum_path"
fi

version_json=$stage/version.json
version_stderr=$stage/version.stderr
set +e
"$stage/upmctl" --output json --request-id "cd-deploy-version-${pipeline_id}" \
	--log-file "$stage/runtime.jsonl" version >"$version_json" 2>"$version_stderr"
version_rc=$?
set -e
[ "$version_rc" -eq 0 ] || die "candidate version command failed with exit $version_rc"
grep -F '"kind": "Version"' "$version_json" >/dev/null || die "candidate version output is not a Version envelope"

json_field() {
	field=$1
	sed -n 's/.*"'"$field"'"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_json" | sed -n '1p'
}
actual_commit=$(json_field gitCommit)
actual_version=$(json_field version)
actual_platform=$(json_field platform)
[ "$actual_commit" = "$commit" ] || die "candidate gitCommit=$actual_commit, expected $commit"
[ "$actual_platform" = "linux/amd64" ] || die "candidate platform=$actual_platform, expected linux/amd64"
if [ -n "$expected_version" ] && [ "$actual_version" != "$expected_version" ]; then
	die "candidate version=$actual_version, expected $expected_version"
fi

capabilities_json=$stage/capabilities.json
capabilities_stderr=$stage/capabilities.stderr
set +e
"$stage/upmctl" --output json --request-id "cd-deploy-capabilities-${pipeline_id}" \
	--log-file "$stage/runtime.jsonl" capabilities >"$capabilities_json" 2>"$capabilities_stderr"
capabilities_rc=$?
set -e
[ "$capabilities_rc" -eq 0 ] || die "candidate capabilities command failed with exit $capabilities_rc"
grep -F '"kind": "Capabilities"' "$capabilities_json" >/dev/null || die "candidate capabilities output is invalid"

if [ -e "$release_dir" ] || [ -L "$release_dir" ]; then
	[ ! -L "$release_dir" ] || die "release directory is a symlink: $release_dir"
	[ -f "$release_dir/upmctl" ] || die "existing release directory is incomplete: $release_dir"
	existing_sha=$(sha256_file "$release_dir/upmctl") || die "unable to hash existing release"
	[ "$existing_sha" = "$artifact_sha" ] || die "release already exists with a different checksum"
	rm -rf "$stage"
	stage=
else
	mv "$stage" "$release_dir"
	stage=
fi

mkdir "$report_dir"
chmod 0700 "$report_dir"
cp "$release_dir/version.json" "$report_dir/version.json"
cp "$release_dir/capabilities.json" "$report_dir/capabilities.json"
cp "$release_dir/runtime.jsonl" "$report_dir/runtime.jsonl"
printf '%s  %s\n' "$artifact_sha" "$release_dir/upmctl" >"$report_dir/artifact-sha256.txt"
cat >"$report_dir/deployment.env" <<EOF
UPMCTL_DEPLOYMENT_DIR=$release_dir
UPMCTL_DEPLOYED_BINARY=$release_dir/upmctl
UPMCTL_CANDIDATE_SHA256=$artifact_sha
UPMCTL_CANDIDATE_COMMIT=$commit
UPMCTL_CANDIDATE_VERSION=$actual_version
UPMCTL_RELEASE_CANDIDATE_ID=$candidate_id
UPMCTL_RELEASE_CHECKSUMS_SHA256=$checksums_sha256
EOF
ruby -rjson - "$report_dir/deployment.json" "$deployment_root" "$release_dir" \
	"$release_dir/upmctl" "$artifact_sha" "$candidate_id" "$checksums_sha256" \
	"$actual_commit" "$actual_version" "$actual_platform" "$pipeline_id" <<'RUBY'
path, deployment_root, deployment_directory, binary, sha256, candidate_id,
  checksums_sha256, commit, version, platform, pipeline_id = ARGV
payload = {
  "kind" => "UpmctlTestArtifactDeployment",
  "deploymentRoot" => deployment_root,
  "deploymentDirectory" => deployment_directory,
  "binary" => binary,
  "sha256" => sha256,
  "candidateId" => candidate_id,
  "checksumsSha256" => checksums_sha256,
  "commit" => commit,
  "version" => version,
  "platform" => platform,
  "pipelineId" => pipeline_id,
}
File.open(path, File::WRONLY | File::CREAT | File::EXCL, 0o600) do |file|
  file.write(JSON.pretty_generate(payload))
  file.write("\n")
  file.flush
  file.fsync
end
RUBY

printf 'deployed candidate: %s\n' "$release_dir/upmctl"
printf 'sha256: %s\n' "$artifact_sha"
printf 'version: %s\n' "$actual_version"
printf 'commit: %s\n' "$actual_commit"
printf 'report: %s\n' "$report_dir"
