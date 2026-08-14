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
for script in "$cd_suite" "$host_safe_suite" "$overall_suite" "$environment_validator"; do
	if grep -E 'virsh[[:space:]]+(uri|list|domuuid|domstate|dominfo|domblklist)([[:space:]]|$)' "$script" >/dev/null; then
		fail "libvirt observation is missing explicit qemu:///system URI: $script"
	fi
done

temp=$(mktemp -d "/tmp/upmctl-cd-scripts.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM
dependency_calls=$temp/dependency-calls
: >"$dependency_calls"
export FAKE_CALLS=$dependency_calls
bin_dir=$temp/bin
mkdir -p "$bin_dir"
commit=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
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
printf '# fixture validation\n' >"$report/validation-report.md"
printf 'fixture\tfixture\t0\tPASS\t-\t-\n' >"$report/command-results.tsv"
printf '{"logVersion":"upmctl.runtime/v1","requestId":"fixture","command":"context discover","event":"complete","exitCode":0,"errorCode":null}\n' >"$report/runtime.jsonl"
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
"$deploy" --artifact "$bin_dir/upmctl" --deployment-root "$deploy_root" --commit "$commit" --pipeline-id 1 --version 0.1.0-ci.1 --report-dir "$deploy_report" >"$temp/deploy.out"
grep -F "deployed candidate:" "$temp/deploy.out" >/dev/null || fail "deployment output missing"
binary=$(sed -n 's/^UPMCTL_DEPLOYED_BINARY=//p' "$deploy_report/deployment.env")
[ -x "$binary" ] || fail "deployed binary missing"
source_sha=$(sha256sum "$bin_dir/upmctl" | awk '{print $1}')
deployed_sha=$(sha256sum "$binary" | awk '{print $1}')
[ "$source_sha" = "$deployed_sha" ] || fail "deployed checksum differs"

cd_report=$temp/cd-report
UPMCTL_VALIDATOR="$temp/validator" "$cd_suite" --binary "$binary" --workspace "$workspace" --report-dir "$cd_report" --expected-commit "$commit" --pipeline-id 1 >"$temp/cd.out"
grep -F 'validation: PASS' "$temp/cd.out" >/dev/null || fail "CD suite did not pass"
grep -F '"requestId": "cd-1-version"' "$cd_report/commands/candidate-version.json" >/dev/null || fail "version request id was not expanded"
grep -F '"requestId": "cd-1-capabilities"' "$cd_report/commands/candidate-capabilities.json" >/dev/null || fail "capabilities request id was not expanded"
grep -F 'control-state.sha256	UNCHANGED' "$cd_report/snapshot-comparison.tsv" >/dev/null || fail "control state changed"
grep -F 'Verdict: **PASS**' "$cd_report/cd-report.md" >/dev/null || fail "CD report verdict missing"
for expected in \
	'virsh:--connect qemu:///system uri' \
	'virsh:--connect qemu:///system list --all --name' \
	'virsh:--connect qemu:///system domuuid fixture_k8s-3' \
	'virsh:--connect qemu:///system domstate fixture_k8s-3'; do
	grep -F "$expected" "$dependency_calls" >/dev/null || fail "CD suite omitted fixed libvirt URI call: $expected"
done

echo "CD script fixture tests passed"
