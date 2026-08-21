---
name: upmctl-environment
description: Inspect, diagnose, plan, verify, report, and apply supported operations for a Kubespray UPM environment through the Go upmctl CLI. Use when Codex is asked to discover a kubespray-upm workspace, inspect Vagrant/libvirt/Kubernetes VM or node state, generate or validate an upmctl Plan, run preflight, report Approval or Operation state, or execute an approved fixed VM, cluster, or tail-worker workflow. Enforce human-only Approval writes by default; an explicitly authorized disposable test job may use the tagged, environment-gated, auditable test-auto Approval path. Never bypass upmctl with direct infrastructure mutation commands.
---

# UPMCTL Environment

Use `upmctl` as the sole management interface. Keep every operation bound to the exact workspace named or discovered for the current repository.

## Establish the CLI and workspace

1. Prefer `upmctl` from `PATH`. Otherwise use the repository binary at `upmctl/bin/upmctl` when present.
2. Run `capabilities --output json` before any environment operation.
3. Run `context discover --output json` with the user's explicit `--workspace` when supplied.
4. Stop if the workspace is unknown, untrusted, ambiguous, or different from the environment the user named.
5. Use `--output json` for every automated call. Preserve request IDs and stable error codes in the report.

Read [references/phase-3a-worker-vm-lifecycle-contract.md](references/phase-3a-worker-vm-lifecycle-contract.md) when selecting commands or interpreting status fields.

## Follow the controlled workflow

For inspection or diagnosis:

```text
capabilities -> context discover -> config validate -> status -> vm list/status/inspect -> node list/status -> verify -> report
```

For a requested environment change:

```text
capabilities -> context discover -> status -> plan -> preflight -> explain
-> pause for human approval -> read approval -> preflight -> capability-gated apply
-> operation get -> status/inspect -> report
```

At each step:

- Treat an error, incomplete observation, drift, `BLOCKED`, `INVALID`, `EXPIRED`, or identity mismatch as a stop condition.
- Do not reinterpret VM `running`, command exit 0, or resource existence as end-to-end health.
- Report the Plan ID, Plan digest, risk, target, expiry, blockers, Approval status, and `applyDecision` exactly.
- Never modify a Plan or add a command, step, target, force flag, or repair action that is not in the Plan.

## Handle human Approval

Never execute or automate environment adoption:

```text
upmctl environment adopt --environment-id ENV_ID --workspace PATH
```

Adoption changes the workspace trust boundary. Do not simulate its TTY, provide its reason or challenge, or create `.upmctl/state.json`. Explain the checks and give the exact command to a human engineer to run locally, then resume with `context discover` only after they confirm completion.

Never execute or automate either command:

```text
upmctl approval grant --plan-id PLAN_ID
upmctl approval revoke APPROVAL_ID
```

Do not simulate a TTY, type a challenge, use `expect`, pipe input, inject actor or reason values, or ask another agent/MCP tool to approve.

For an explicitly authorized disposable development/test environment, the only
supported non-interactive exception is the dedicated test candidate path:

```text
UPMCTL_TEST_AUTO_APPROVAL=1 UPMCTL_TEST_ENVIRONMENT_ID=ENV_ID \
  upmctl-test approval grant --test-auto --plan-id PLAN_ID \
  --workspace PATH --output json --request-id REQUEST_ID \
  --log-file /private/path/runtime.jsonl
```

Use this only when the binary was built with `-tags upmctl_test`, the exact
environment ID is explicitly authorized, and the private JSONL log is enabled.
The resulting Approval must show `test-auto-approval-v1`,
`test-automation`, and `automated-audit`; preserve the JSON output, runtime log,
and immutable Approval artifact for audit. Never enable this mode for production,
never use a normal release binary, and never write control artifacts directly.

When Approval is required:

1. Explain the exact Plan impact and risk.
2. Show the human the exact `approval grant --plan-id ... --workspace ...` command to run directly in their own local terminal.
3. Pause until the user confirms that action is complete.
4. Resume with only `approval get` or `approval list`.
5. Treat `APPROVED` as evidence only. It is not execution and does not override a non-`READY` Preflight result.

## Enforce capability boundaries

- Call `apply --plan-id PLAN_ID` only when the user requested the change, `capabilities` reports `plan.apply.available=true`, a fresh Preflight reports `applyDecision=READY`/`executionAvailable=true`, and a human Approval is `APPROVED`.
- After Apply, read the returned Operation status and call `upmctl operation get OPERATION_ID`; do not infer success from exit code alone.
- Treat `PARTIAL` or `INTERRUPTED` as a stop condition. Do not repeat Apply as recovery, and do not automate `operation cancel/resume` from this Skill. Inspect the immutable Operation and report only the action-specific upmctl recovery path: an explicitly requested `plan node recover-add|recover-remove` for an eligible terminal node Operation, or the exact human-run cluster resume command when upmctl reports it available.
- For `node.add`, require risk R3 and the exact current workflow `VAGRANT_UP_NO_PROVISION -> VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS -> KUBESPRAY_SCALE -> VERIFY_NODE_ADD`. Treat `UPMCTL_PLAN_CONTRACT_STALE` as a stop condition: an exact historical R2 four-step Plan is audit-readable only and must be regenerated from fresh state. After Apply, require the journal's exact named-provisioner receipt and complete Guest Baseline. When data-disk VG creation is configured, require exactly one durable pre-mutation `STORAGE_PRECONDITION` witness proving the declared contiguous managed QEMU by-id mappings, exact count/byte size/VG, and clean non-root, unmounted, unsigned, non-PV/VG devices; when VG creation is disabled, require that no storage witness exists. Never suggest scanning other disks, `/dev/sdX`, force, wipe, or manual `pvcreate`/`vgcreate`.
- If Apply is unavailable or the Plan is outside the current M1 execution scope, stop and report it; do not fall back to legacy Shell.
- `plan vm stop` and `plan vm restart` are target-environment read-only planning commands. An `ACTION_REQUIRED` Plan for a managed libvirt ordinary Worker `k8s-3..k8s-8` may proceed to human Approval, fresh `READY` Preflight, and an explicitly user-requested capability-gated Apply. `k8s-1`, R3 `k8s-2`, non-allowlist, drifted, or unsafe lifecycle Plans must not proceed; report their blocker or `UPMCTL_PLAN_ONLY_CAPABILITY` and do not create a workaround.
- Never call `vagrant`, `virsh`, `ssh`, `kubectl`, `helm`, `ansible-playbook`, or the legacy setup scripts to perform a mutation.
- `vm ssh` is human-only and text-only; the Skill may explain the exact command but must not attach or simulate a TTY.
- Never create or edit `.upmctl/plans`, `.upmctl/approvals`, `.upmctl/admissions`, operations, or lock files directly.
- Do not claim that Addon mutation, MCP writes, generic VM create/destroy, or arbitrary parameter passthrough are supported. Fixed-topology R3 cluster deploy/destroy/start/stop/restart, R3 tail-worker node add, and R2 node remove/recovery are supported only through their fixed Plan/Approval/Preflight/Apply workflows, with durable per-step Operation receipts and postcondition evidence. Fixed cluster start/stop/restart Operations have an action-specific, receipt-bound `operation resume` path, but this Skill must not automate it: after `PARTIAL` or `INTERRUPTED`, preserve the journal and report the exact human next action. Never fall back to Vagrant or legacy scripts. R2 stop/restart remains limited to eligible ordinary Workers and does not permit direct Vagrant or kubectl mutations, parameters, retries, rollback, or lifecycle resume.

## Report the result

Return a compact audit-oriented summary containing:

- workspace and environment ID;
- observed health and incomplete sources;
- Plan/Approval/Operation identifiers and statuses when present;
- blockers and remediation from upmctl;
- whether any target environment mutation occurred;
- the exact next human or CLI action.

State clearly when no mutation occurred. Never describe a successful Plan or Approval as a successfully changed environment.
