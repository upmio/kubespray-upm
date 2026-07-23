#!/bin/sh
# Run read-only acceptance against the candidate deployed by deploy-test-artifact.sh.
# It never grants/revokes Approval, applies a Plan, or invokes a mutating command.
set -eu

usage() {
	cat <<'EOF'
Usage: cd-real-environment.sh --binary PATH --workspace PATH --report-dir PATH --expected-commit SHA [options]

Options:
  --binary PATH           deployed candidate executable
  --workspace PATH        explicitly adopted managed workspace
  --report-dir PATH       new directory for the complete CD report
  --expected-commit SHA   commit embedded in the candidate
  --node k8s-N            node used for VM inspection (default: k8s-3)
  --pipeline-id ID        pipeline identifier recorded in the report
  -h, --help              Show this help

The suite validates the candidate checksum, version/capabilities, managed
context, configuration, environment status, VM inventory/inspection and the
read-only CLI contract. It compares passive VM/libvirt/Kubernetes snapshots.
Exit 0 is PASS, 3 is BLOCKED, and 1 is FAIL.
EOF
}

die() {
	echo "cd-real-environment: $*" >&2
	exit 2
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

binary=
workspace=
report_dir=
expected_commit=
node=k8s-3
pipeline_id=$(printenv CI_PIPELINE_ID 2>/dev/null || printf manual)

while [ "$#" -gt 0 ]; do
	case "$1" in
	--binary) [ "$#" -ge 2 ] || die "--binary requires a value"; binary=$2; shift 2 ;;
	--workspace) [ "$#" -ge 2 ] || die "--workspace requires a value"; workspace=$2; shift 2 ;;
	--report-dir) [ "$#" -ge 2 ] || die "--report-dir requires a value"; report_dir=$2; shift 2 ;;
	--expected-commit) [ "$#" -ge 2 ] || die "--expected-commit requires a value"; expected_commit=$2; shift 2 ;;
	--node) [ "$#" -ge 2 ] || die "--node requires a value"; node=$2; shift 2 ;;
	--pipeline-id) [ "$#" -ge 2 ] || die "--pipeline-id requires a value"; pipeline_id=$2; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	*) die "unknown argument: $1" ;;
	esac
done

[ -n "$binary" ] || die "--binary is required"
[ -n "$workspace" ] || die "--workspace is required"
[ -n "$report_dir" ] || die "--report-dir is required"
[ -n "$expected_commit" ] || die "--expected-commit is required"
case "$binary" in /*) ;; *) die "--binary must be absolute" ;; esac
case "$workspace" in /*) ;; *) die "--workspace must be absolute" ;; esac
case "$report_dir" in /*) ;; *) die "--report-dir must be absolute" ;; esac
case "$expected_commit" in
	????????????????????????????????????????) ;;
	*) die "--expected-commit must be a 40-character hexadecimal SHA" ;;
esac
case "$expected_commit" in *[!0123456789abcdefABCDEF]*) die "--expected-commit must be hexadecimal" ;; esac
case "$node" in k8s-[1-8]) ;; *) die "--node must be k8s-1 through k8s-8" ;; esac
[ -f "$binary" ] && [ ! -L "$binary" ] && [ -x "$binary" ] || die "binary must be a real executable"
[ -d "$workspace" ] && [ ! -L "$workspace" ] || die "workspace must be a real directory"
[ ! -e "$report_dir" ] && [ ! -L "$report_dir" ] || die "report directory already exists"
[ -d "$(dirname "$report_dir")" ] || die "report parent does not exist"

umask 077
mkdir "$report_dir"
chmod 0700 "$report_dir"
mkdir "$report_dir/commands" "$report_dir/snapshots"
binary_sha=$(sha256_file "$binary") || die "sha256sum or shasum is required"

version_json=$report_dir/commands/candidate-version.json
version_stderr=$report_dir/commands/candidate-version.stderr
runtime_log=$report_dir/runtime.jsonl
set +e
"$binary" --output json --request-id "cd-\${pipeline_id}-version" --log-file "$runtime_log" version >"$version_json" 2>"$version_stderr"
version_rc=$?
set -e
[ "$version_rc" -eq 0 ] || die "candidate version exited $version_rc"
grep -F '"kind": "Version"' "$version_json" >/dev/null || die "candidate version envelope is invalid"
json_field() {
	field=$1
	sed -n 's/.*"'"$field"'"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$version_json" | sed -n '1p'
}
actual_commit=$(json_field gitCommit)
actual_platform=$(json_field platform)
actual_version=$(json_field version)
[ "$actual_commit" = "$expected_commit" ] || die "candidate gitCommit=$actual_commit, expected $expected_commit"
[ "$actual_platform" = "linux/amd64" ] || die "candidate platform=$actual_platform, expected linux/amd64"

capabilities_json=$report_dir/commands/candidate-capabilities.json
capabilities_stderr=$report_dir/commands/candidate-capabilities.stderr
set +e
"$binary" --output json --request-id "cd-\${pipeline_id}-capabilities" --log-file "$runtime_log" capabilities >"$capabilities_json" 2>"$capabilities_stderr"
capabilities_rc=$?
set -e
[ "$capabilities_rc" -eq 0 ] || die "candidate capabilities exited $capabilities_rc"
grep -F '"kind": "Capabilities"' "$capabilities_json" >/dev/null || die "candidate capabilities envelope is invalid"

snapshot_control_state() {
	destination=$1
	if [ ! -e "$workspace/.upmctl" ]; then
		printf '%s\n' ABSENT >"$destination"
		return
	fi
	find "$workspace/.upmctl" -type f -print | LC_ALL=C sort | while IFS= read -r path; do
		relative=$(printf '%s\n' "$path" | sed 's|^'"$workspace"'/||')
		printf '%s  %s\n' "$(sha256_file "$path")" "$relative"
	done >"$destination"
}

snapshot_vagrant() {
	destination=$1
	if ! command -v vagrant >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$destination"; return; fi
	set +e
	(cd "$workspace" && vagrant status --machine-readable 2>&1) | cut -d, -f2- | LC_ALL=C sort >"$destination"
	rc=$?
	set -e
	printf 'exitCode=%s\n' "$rc" >>"$destination"
}

snapshot_libvirt() {
	destination=$1
	if ! command -v virsh >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$destination"; return; fi
	{
		virsh uri 2>&1
		virsh list --all --name 2>/dev/null | sed '/^$/d' | LC_ALL=C sort | while IFS= read -r domain; do
			printf 'domain=%s uuid=%s state=%s\n' "$domain" "$(virsh domuuid "$domain" 2>/dev/null || printf unavailable)" "$(virsh domstate "$domain" 2>/dev/null | tr '\n' ' ' || printf unavailable)"
		done
	} >"$destination"
}

snapshot_kubernetes() {
	destination=$1
	kubeconfig=
	for candidate in "$workspace/inventory/sample/artifacts/admin.conf" "$workspace/artifacts/admin.conf" "$workspace/inventory/artifacts/admin.conf"; do
		if [ -f "$candidate" ] && [ ! -L "$candidate" ]; then kubeconfig=$candidate; break; fi
	done
	if [ -z "$kubeconfig" ] || ! command -v kubectl >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$destination"; return; fi
	set +e
	kubectl --kubeconfig "$kubeconfig" get nodes -o custom-columns='NAME:.metadata.name,UID:.metadata.uid,INTERNAL_IP:.status.addresses[?(@.type=="InternalIP")].address' --no-headers 2>&1 | LC_ALL=C sort >"$destination"
	rc=$?
	set -e
	printf 'exitCode=%s\n' "$rc" >>"$destination"
}

snapshot_all() {
	prefix=$1
	snapshot_control_state "$report_dir/snapshots/$prefix-control-state.sha256"
	snapshot_vagrant "$report_dir/snapshots/$prefix-vagrant.txt"
	snapshot_libvirt "$report_dir/snapshots/$prefix-libvirt.txt"
	snapshot_kubernetes "$report_dir/snapshots/$prefix-kubernetes.txt"
}

snapshot_all before
validator=$(printenv UPMCTL_VALIDATOR 2>/dev/null || true)
if [ -z "$validator" ]; then
	validator=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)/../validate-test-environment.sh
fi
[ -f "$validator" ] && [ ! -L "$validator" ] && [ -x "$validator" ] || die "validator is not executable: $validator"
coverage_dir=$report_dir/coverage
set +e
UPMCTL_BIN="$binary" "$validator" --workspace "$workspace" --report-dir "$coverage_dir" --node "$node" >"$report_dir/validator.stdout" 2>"$report_dir/validator.stderr"
validator_rc=$?
set -e

snapshot_all after
: >"$report_dir/snapshot-comparison.tsv"
for name in control-state.sha256 vagrant.txt libvirt.txt kubernetes.txt; do
	if cmp -s "$report_dir/snapshots/before-$name" "$report_dir/snapshots/after-$name"; then
		printf '%s\tUNCHANGED\n' "$name" >>"$report_dir/snapshot-comparison.tsv"
	else
		printf '%s\tCHANGED\n' "$name" >>"$report_dir/snapshot-comparison.tsv"
	fi
done

safety_failure=0
if grep -F '	CHANGED' "$report_dir/snapshot-comparison.tsv" >/dev/null 2>&1; then safety_failure=1; fi
runtime_evidence="$coverage_dir/runtime.jsonl"
for forbidden in 'approval grant' 'approval revoke' 'apply' 'vagrant up' 'vagrant halt' 'vagrant destroy' 'virsh start' 'virsh shutdown' 'virsh destroy' 'kubectl apply' 'kubectl delete' 'kubectl drain'; do
	if grep -F '"command":"'"$forbidden"'"' "$runtime_log" "$runtime_evidence" >/dev/null 2>&1; then
		safety_failure=1
		printf 'forbidden-command\t%s\n' "$forbidden" >>"$report_dir/snapshot-comparison.tsv"
	fi
done

case "$validator_rc:$safety_failure" in
0:0) verdict=PASS; result_rc=0 ;;
3:0) verdict=BLOCKED; result_rc=3 ;;
*) verdict=FAIL; result_rc=1 ;;
esac

host_name=$(hostname 2>/dev/null || uname -n)
cat >"$report_dir/cd-report.md" <<EOF
# upmctl CD real-environment acceptance report

- Verdict: **$verdict**
- Pipeline: $pipeline_id
- Candidate version: $actual_version
- Candidate commit: $actual_commit
- Candidate platform: $actual_platform
- Candidate SHA-256: $binary_sha
- Host: $host_name
- Workspace: $workspace
- Validator exit: $validator_rc
- Snapshot changes or forbidden commands: $safety_failure

The validator covers version, capabilities, managed context, config validation,
environment status, VM list and VM inspection. Its report and per-command JSON
are under coverage/. This CD gate does not grant/revoke Approval, apply a Plan,
or call a mutating Vagrant, virsh or kubectl command.
EOF

evidence=$report_dir/evidence-sha256.txt
: >"$evidence"
for file in "$report_dir/cd-report.md" "$runtime_log" "$report_dir/validator.stdout" "$report_dir/validator.stderr" "$report_dir/snapshot-comparison.tsv" "$report_dir/coverage/validation-report.md"; do
	[ -f "$file" ] || continue
	relative=$(printf '%s\n' "$file" | sed 's|^'"$report_dir"'/||')
	printf '%s  %s\n' "$(sha256_file "$file")" "$relative" >>"$evidence"
done

printf 'upmctl CD real-environment validation: %s\n' "$verdict"
printf 'report: %s\n' "$report_dir/cd-report.md"
printf 'evidence: %s\n' "$report_dir"
exit "$result_rc"
