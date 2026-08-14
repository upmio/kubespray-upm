#!/bin/sh
set -eu

usage() {
	printf '%s\n' 'Usage: UPMCTL_BIN=/absolute/path/to/upmctl audit-cli-contract.sh'
}

case "${1:-}" in
-h|--help)
	usage
	exit 0
	;;
"") ;;
*)
	usage >&2
	exit 2
	;;
esac

binary=${UPMCTL_BIN:-upmctl}
case "$binary" in
*/*)
	[ -f "$binary" ] && [ ! -L "$binary" ] && [ -x "$binary" ] || {
		printf 'audit-cli-contract: unsafe or non-executable UPMCTL_BIN: %s\n' "$binary" >&2
		exit 2
	}
	;;
*)
	binary=$(command -v "$binary" 2>/dev/null || true)
	[ -n "$binary" ] || {
		printf '%s\n' 'audit-cli-contract: upmctl was not found' >&2
		exit 2
	}
	;;
esac

temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-cli-audit.XXXXXX")
temp=$(cd -P "$temp" && pwd)
trap 'rm -rf "$temp"' EXIT HUP INT TERM
results=$temp/results.tsv
printf 'case\texpectedExit\tactualExit\tstatus\tdetail\n' >"$results"
pass=0
fail=0

capture() {
	label=$1
	shift
	stdout=$temp/$label.stdout
	stderr=$temp/$label.stderr
	set +e
	"$binary" "$@" >"$stdout" 2>"$stderr"
	rc=$?
	set -e
}

record() {
	label=$1
	expected=$2
	status=$3
	detail=$4
	printf '%s\t%s\t%s\t%s\t%s\n' "$label" "$expected" "$rc" "$status" "$detail" >>"$results"
	case "$status" in
	PASS) pass=$((pass + 1)) ;;
	*) fail=$((fail + 1)) ;;
	esac
}

expect_kind() {
	label=$1
	kind=$2
	shift 2
	capture "$label" "$@"
	if [ "$rc" -eq 0 ] && grep -E '"kind"[[:space:]]*:[[:space:]]*"'"$kind"'"' "$stdout" >/dev/null; then
		record "$label" 0 PASS "kind=$kind"
	else
		record "$label" 0 FAIL "expected kind=$kind"
	fi
}

expect_error() {
	label=$1
	expected_exit=$2
	code=$3
	shift 3
	capture "$label" "$@"
	if [ "$rc" -eq "$expected_exit" ] && grep -F "$code" "$stderr" >/dev/null; then
		record "$label" "$expected_exit" PASS "code=$code"
	else
		record "$label" "$expected_exit" FAIL "expected code=$code"
	fi
}

expect_help() {
	label=$1
	shift
	capture "$label" "$@"
	if [ "$rc" -eq 0 ] && [ -s "$stdout" ] && [ ! -s "$stderr" ]; then
		record "$label" 0 PASS plain-text
	else
		record "$label" 0 FAIL "help output contract"
	fi
}

# A public Plan-only action must remain discoverable without requiring a
# workspace or touching a target environment.  This catches regressions where
# the parser would silently put the command back behind NOT_IMPLEMENTED.
expect_help_contains() {
	label=$1
	token=$2
	shift 2
	capture "$label" "$@"
	if [ "$rc" -eq 0 ] && [ -s "$stdout" ] && [ ! -s "$stderr" ] && grep -F "$token" "$stdout" >/dev/null; then
		record "$label" 0 PASS "help contains $token"
	else
		record "$label" 0 FAIL "expected help token=$token"
	fi
}

expect_help help-root help
expect_help help-long --help
expect_help help-short -h
for topic in environment config vm plan approval apply operation; do
	expect_help "help-$topic" help "$topic"
done
expect_help_contains help-plan-stop 'plan vm stop' help plan
expect_help_contains help-plan-restart 'plan vm restart' help plan

expect_kind version-json Version version --output json --request-id audit-version
expect_kind version-jsonl Version version --output jsonl --request-id audit-version-jsonl
expect_kind capabilities-json Capabilities capabilities --output json --request-id audit-capabilities

expect_error help-unknown 2 UPMCTL_USAGE help cluster --output json
expect_error output-invalid 2 UPMCTL_USAGE version --output yaml
expect_error timeout-zero 2 UPMCTL_USAGE version --timeout 0s --output json
expect_error version-extra 2 UPMCTL_USAGE version unexpected --output json
expect_error version-option 2 UPMCTL_USAGE version --typo --output json
expect_error capabilities-extra 2 UPMCTL_USAGE capabilities unexpected --output json
expect_error capabilities-option 2 UPMCTL_USAGE capabilities --typo --output json
expect_error leading-option 2 UPMCTL_USAGE --typo capabilities --output json
expect_error duplicate-output 2 UPMCTL_USAGE version --output json --output=json
expect_error duplicate-request-id 2 UPMCTL_USAGE version --request-id one --request-id=two --output json
expect_error duplicate-timeout 2 UPMCTL_USAGE version --timeout 1s --timeout=2s --output json
expect_error empty-workspace 2 UPMCTL_USAGE context discover --workspace= --output json
expect_error empty-request-id 2 UPMCTL_USAGE version --request-id= --output json

# A synthetic legacy workspace makes trust-boundary checks deterministic and
# independent of the caller's current directory without invoking observers.
legacy_workspace=$temp/legacy-workspace
mkdir -p "$legacy_workspace/vagrant"
printf '%s\n' '# audit fixture' >"$legacy_workspace/Vagrantfile"
printf '%s\n' '\$num_instances = 5' >"$legacy_workspace/vagrant/config.rb"

# These are supported command paths. Exercise strict parsers or an untrusted
# synthetic workspace only, so no control-state or target mutation is reachable.
expect_error apply-malformed-plan 2 UPMCTL_USAGE apply --plan-id not-a-plan --output json
expect_error operation-get-malformed 2 UPMCTL_USAGE operation get not-an-operation --output json
expect_error operation-cancel-malformed 2 UPMCTL_USAGE operation cancel not-an-operation --output json
expect_error operation-resume-malformed 2 UPMCTL_USAGE operation resume not-an-operation --output json
expect_error plan-vm-stop-missing-node 2 UPMCTL_USAGE plan vm stop --output json
expect_error plan-vm-restart-missing-node 2 UPMCTL_USAGE plan vm restart --output json
expect_error plan-cluster-stop-unmanaged 3 UPMCTL_WORKSPACE_UNTRUSTED plan cluster stop --workspace "$legacy_workspace" --output json
expect_error plan-cluster-stop-arguments 2 UPMCTL_USAGE plan cluster stop --force --output json
expect_error config-init-missing-source 2 UPMCTL_USAGE config init --file "$temp/missing.json" --non-interactive --output json
expect_error config-init-source-requires-mode 2 UPMCTL_USAGE config init --file "$temp/missing.json" --from "$temp/no-source.json" --output json

config_source=$temp/environment-source.json
config_target=$temp/environment.json
printf '%s\n' \
	'{' \
	'  "apiVersion": "upmctl.upm.io/v1alpha1",' \
	'  "kind": "EnvironmentConfig",' \
	'  "metadata": {"environmentId": "env-audit-config"},' \
	'  "spec": {' \
	'    "provider": "libvirt",' \
	'    "topology": {"prefix": "k8s", "controlPlaneCount": 1, "etcdCount": 1, "upmServiceWorkerCount": 1},' \
	'    "virtualization": {"guestOS": "rockylinux9", "timeZone": "Asia/Shanghai", "resources": {"controlPlane": {"cpu": 4, "memoryMiB": 4096}, "upmServiceWorker": {"cpu": 4, "memoryMiB": 4096}, "worker": {"cpu": 6, "memoryMiB": 8192}}, "dataDisks": {"enabled": false, "countPerWorker": 0}},' \
	'    "network": {"mode": "nat", "dnsServers": ["8.8.8.8"]},' \
	'    "kubernetes": {"version": "1.36.1", "cni": {"name": "calico"}}' \
	'  }' \
	'}' >"$config_source"
expect_kind config-init-json ConfigInitResult config init --file "$config_target" --from "$config_source" --non-interactive --output json
expect_kind config-validate-file-json EnvironmentConfigValidation config validate --file "$config_target" --output json

# Direct lifecycle commands remain closed. Start is intentionally not a direct
# VM command either; the only executable path is an approved Plan followed by
# Apply. vm ssh is human-only and rejects machine output before opening a TTY.
expect_error vm-start-closed 3 UPMCTL_NOT_IMPLEMENTED vm start k8s-3 --output json
expect_error vm-stop-closed 3 UPMCTL_NOT_IMPLEMENTED vm stop k8s-3 --output json
expect_error vm-restart-closed 3 UPMCTL_NOT_IMPLEMENTED vm restart k8s-3 --output json
expect_error vm-ssh-machine-output 2 UPMCTL_USAGE vm ssh k8s-3 --output json
expect_error node-add-closed 3 UPMCTL_NOT_IMPLEMENTED node add --output json

# Read-only node/verification/report and declarative cluster/node planners are
# implemented. A synthetic legacy workspace is used so this proves the public
# command route without invoking external infrastructure observers.
expect_error node-list-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED node list --workspace "$legacy_workspace" --output json
expect_error node-status-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED node status k8s-3 --workspace "$legacy_workspace" --output json
expect_error verify-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED verify --workspace "$legacy_workspace" --output json
expect_error report-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED report generate --workspace "$legacy_workspace" --output json
expect_error plan-cluster-deploy-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED plan cluster deploy --workspace "$legacy_workspace" --output json
expect_error plan-cluster-destroy-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED plan cluster destroy --workspace "$legacy_workspace" --output json
expect_error plan-node-add-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED plan node add --workspace "$legacy_workspace" --output json
expect_error plan-node-remove-untrusted 3 UPMCTL_WORKSPACE_UNTRUSTED plan node remove --node k8s-5 --workspace "$legacy_workspace" --output json

log=$temp/runtime.jsonl
capture runtime-log version --output json --request-id audit-log --log-file "$log"
if [ "$rc" -eq 0 ] && [ "$(wc -l <"$log" | tr -d ' ')" -eq 2 ] &&
	grep -F '"command":"version"' "$log" >/dev/null &&
	grep -F '"requestId":"audit-log"' "$log" >/dev/null; then
	record runtime-log 0 PASS "two lifecycle events"
else
	record runtime-log 0 FAIL "runtime log lifecycle contract"
fi

printf 'upmctl CLI offline audit: PASS=%s FAIL=%s\n' "$pass" "$fail"
printf 'details: %s\n' "$results"
if [ "$fail" -gt 0 ]; then
	cat "$results"
	exit 1
fi
exit 0
