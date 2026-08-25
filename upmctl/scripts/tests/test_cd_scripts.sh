#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
deploy="$script_dir/../ci/deploy-test-artifact.sh"
cd_suite="$script_dir/cd-real-environment.sh"
host_safe_suite="$script_dir/host-safe-cli-coverage.sh"
overall_suite="$script_dir/overall-readonly-integration.sh"
environment_validator="$script_dir/../validate-test-environment.sh"
fail() {
	echo "test_cd_scripts: $*" >&2
	exit 1
}
sh -n "$deploy" "$cd_suite" "$host_safe_suite" "$overall_suite" "$environment_validator"
if [ -x /usr/bin/install ]; then
	real_install=/usr/bin/install
else
	real_install=$(command -v install 2>/dev/null || :)
	case "$real_install" in
	/*) [ -x "$real_install" ] || fail "install is not executable: $real_install" ;;
	*) fail "install must resolve to an absolute executable" ;;
	esac
fi
real_sha256sum=$(command -v sha256sum 2>/dev/null || :)
case "$real_sha256sum" in
/*) [ -x "$real_sha256sum" ] || fail "sha256sum is not executable: $real_sha256sum" ;;
*) fail "sha256sum must resolve to an absolute executable" ;;
esac
for script in "$cd_suite" "$host_safe_suite" "$overall_suite" "$environment_validator"; do
	if grep -E 'virsh[[:space:]]+(uri|list|domuuid|domstate|dominfo|domblklist)([[:space:]]|$)' "$script" >/dev/null; then
		fail "libvirt observation is missing explicit qemu:///system URI: $script"
	fi
done

temp=$(mktemp -d "/tmp/upmctl-cd-scripts.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM
dependency_calls=$temp/dependency-calls
: >"$dependency_calls"
export FAKE_CALLS="$dependency_calls"
bin_dir=$temp/bin
mkdir -p "$bin_dir"
commit=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
candidate_id=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
checksums_sha256=cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
cat >"$bin_dir/upmctl" <<EOF
#!/bin/sh
set -eu
request=
log=
command=
while [ "\$#" -gt 0 ]; do
	case "\$1" in
	--request-id) request=\$2; shift 2 ;;
	--log-file) log=\$2; shift 2 ;;
	--output|--workspace|--timeout) shift 2 ;;
	--output=*|--workspace=*|--timeout=*) shift ;;
	*) command="\$command \$1"; shift ;;
	esac
done
command=\$(printf '%s' "\$command" | sed 's/^ //')
if [ -n "\$log" ]; then
	printf '{"logVersion":"upmctl.runtime/v1","requestId":"%s","command":"%s","event":"start","exitCode":null}\\n' "\$request" "\$command" >>"\$log"
fi
case "\$command" in
version)
	printf '{\n  "apiVersion": "upmctl.upm.io/v1alpha1",\n  "kind": "Version",\n  "requestId": "%s",\n  "data": {"version":"0.1.0-ci.1","gitCommit":"%s","platform":"linux/amd64"}\n}\n' "\$request" "$commit"
	;;
capabilities)
	printf '{\n  "apiVersion": "upmctl.upm.io/v1alpha1",\n  "kind": "Capabilities",\n  "requestId": "%s",\n  "data": {"phase":"3a","capabilities":[]}\n}\n' "\$request"
	;;
*) exit 2 ;;
esac
if [ -n "\$log" ]; then
	printf '{"logVersion":"upmctl.runtime/v1","requestId":"%s","command":"%s","event":"complete","exitCode":0,"errorCode":null}\\n' "\$request" "\$command" >>"\$log"
fi
EOF
chmod 0755 "$bin_dir/upmctl"

workspace=$temp/workspace
mkdir -p "$workspace/.upmctl" "$workspace/inventory/sample/artifacts"
printf 'fixture-state\n' >"$workspace/.upmctl/state.json"
# The fake kubectl does not parse this file; its presence models the managed
# workspace contract without placing credentials in the fixture.
: >"$workspace/inventory/sample/artifacts/admin.conf"
cat >"$temp/validator" <<'EOF'
#!/bin/sh
set -eu
workspace=
report=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--workspace) workspace=$2; shift 2 ;;
	--report-dir) report=$2; shift 2 ;;
	--node) shift 2 ;;
	*) exit 2 ;;
	esac
done
mkdir -p "$report/commands"
printf '# fixture validation\n\n- Verdict: **PASS**\n' >"$report/validation-report.md"
printf 'command\trequestId\texitCode\tstatus\tstdout\tstderr\n' >"$report/command-results.tsv"
for label in version capabilities context-discover config-validate status vm-list vm-inspect; do
	printf '%s\tfixture-%s\t0\tPASS\tcommands/%s.json\tcommands/%s.stderr.json\n' "$label" "$label" "$label" "$label" >>"$report/command-results.tsv"
done
printf '{"logVersion":"upmctl.runtime/v1","requestId":"fixture","command":"context discover","event":"complete","exitCode":0,"errorCode":null}\n' >"$report/runtime.jsonl"
if command -v sha256sum >/dev/null 2>&1; then
	artifact_sha=$(sha256sum "$UPMCTL_BIN" | awk '{print $1}')
else
	artifact_sha=$(shasum -a 256 "$UPMCTL_BIN" | awk '{print $1}')
fi
printf '%s  %s\n' "$artifact_sha" "$UPMCTL_BIN" >"$report/artifact-sha256.txt"
printf 'upmctl test-environment validation: PASS\n'
EOF
chmod 0755 "$temp/validator"

cat >"$bin_dir/vagrant" <<'EOF'
#!/bin/sh
case "$*" in
'status --machine-readable')
	printf '%s [fog][WARNING] Unrecognized arguments: libvirt_ip_command\n' "$(date +%s)" >&2
	printf 'Current machine states:\n\nk8s-3 running (libvirt)\n' >&2
	printf '1,k8s-3,metadata,provider,libvirt\n'
	printf '1,k8s-3,provider-name,libvirt\n'
	printf '1,k8s-3,state,running\n'
	printf '1,k8s-3,state-human-short,running\n'
	;;
*) exit 2 ;;
esac
EOF
cat >"$bin_dir/virsh" <<'EOF'
#!/bin/sh
set -eu
printf 'virsh:%s\n' "$*" >>"$FAKE_CALLS"
case "${FAKE_VIRSH_FAILURE:-}:$*" in
'uri:--connect qemu:///system uri') exit 6 ;;
'list:--connect qemu:///system list --all --name') exit 7 ;;
'domuuid:--connect qemu:///system domuuid fixture_k8s-3') exit 8 ;;
'domstate:--connect qemu:///system domstate fixture_k8s-3') exit 9 ;;
esac
case "$*" in
'--connect qemu:///system uri') echo qemu:///system ;;
'--connect qemu:///system list --all --name') echo fixture_k8s-3 ;;
'--connect qemu:///system domuuid fixture_k8s-3') echo 33333333-3333-4333-8333-333333333333 ;;
'--connect qemu:///system domstate fixture_k8s-3') echo running ;;
*) exit 2 ;;
esac
EOF
cat >"$bin_dir/kubectl" <<'EOF'
#!/bin/sh
case "$*" in
*'get nodes'*)
	printf 'E%s memcache warning with a volatile timestamp\n' "$(date +%s)" >&2
	echo 'k8s-3 node-3 192.0.2.3'
	;;
*) exit 2 ;;
esac
EOF
chmod 0755 "$bin_dir/vagrant" "$bin_dir/virsh" "$bin_dir/kubectl"

export PATH="$bin_dir:$PATH"
deploy_root=$temp/deploy-root
deploy_report=$temp/deploy-report

expect_deploy_control_rejected() {
	label=$1
	override_flag=$2
	override_value=$3
	output=$temp/deploy-control-$label.out
	set +e
	"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$deploy_root" \
		--commit "$commit" --pipeline-id control-test --version 0.1.0-ci.1 \
		--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
		--report-dir "$temp/deploy-control-$label-report" \
		"$override_flag" "$override_value" >"$output" 2>&1
	rc=$?
	set -e
	[ "$rc" -eq 2 ] || fail "$label control character returned $rc, expected 2"
	grep -F 'contains a control character' "$output" >/dev/null || \
		fail "$label control character was not rejected explicitly"
}

bad_newline=$(printf '%s\n%s' "$temp/bad" artifact)
bad_tab=$(printf '%s\t%s' bad pipeline)
bad_cr=$(printf '%s\r%s' "$temp/bad" root)
expect_deploy_control_rejected newline --artifact "$bad_newline"
expect_deploy_control_rejected tab --pipeline-id "$bad_tab"
expect_deploy_control_rejected carriage-return --deployment-root "$bad_cr"

# A checksum command must not fail open through the parsing pipeline, and a
# successful command must still emit exactly one valid lowercase SHA-256 line.
bad_checksum_bin=$temp/bad-checksum-bin
mkdir -p "$bad_checksum_bin"
expect_source_hash_rejected() {
	label=$1
	output=$temp/deploy-hash-$label.out
	set +e
	PATH="$bad_checksum_bin:$PATH" \
		"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$temp/deploy-hash-$label-root" \
		--commit "$commit" --pipeline-id "hash-$label" --version 0.1.0-ci.1 \
		--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
		--report-dir "$temp/deploy-hash-$label-report" >"$output" 2>&1
	rc=$?
	set -e
	[ "$rc" -eq 2 ] || fail "$label checksum command returned $rc, expected 2"
	grep -F 'unable to hash source artifact with sha256sum or shasum' "$output" >/dev/null || \
		fail "$label checksum failure was not rejected explicitly"
	if grep -F 'staged artifact checksum differs from source:' "$output" >/dev/null; then
		fail "$label checksum failure was misreported as a copy mismatch"
	fi
}
cat >"$bad_checksum_bin/sha256sum" <<'EOF'
#!/bin/sh
exit 9
EOF
chmod 0755 "$bad_checksum_bin/sha256sum"
expect_source_hash_rejected nonzero
cat >"$bad_checksum_bin/sha256sum" <<'EOF'
#!/bin/sh
printf 'not-a-sha256  %s\n' "$1"
EOF
chmod 0755 "$bad_checksum_bin/sha256sum"
expect_source_hash_rejected malformed

# A checksum mismatch must fail closed with enough non-secret identity to
# distinguish source mutation, copy-tool mutation, and checksum-tool failure.
corrupt_bin=$temp/corrupt-bin
mkdir -p "$corrupt_bin"
cat >"$corrupt_bin/install" <<'EOF'
#!/bin/sh
set -eu
destination=
for destination do :; done
"$REAL_INSTALL" "$@"
printf '\nfixture-corruption\n' >>"$destination"
EOF
chmod 0755 "$corrupt_bin/install"
corrupt_output=$temp/deploy-corrupt.out
set +e
REAL_INSTALL="$real_install" PATH="$corrupt_bin:$PATH" \
	"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$temp/deploy-corrupt-root" \
	--commit "$commit" --pipeline-id corrupt-copy --version 0.1.0-ci.1 \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
	--report-dir "$temp/deploy-corrupt-report" >"$corrupt_output" 2>&1
corrupt_rc=$?
set -e
[ "$corrupt_rc" -eq 2 ] || fail "corrupt staged artifact returned $corrupt_rc, expected 2"
grep -F 'staged artifact checksum differs from source:' "$corrupt_output" >/dev/null || \
	fail "corrupt staged artifact mismatch was not explained"
grep -F 'byte-equal=no' "$corrupt_output" >/dev/null || \
	fail "corrupt staged artifact did not report byte inequality"
source_before=$(sed -n 's/.* source-before=\([0-9a-f]\{64\}\) .*/\1/p' "$corrupt_output")
source_after=$(sed -n 's/.* source-after=\([0-9a-f]\{64\}\) .*/\1/p' "$corrupt_output")
[ -n "$source_before" ] && [ "$source_before" = "$source_after" ] || \
	fail "corrupt copy diagnostic did not preserve the stable source checksum"

"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$deploy_root" --commit "$commit" --pipeline-id 1 --version 0.1.0-ci.1 \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" --report-dir "$deploy_report" >"$temp/deploy.out"
grep -F "deployed candidate:" "$temp/deploy.out" >/dev/null || fail "deployment output missing"
binary=$(sed -n 's/^UPMCTL_DEPLOYED_BINARY=//p' "$deploy_report/deployment.env")
[ -x "$binary" ] || fail "deployed binary missing"
source_sha=$(sha256sum "$bin_dir/upmctl" | awk '{print $1}')
deployed_sha=$(sha256sum "$binary" | awk '{print $1}')
[ "$source_sha" = "$deployed_sha" ] || fail "deployed checksum differs"

# deployment.json must remain valid and preserve exact path bytes even when a
# legal POSIX path contains characters that require JSON escaping.
json_escape_root=$temp/'deploy"root\fixture'
json_escape_report=$temp/deploy-json-escape-report
# GNU sha256sum prefixes filename-based output with a backslash when the path
# itself contains one. Model that Linux-only behavior so the deploy helper must
# hash stdin rather than accidentally parsing a path-dependent output format.
gnu_escape_bin=$temp/gnu-escape-bin
mkdir -p "$gnu_escape_bin"
cat >"$gnu_escape_bin/sha256sum" <<'EOF'
#!/bin/sh
set -eu
if [ "$#" -gt 0 ]; then
	case "$1" in *\\*) printf '\\' ;; esac
fi
exec "$REAL_SHA256SUM" "$@"
EOF
chmod 0755 "$gnu_escape_bin/sha256sum"
REAL_SHA256SUM="$real_sha256sum" PATH="$gnu_escape_bin:$PATH" \
	"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$json_escape_root" \
	--commit "$commit" --pipeline-id json-escape --version 0.1.0-ci.1 \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
	--report-dir "$json_escape_report" >"$temp/deploy-json-escape.out"
ruby -rjson - "$json_escape_report/deployment.json" "$json_escape_root" <<'RUBY'
deployment = JSON.parse(File.binread(ARGV.fetch(0)))
abort "deploymentRoot JSON escaping changed path bytes" unless deployment.fetch("deploymentRoot") == ARGV.fetch(1)
abort "deployment binary is not rooted in the exact deployment path" unless deployment.fetch("binary").start_with?("#{ARGV.fetch(1)}/")
RUBY

cd_report=$temp/cd-report
if grep -F 'UPMCTL_VALIDATOR' "$cd_suite" >/dev/null; then
	fail "CD suite still accepts the environment-controlled validator seam"
fi
"$cd_suite" --binary "$binary" --workspace "$workspace" --report-dir "$cd_report" \
	--expected-commit "$commit" --expected-version 0.1.0-ci.1 --expected-sha256 "$deployed_sha" \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
	--validator "$temp/validator" --pipeline-id 1 >"$temp/cd.out"
grep -F 'validation: PASS' "$temp/cd.out" >/dev/null || fail "CD suite did not pass"
grep -F '"requestId": "cd-1-version"' "$cd_report/commands/candidate-version.json" >/dev/null || fail "version request id was not expanded"
grep -F '"requestId": "cd-1-capabilities"' "$cd_report/commands/candidate-capabilities.json" >/dev/null || fail "capabilities request id was not expanded"
grep -F 'control-state.sha256	UNCHANGED' "$cd_report/snapshot-comparison.tsv" >/dev/null || fail "control state changed"
grep -F 'Verdict: **PASS**' "$cd_report/cd-report.md" >/dev/null || fail "CD report verdict missing"
grep -F "ReleaseCandidate ID: $candidate_id" "$cd_report/cd-report.md" >/dev/null || fail "CD report candidate identity missing"
grep -F "SHA256SUMS SHA-256: $checksums_sha256" "$cd_report/cd-report.md" >/dev/null || fail "CD report checksum binding missing"
[ ! -e "$cd_report/candidate-under-test" ] || fail "private candidate copy was retained after validation"
for expected in \
	'virsh:--connect qemu:///system uri' \
	'virsh:--connect qemu:///system list --all --name' \
	'virsh:--connect qemu:///system domuuid fixture_k8s-3' \
	'virsh:--connect qemu:///system domstate fixture_k8s-3'; do
	grep -F "$expected" "$dependency_calls" >/dev/null || fail "CD suite omitted fixed libvirt URI call: $expected"
done

run_blocked_libvirt_fixture() {
	mode=$1
	expected_exit=$2
	expected_record=$3
	report=$temp/cd-report-$mode
	output=$temp/cd-$mode.out
	set +e
	FAKE_VIRSH_FAILURE=$mode \
		"$cd_suite" --binary "$binary" --workspace "$workspace" \
		--report-dir "$report" --expected-commit "$commit" --expected-version 0.1.0-ci.1 \
		--expected-sha256 "$deployed_sha" --candidate-id "$candidate_id" \
		--checksums-sha256 "$checksums_sha256" --validator "$temp/validator" \
		--pipeline-id "failure-$mode" >"$output" 2>&1
	rc=$?
	set -e
	[ "$rc" -eq 3 ] || fail "libvirt $mode failure returned $rc, expected BLOCKED (3)"
	grep -F 'upmctl CD real-environment validation: BLOCKED' "$output" >/dev/null || \
		fail "libvirt $mode failure did not report BLOCKED"
	grep -F 'Snapshot observation failure: 1' "$report/cd-report.md" >/dev/null || \
		fail "libvirt $mode failure was not recorded in the CD report"
	grep -F "$expected_record" "$report/snapshots/before-libvirt.txt" >/dev/null || \
		fail "libvirt $mode command exit was not recorded"
	grep -F "exitCode=$expected_exit" "$report/snapshots/before-libvirt.txt" >/dev/null || \
		fail "libvirt $mode aggregate exit was not recorded"
}

run_blocked_libvirt_fixture uri 6 'uriExitCode=6'
# URI succeeds in this fixture; list failure must still block the gate.
run_blocked_libvirt_fixture list 7 'listExitCode=7'
grep -F 'uriExitCode=0' "$temp/cd-report-list/snapshots/before-libvirt.txt" >/dev/null || \
	fail "list failure fixture did not preserve the successful URI observation"
run_blocked_libvirt_fixture domuuid 8 'uuid=unavailable uuidExitCode=8'
run_blocked_libvirt_fixture domstate 9 'state=unavailable stateExitCode=9'

cat >"$temp/incomplete-validator" <<'EOF'
#!/bin/sh
set -eu
report=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--report-dir) report=$2; shift 2 ;;
	--workspace|--node) shift 2 ;;
	*) exit 2 ;;
	esac
done
mkdir -p "$report"
printf 'upmctl test-environment validation: PASS\n'
EOF
chmod 0755 "$temp/incomplete-validator"
set +e
"$cd_suite" --binary "$binary" --workspace "$workspace" --report-dir "$temp/cd-incomplete-validator" \
	--expected-commit "$commit" --expected-version 0.1.0-ci.1 --expected-sha256 "$deployed_sha" \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
	--validator "$temp/incomplete-validator" --pipeline-id incomplete-validator >"$temp/cd-incomplete-validator.out" 2>&1
incomplete_validator_rc=$?
set -e
[ "$incomplete_validator_rc" -eq 1 ] || fail "incomplete validator evidence returned $incomplete_validator_rc, expected FAIL (1)"
grep -F 'Validator evidence contract failure: 1' "$temp/cd-incomplete-validator/cd-report.md" >/dev/null || \
	fail "incomplete validator evidence was not recorded"

printf '\n# replaced after deployment\n' >>"$binary"
set +e
"$cd_suite" --binary "$binary" --workspace "$workspace" --report-dir "$temp/cd-replaced-binary" \
	--expected-commit "$commit" --expected-version 0.1.0-ci.1 --expected-sha256 "$deployed_sha" \
	--candidate-id "$candidate_id" --checksums-sha256 "$checksums_sha256" \
	--validator "$temp/validator" --pipeline-id replaced >"$temp/cd-replaced-binary.out" 2>&1
replaced_rc=$?
set -e
[ "$replaced_rc" -eq 2 ] || fail "replaced deployed binary returned $replaced_rc, expected input rejection (2)"
grep -F 'does not match --expected-sha256' "$temp/cd-replaced-binary.out" >/dev/null || \
	fail "replaced deployed binary checksum mismatch was not explained"

echo "CD script fixture tests passed"
