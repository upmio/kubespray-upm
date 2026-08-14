#!/bin/sh
# Current-phase administrator story: read-only only.
# It never grants/revokes Approval, applies a Plan, or invokes a mutation
# command. Run it against an all-running managed fixture.
set -eu

usage() {
	cat <<'EOF'
Usage: overall-readonly-integration.sh --binary PATH --workspace PATH --report-dir PATH [options]

Options:
  --binary PATH       upmctl executable
  --workspace PATH    adopted managed workspace
  --report-dir PATH   new evidence directory
  --node k8s-N        inspection node (default k8s-3)
  --plan-id ID        existing Plan to read/validate/preflight
  --approval-id ID    Approval bound to --plan-id (optional)
  --operation-id ID   existing Operation to inspect (optional)
EOF
}

die() { echo "overall-readonly-integration: $*" >&2; exit 2; }

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}

binary= workspace= report_dir= node=k8s-3 plan_id= approval_id= operation_id=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--binary) [ "$#" -ge 2 ] || die "--binary requires a value"; binary=$2; shift 2 ;;
	--workspace) [ "$#" -ge 2 ] || die "--workspace requires a value"; workspace=$2; shift 2 ;;
	--report-dir) [ "$#" -ge 2 ] || die "--report-dir requires a value"; report_dir=$2; shift 2 ;;
	--node) [ "$#" -ge 2 ] || die "--node requires a value"; node=$2; shift 2 ;;
	--plan-id) [ "$#" -ge 2 ] || die "--plan-id requires a value"; plan_id=$2; shift 2 ;;
	--approval-id) [ "$#" -ge 2 ] || die "--approval-id requires a value"; approval_id=$2; shift 2 ;;
	--operation-id) [ "$#" -ge 2 ] || die "--operation-id requires a value"; operation_id=$2; shift 2 ;;
	-h|--help) usage; exit 0 ;;
	*) die "unknown argument: $1" ;;
	esac
done
[ -n "$binary" ] && [ -n "$workspace" ] && [ -n "$report_dir" ] || die "binary, workspace and report-dir are required"
case "$binary:$workspace:$report_dir" in /*:/*:/*) ;; *) die "paths must be absolute" ;; esac
case "$node" in k8s-[1-8]) ;; *) die "--node must be k8s-1 through k8s-8" ;; esac
[ -f "$binary" ] && [ ! -L "$binary" ] && [ -x "$binary" ] || die "binary must be a real executable"
[ -d "$workspace" ] && [ ! -L "$workspace" ] || die "workspace must be a real directory"
[ ! -e "$report_dir" ] && [ ! -L "$report_dir" ] || die "report directory already exists"
[ -d "$(dirname "$report_dir")" ] || die "report parent does not exist"

umask 077
mkdir "$report_dir" "$report_dir/commands" "$report_dir/snapshots"
chmod 0700 "$report_dir" "$report_dir/commands" "$report_dir/snapshots"
runtime_log=$report_dir/runtime.jsonl
results=$report_dir/command-results.tsv
printf 'label\trequestId\texitCode\tstatus\texpected\tstdout\tstderr\n' >"$results"

snapshot_control() {
	dest=$1
	if [ ! -e "$workspace/.upmctl" ]; then printf '%s\n' ABSENT >"$dest"; return; fi
	find "$workspace/.upmctl" -type f -print | LC_ALL=C sort | while IFS= read -r path; do
		relative=$(printf '%s\n' "$path" | sed 's|^'"$workspace"'/||')
		printf '%s  %s\n' "$(sha256_file "$path")" "$relative"
	done >"$dest"
}
snapshot_vagrant() {
	dest=$1
	if ! command -v vagrant >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$dest"; return; fi
	set +e
	(cd "$workspace" && vagrant status --machine-readable 2>&1) | cut -d, -f2- | LC_ALL=C sort >"$dest"
	rc=$?
	set -e
	printf 'exitCode=%s\n' "$rc" >>"$dest"
}
snapshot_libvirt() {
	dest=$1
	if ! command -v virsh >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$dest"; return; fi
	{
		virsh --connect qemu:///system uri 2>&1
		virsh --connect qemu:///system list --all --name 2>/dev/null | sed '/^$/d' | LC_ALL=C sort | while IFS= read -r domain; do
			printf 'domain=%s uuid=%s state=%s\n' "$domain" "$(virsh --connect qemu:///system domuuid "$domain" 2>/dev/null || printf unavailable)" "$(virsh --connect qemu:///system domstate "$domain" 2>/dev/null | tr '\n' ' ' || printf unavailable)"
		done
	} >"$dest"
}
snapshot_kubernetes() {
	dest=$1
	kubeconfig=
	for candidate in "$workspace/inventory/sample/artifacts/admin.conf" "$workspace/artifacts/admin.conf" "$workspace/inventory/artifacts/admin.conf"; do
		if [ -f "$candidate" ] && [ ! -L "$candidate" ]; then kubeconfig=$candidate; break; fi
	done
	if [ -z "$kubeconfig" ] || ! command -v kubectl >/dev/null 2>&1; then printf '%s\n' UNAVAILABLE >"$dest"; return; fi
	set +e
	kubectl --kubeconfig "$kubeconfig" get nodes -o custom-columns='NAME:.metadata.name,UID:.metadata.uid,INTERNAL_IP:.status.addresses[?(@.type=="InternalIP")].address' --no-headers 2>&1 | LC_ALL=C sort >"$dest"
	rc=$?
	set -e
	printf 'exitCode=%s\n' "$rc" >>"$dest"
}
snapshot_all() {
	prefix=$1
	snapshot_control "$report_dir/snapshots/$prefix-control.sha256"
	snapshot_vagrant "$report_dir/snapshots/$prefix-vagrant.txt"
	snapshot_libvirt "$report_dir/snapshots/$prefix-libvirt.txt"
	snapshot_kubernetes "$report_dir/snapshots/$prefix-kubernetes.txt"
}

pass_count=0
fail_count=0
sequence=0
run() {
	label=$1
	expected_rc=$2
	expected=$3
	kind=$4
	shift 4
	sequence=$((sequence + 1))
	request="integration-$(printf '%03d' "$sequence")"
	stdout="commands/$label.json"
	stderr="commands/$label.stderr.json"
	set +e
	"$binary" --workspace "$workspace" --output json --request-id "$request" --log-file "$runtime_log" "$@" >"$report_dir/$stdout" 2>"$report_dir/$stderr"
	rc=$?
	set -e
	status=PASS
	if [ "$rc" -ne "$expected_rc" ]; then status=FAIL; fi
	if [ "$kind" = Error ]; then
		grep -F '"kind": "Error"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
		grep -F '"code": "'"$expected"'"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
		grep -F '"requestId": "'"$request"'"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
	else
		grep -F '"kind": "'"$kind"'"' "$report_dir/$stdout" >/dev/null 2>&1 || status=FAIL
		grep -F '"requestId": "'"$request"'"' "$report_dir/$stdout" >/dev/null 2>&1 || status=FAIL
	fi
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$label" "$request" "$rc" "$status" "$expected" "$stdout" "$stderr" >>"$results"
	if [ "$status" = PASS ]; then pass_count=$((pass_count + 1)); else fail_count=$((fail_count + 1)); fi
}

run_any() {
	label=$1
	min_rc=$2
	max_rc=$3
	expected=$4
	kind=$5
	shift 5
	sequence=$((sequence + 1))
	request="integration-$(printf '%03d' "$sequence")"
	stdout="commands/$label.json"
	stderr="commands/$label.stderr.json"
	set +e
	"$binary" --workspace "$workspace" --output json --request-id "$request" --log-file "$runtime_log" "$@" >"$report_dir/$stdout" 2>"$report_dir/$stderr"
	rc=$?
	set -e
	status=PASS
	if [ "$rc" -lt "$min_rc" ] || [ "$rc" -gt "$max_rc" ]; then status=FAIL; fi
	if [ "$kind" = Error ]; then
		grep -F '"kind": "Error"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
		grep -F '"code": "'"$expected"'"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
		grep -F '"requestId": "'"$request"'"' "$report_dir/$stderr" >/dev/null 2>&1 || status=FAIL
	else
		grep -F '"kind": "'"$kind"'"' "$report_dir/$stdout" >/dev/null 2>&1 || status=FAIL
		grep -F '"requestId": "'"$request"'"' "$report_dir/$stdout" >/dev/null 2>&1 || status=FAIL
	fi
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$label" "$request" "$rc" "$status" "$expected" "$stdout" "$stderr" >>"$results"
	if [ "$status" = PASS ]; then pass_count=$((pass_count + 1)); else fail_count=$((fail_count + 1)); fi
}

snapshot_all before

# Current-phase read-only chain.
run version 0 - Version version
run capabilities 0 - Capabilities capabilities
run context-discover 0 - DeploymentContext context discover
run config-validate 0 - ConfigValidation config validate
run status 0 - EnvironmentStatus status --timeout 2m
run vm-list 0 - VMList vm list --timeout 2m
run vm-status 0 - VMList vm status --timeout 2m
run vm-inspect 0 - VMInspection vm inspect "$node" --timeout 2m

# All targets are running in the fixture. These lifecycle plans are safe
# boundaries: k8s-1 is never executable and cluster.start is a NOOP.
run plan-vm-start-control-plane 0 - Plan plan vm start --node k8s-1 --timeout 2m
run plan-vm-stop-control-plane 0 - Plan plan vm stop --node k8s-1 --timeout 2m
run plan-vm-restart-control-plane 0 - Plan plan vm restart --node k8s-1 --timeout 2m
run plan-cluster-start-running 0 - Plan plan cluster start --timeout 2m

# Public read-only management surfaces.
run node-list 0 - NodeList node list --timeout 2m
run node-status 0 - NodeStatus node status "$node" --timeout 2m
run plan-cluster-deploy-blocked 0 - Plan plan cluster deploy --timeout 2m
# The standard test fixture has five ordinary Workers. These are syntactically
# valid Worker names but deliberately violate the fixed tail rules: k8s-5 is
# not the next absent Worker for add, and k8s-3 is not the highest Worker for
# remove. Both cases must yield a non-persisted BLOCKED Plan without touching
# the target environment.
run plan-node-add-blocked 0 - Plan plan node add --node k8s-5 --timeout 2m
run plan-node-remove-blocked 0 - Plan plan node remove --node k8s-3 --timeout 2m

# verify/report return a structured result even when safety findings make the
# business result BLOCKED (exit 3). A healthy fixture legitimately returns 0,
# so this read-only chain accepts either result code without rewriting evidence.
run_any verify 0 3 - VerificationResult verify --timeout 2m
run_any report-generate 0 3 - Report report generate --timeout 2m

if [ -n "$plan_id" ]; then
	run plan-get 0 - PlanInspection plan get "$plan_id"
	# An expired historical Plan is still a valid PlanValidation response; the
	# CLI deliberately returns exit 3 when blockers are present.  Keep the
	# structured result as the assertion boundary instead of treating that
	# safety refusal as a shell-test failure.
	run plan-validate 3 - PlanValidation plan validate "$plan_id"
	run preflight 3 - PreflightResult preflight --plan-id "$plan_id" --timeout 2m
	[ -n "$approval_id" ] && run approval-get 0 - ApprovalInspection approval get "$approval_id"
	run approval-list 0 - ApprovalInspectionList approval list
fi
if [ -n "$operation_id" ]; then
	run operation-get 3 UPMCTL_OPERATION_NOT_FOUND Error operation get "$operation_id"
else
	run operation-get-usage 2 UPMCTL_USAGE Error operation get bad-operation-id
fi

# Unsupported capabilities must fail closed and stay out of the legacy shell.
run direct-vm-start 3 UPMCTL_NOT_IMPLEMENTED Error vm start "$node"
run direct-vm-stop 3 UPMCTL_NOT_IMPLEMENTED Error vm stop "$node"
run direct-vm-restart 3 UPMCTL_NOT_IMPLEMENTED Error vm restart "$node"
run direct-vm-ssh-machine-output 2 UPMCTL_USAGE Error vm ssh "$node"
run addon-install 3 UPMCTL_NOT_IMPLEMENTED Error plan addon install --name prometheus

snapshot_all after
comparison=$report_dir/snapshot-comparison.tsv
: >"$comparison"
for name in control vagrant libvirt kubernetes; do
	if [ "$name" = control ]; then
		before="$report_dir/snapshots/before-control.sha256"
		after="$report_dir/snapshots/after-control.sha256"
	else
		before="$report_dir/snapshots/before-$name.txt"
		after="$report_dir/snapshots/after-$name.txt"
	fi
	if cmp -s "$before" "$after"; then
		printf '%s\tUNCHANGED\n' "$name" >>"$comparison"
	else
		printf '%s\tCHANGED\n' "$name" >>"$comparison"
		fail_count=$((fail_count + 1))
	fi
done
# Refusal cases intentionally exercise direct VM and Addon routes, so their
# command names may appear with an error event.  Only a successful terminal
# event would prove that a forbidden mutation path actually ran.
if grep -F '"event":"complete"' "$runtime_log" | grep -E '"command":"(approval grant|approval revoke|apply|vm start|vm stop|vm restart|plan addon install)"' >/dev/null 2>&1; then
	fail_count=$((fail_count + 1))
	printf '%s\n' 'forbidden command appeared in runtime log' >"$report_dir/forbidden-command.txt"
fi

if [ "$fail_count" -eq 0 ]; then verdict=PASS; result_rc=0; else verdict=FAIL; result_rc=1; fi
binary_sha=$(sha256_file "$binary")
plan_display=not-provided
approval_display=not-provided
operation_display=not-provided
if [ -n "$plan_id" ]; then plan_display=$plan_id; fi
if [ -n "$approval_id" ]; then approval_display=$approval_id; fi
if [ -n "$operation_id" ]; then operation_display=$operation_id; fi
cat >"$report_dir/integration-report.md" <<EOF
# upmctl current-phase read-only integration report

- Verdict: **$verdict**
- Binary SHA-256: $binary_sha
- Workspace: $workspace
- Node fixture: $node
- Passed checks: $pass_count
- Failed checks: $fail_count
- Plan fixture: $plan_display
- Approval fixture: $approval_display
- Operation fixture: $operation_display

The suite chains current read-only observation, planning, verification/report,
preflight, approval inspection and Operation error handling. It verifies
fail-closed commands and compares control-state, Vagrant, libvirt and
Kubernetes snapshots. No Approval grant/revoke, Apply, VM/cluster mutation,
node scaling, Addon mutation or legacy Shell fallback is invoked.
EOF
evidence=$report_dir/evidence-sha256.txt
: >"$evidence"
for file in "$report_dir/integration-report.md" "$results" "$runtime_log" "$comparison" "$report_dir/commands"/*; do
	[ -f "$file" ] || continue
	relative=$(printf '%s\n' "$file" | sed 's|^'"$report_dir"'/||')
	printf '%s  %s\n' "$(sha256_file "$file")" "$relative" >>"$evidence"
done
printf 'upmctl overall read-only integration: %s\n' "$verdict"
printf 'report: %s\n' "$report_dir/integration-report.md"
printf 'evidence: %s\n' "$report_dir"
exit "$result_rc"
