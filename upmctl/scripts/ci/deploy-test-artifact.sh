#!/bin/sh
# Deploy a CI-built Linux amd64 candidate into an immutable, runner-owned
# test-host directory. It never touches /usr/local/bin/upmctl or the managed
# Vagrant/Kubernetes workspace.
set -eu

usage() {
	cat <<'EOF'
Usage: deploy-test-artifact.sh --artifact PATH --deployment-root PATH --commit SHA [options]

Options:
  --artifact PATH         Linux amd64 executable produced by the build job
  --deployment-root PATH Runner-owned root, for example /var/lib/upmctl/ci
  --commit SHA            Expected CI_COMMIT_SHA (40 hexadecimal characters)
  --pipeline-id ID        CI pipeline ID used in the versioned directory
  --version VERSION       Expected version embedded in the executable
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
	*'\n'*|*'\t'*) return 0 ;;
	*) return 1 ;;
	esac
}

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		return 1
	fi
}

artifact=
deployment_root=
commit=
pipeline_id=${CI_PIPELINE_ID:-manual}
expected_version=
report_dir=deployment-report

while [ "$#" -gt 0 ]; do
	case "$1" in
	--artifact) [ "$#" -ge 2 ] || die "--artifact requires a value"; artifact=$2; shift 2 ;;
	--deployment-root) [ "$#" -ge 2 ] || die "--deployment-root requires a value"; deployment_root=$2; shift 2 ;;
	--commit) [ "$#" -ge 2 ] || die "--commit requires a value"; commit=$2; shift 2 ;;
	--pipeline-id) [ "$#" -ge 2 ] || die "--pipeline-id requires a value"; pipeline_id=$2; shift 2 ;;
	--version) [ "$#" -ge 2 ] || die "--version requires a value"; expected_version=$2; shift 2 ;;
	--report-dir) [ "$#" -ge 2 ] || die "--report-dir requires a value"; report_dir=$2; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	*) die "unknown argument: $1" ;;
	esac
done

[ -n "$artifact" ] || die "--artifact is required"
[ -n "$deployment_root" ] || die "--deployment-root is required"
[ -n "$commit" ] || die "--commit is required"
case "$artifact" in /*) ;; *) die "--artifact must be absolute" ;; esac
case "$deployment_root" in /*) ;; *) die "--deployment-root must be absolute" ;; esac
case "$report_dir" in /*) ;; *) die "--report-dir must be absolute" ;; esac
contains_control "$artifact" && die "--artifact contains a control character"
contains_control "$deployment_root" && die "--deployment-root contains a control character"
contains_control "$commit" && die "--commit contains a control character"
contains_control "$pipeline_id" && die "--pipeline-id contains a control character"
contains_control "$report_dir" && die "--report-dir contains a control character"
case "$commit" in
	????????????????????????????????????????) ;;
	*) die "--commit must be a 40-character hexadecimal SHA" ;;
esac
case "$commit" in *[!0123456789abcdefABCDEF]*) die "--commit must be hexadecimal" ;; esac
case "$pipeline_id" in ''|*[!0123456789A-Za-z._-]*) die "--pipeline-id contains unsupported characters" ;; esac
case "$expected_version" in ''|*[!0123456789A-Za-z._+-]*) [ -z "$expected_version" ] || die "--version contains unsupported characters" ;; esac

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

artifact_sha=$(sha256_file "$artifact") || die "sha256sum or shasum is required"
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
[ "$stage_sha" = "$artifact_sha" ] || die "staged artifact checksum differs from source"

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
EOF
cat >"$report_dir/deployment.json" <<EOF
{
  "kind": "UpmctlTestArtifactDeployment",
  "deploymentRoot": "$deployment_root",
  "deploymentDirectory": "$release_dir",
  "binary": "$release_dir/upmctl",
  "sha256": "$artifact_sha",
  "commit": "$actual_commit",
  "version": "$actual_version",
  "platform": "$actual_platform",
  "pipelineId": "$pipeline_id"
}
EOF

printf 'deployed candidate: %s\n' "$release_dir/upmctl"
printf 'sha256: %s\n' "$artifact_sha"
printf 'version: %s\n' "$actual_version"
printf 'commit: %s\n' "$actual_commit"
printf 'report: %s\n' "$report_dir"
