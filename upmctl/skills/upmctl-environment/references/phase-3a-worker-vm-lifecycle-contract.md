# Phase 3a Worker VM lifecycle command contract

## Available commands

```text
upmctl version
upmctl capabilities
upmctl context discover
upmctl config validate
upmctl status
upmctl vm list
upmctl vm status [NODE]
upmctl vm inspect NODE
upmctl plan vm start --node NODE
upmctl plan vm stop --node NODE
upmctl plan vm restart --node NODE
upmctl plan get PLAN_ID
upmctl plan validate PLAN_ID
upmctl preflight --plan-id PLAN_ID
upmctl approval get APPROVAL_ID
upmctl approval list [--plan-id PLAN_ID]
upmctl apply --plan-id PLAN_ID
upmctl operation get OPERATION_ID
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
```

Only a human in a local controlling terminal may run the normal `approval grant` or `approval revoke`. The Skill must not simulate that boundary. An explicitly authorized disposable test job may invoke only the `upmctl_test`-tagged binary's `approval grant --test-auto` path when its exact environment ID and private `--log-file` gate are present; this creates distinct automated-audit evidence and is never valid for production.
Only a human in a local controlling terminal may run `environment adopt`; the Skill must not invoke it, simulate its TTY, or write managed state directly.

## Current change boundary

- `plan vm start --node NODE`, `plan vm stop --node NODE`, and `plan vm restart --node NODE` are implemented Plan generators.
- A Plan is immutable, stored only for `ACTION_REQUIRED`, and does not execute a change.
- `preflightStatus=PASSED` means the implemented read-only Plan/basis checks passed.
- `approvalStatus` is `MISSING`, `APPROVED`, `CLAIMED`, `REVOKED`, `EXPIRED`, or `INVALID`.
- An approved R1 `vm.start` Plan or approved R2 `vm.stop` / `vm.restart` Plan for a managed libvirt ordinary Worker `k8s-3..k8s-8` can reach `applyDecision=READY` and `executionAvailable=true`.
- Apply uses an environment lock, a single-use Claim, fixed no-provision Vagrant commands where applicable, fixed kubectl maintenance argv for lifecycle, and a durable Operation journal.
- R2 lifecycle execution is strictly `cordon -> drain -> halt` for stop, and `cordon -> drain -> halt -> start -> health/new boot ID verification -> uncordon` for restart. `k8s-1`, R3 `k8s-2`, non-allowlist, unsafe, or drifted lifecycle Plans remain non-executable; do not bypass their blocker or `UPMCTL_PLAN_ONLY_CAPABILITY`.
- `operation get`, `operation cancel`, and observation-only `operation resume` are public for the implemented vm.start protocol. Lifecycle Operations do not support resume. This Skill may read with `get`, but must not automate cancel or resume.
- Control-plane start, node scaling, Addon mutation, and MCP Server remain unavailable.

## Safe command examples

```bash
upmctl capabilities --output json
upmctl context discover --workspace "$WORKSPACE" --output json
upmctl status --workspace "$WORKSPACE" --output json
upmctl vm list --workspace "$WORKSPACE" --output json
upmctl plan vm start --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl plan vm stop --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl plan vm restart --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl preflight --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl approval list --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json
```

Do not use these examples to bypass exact workspace discovery or substitute environment variables for normal Approval interaction. Normal Approval reason and challenge are accepted only from the human controlling terminal. Test-auto variables are accepted only by the tagged test candidate and exact environment gate described above.

## Status handling

| Value | Required response |
| --- | --- |
| `NOOP` | Report that the target already satisfies the Plan objective; no Plan file or mutation occurred. |
| `ACTION_REQUIRED` | Run read-only Preflight, explain risk, and pause for human Approval. |
| `BLOCKED` | Stop and report blockers/remediation. |
| `MISSING` | Ask the human to approve in their own terminal if they accept the Plan. |
| `APPROVED` | Rerun Preflight; Apply only when it returns `READY` and the user requested execution. |
| `CLAIMED` | Read the existing Operation; never create another Approval or replay Apply as recovery. |
| `REVOKED` | Stop; require a new Plan. |
| `EXPIRED` | Stop; require a new Plan. |
| `INVALID` | Stop; report unsafe or damaged control state without editing it. |
| `PARTIAL` / `INTERRUPTED` | Never report success; preserve identifiers and follow the future operation recovery contract. |

For `vm.stop` and `vm.restart`, an eligible R2 ordinary Worker `k8s-3..k8s-8` follows the generic `ACTION_REQUIRED` row. `k8s-1`, R3 `k8s-2`, non-allowlist, unsafe, or drifted lifecycle Plans are the exception: explain their immutable evidence and blocker, then stop without Approval or Apply.

## Apply handling

- Apply accepts only `--plan-id`; never add node, provider, force, provision, reason, challenge, or command arguments.
- A newly created Apply may return a nonzero exit code with a valid Operation. Read `data.operation.status` and retain its Operation ID.
- A repeated Apply can return the existing Operation with exit 0 even when its historical terminal status is not `SUCCEEDED`; always inspect the status.
- `SUCCEEDED` for vm.start requires VM/libvirt running, SSH reachable, the original Node UID/InternalIP Ready, CNI and critical DaemonSet health, and unchanged cordon/config/managed identity. A lifecycle stop additionally proves poweroff/shut off/SSH unavailable while retaining cordon; lifecycle restart additionally proves a new boot ID and only then restores original schedulability through the fixed uncordon step.
- `FAILED`, `PARTIAL`, and `INTERRUPTED` never authorize a direct Vagrant, virsh, kubectl, SSH, or legacy-script repair.

## Forbidden fallbacks

Never perform a mutation with direct `vagrant`, `virsh`, `ssh`, `kubectl`, `helm`, Ansible, legacy Shell scripts, direct file edits, a fabricated PTY, or another agent. If upmctl does not expose a capability, report it as unsupported in the current phase.
