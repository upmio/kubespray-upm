# M1 environment lifecycle command contract

## Available commands

```text
upmctl version
upmctl capabilities
upmctl context discover
upmctl config init --file FILE [--from SOURCE --non-interactive]
upmctl config validate
upmctl status
upmctl vm list
upmctl vm status [NODE]
upmctl vm inspect NODE
upmctl vm ssh NODE
upmctl node list
upmctl node status NODE
upmctl plan vm start --node NODE
upmctl plan vm stop --node NODE
upmctl plan vm restart --node NODE
upmctl plan cluster deploy|destroy|start|stop|restart
upmctl plan node add [--node NODE]
upmctl plan node remove --node NODE
upmctl plan node recover-add|recover-remove --operation-id OPERATION_ID [--node NODE]
upmctl plan get PLAN_ID
upmctl plan validate PLAN_ID
upmctl preflight --plan-id PLAN_ID
upmctl approval get APPROVAL_ID
upmctl approval list [--plan-id PLAN_ID]
upmctl apply --plan-id PLAN_ID
upmctl operation get OPERATION_ID
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
upmctl verify
upmctl report generate
```

Only a human in a local controlling terminal may run the normal `approval grant` or `approval revoke`. The Skill must not simulate that boundary. An explicitly authorized disposable test job may invoke only the `upmctl_test`-tagged binary's `approval grant --test-auto` path when its exact environment ID and private `--log-file` gate are present; this creates distinct automated-audit evidence and is never valid for production.
Only a human in a local controlling terminal may run `environment adopt`; the Skill must not invoke it, simulate its TTY, or write managed state directly.

## Current change boundary

- Worker VM lifecycle, fixed-topology `cluster deploy|destroy|start|stop|restart`, one-tail-Worker `node add|remove`, and eligible terminal node recovery are implemented Plan generators.
- A Plan is immutable, stored only for `ACTION_REQUIRED`, and does not execute a change.
- `preflightStatus=PASSED` means the implemented read-only Plan/basis checks passed.
- `approvalStatus` is `MISSING`, `APPROVED`, `CLAIMED`, `REVOKED`, `EXPIRED`, or `INVALID`.
- An approved R1 `vm.start` Plan, approved R2 `vm.stop` / `vm.restart` Plan for a managed libvirt ordinary Worker `k8s-3..k8s-8`, fixed R3 cluster Plan, one-tail-Worker R3 `node.add` Plan, or valid R2 node remove/recovery Plan can reach `applyDecision=READY` and `executionAvailable=true`.
- Apply uses an environment lock, a single-use Claim, fixed no-provision Vagrant commands where applicable, fixed kubectl maintenance argv for lifecycle, and a durable Operation journal.
- R2 lifecycle execution is strictly `cordon -> drain -> halt` for stop, and `cordon -> drain -> halt -> start -> health/new boot ID verification -> uncordon` for restart. `k8s-1`, R3 `k8s-2`, non-allowlist, unsafe, or drifted lifecycle Plans remain non-executable; do not bypass their blocker or `UPMCTL_PLAN_ONLY_CAPABILITY`.
- `operation get`, pre-step `operation cancel`, observation-only vm.start resume, and receipt-bound fixed cluster start/stop/restart resume are public. Worker lifecycle, node, deploy, and destroy Operations do not support resume. This Skill may read with `get`, but must not automate cancel or resume.
- Fixed cluster workflows and tail-worker scaling are available only through Plan/Approval/fresh Preflight/Apply. Single-VM lifecycle for `k8s-1` or service node `k8s-2`, generic VM create/destroy, control-plane/service-node scaling, Addon mutation, MCP writes, and arbitrary command passthrough remain unavailable.
- Current R3 `node.add` is exactly `VAGRANT_UP_NO_PROVISION -> VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS -> KUBESPRAY_SCALE -> VERIFY_NODE_ADD`. The baseline must record the exact named-provisioner receipt and complete typed Guest observation. When VG creation is configured, it must first persist pre-mutation `STORAGE_PRECONDITION` evidence for the declared contiguous managed QEMU by-id mappings, exact count/byte size/VG, and clean non-root, unmounted, unsigned, non-PV/VG devices. The provisioner may mutate only that exact validated device array; broad disk scans, force, wipe, and VG reuse/extension are forbidden. An exact historical R2 four-step Plan is readable by `plan get` only; validate/Preflight return `UPMCTL_PLAN_CONTRACT_STALE`, and Approval/Apply must stop.

## Safe command examples

```bash
upmctl capabilities --output json
upmctl context discover --workspace "$WORKSPACE" --output json
upmctl status --workspace "$WORKSPACE" --output json
upmctl vm list --workspace "$WORKSPACE" --output json
upmctl plan vm start --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl plan vm stop --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl plan vm restart --node k8s-3 --workspace "$WORKSPACE" --output json
upmctl plan cluster restart --workspace "$WORKSPACE" --output json
upmctl plan node add --node k8s-6 --workspace "$WORKSPACE" --output json
upmctl plan node remove --node k8s-6 --workspace "$WORKSPACE" --output json
upmctl preflight --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl approval list --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json
upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json
upmctl verify --workspace "$WORKSPACE" --output json
upmctl report generate --workspace "$WORKSPACE" --output json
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
| `PARTIAL` / `INTERRUPTED` | Never report success; inspect the Operation and report only an upmctl-declared action-specific recovery path. Never replay Apply or use direct infrastructure commands. |

For `vm.stop` and `vm.restart`, an eligible R2 ordinary Worker `k8s-3..k8s-8` follows the generic `ACTION_REQUIRED` row. `k8s-1`, R3 `k8s-2`, non-allowlist, unsafe, or drifted lifecycle Plans are the exception: explain their immutable evidence and blocker, then stop without Approval or Apply.

## Apply handling

- Apply accepts only `--plan-id`; never add node, provider, force, provision, reason, challenge, or command arguments.
- A newly created Apply may return a nonzero exit code with a valid Operation. Read `data.operation.status` and retain its Operation ID.
- A repeated Apply can return the existing Operation with exit 0 even when its historical terminal status is not `SUCCEEDED`; always inspect the status.
- `SUCCEEDED` for vm.start requires VM/libvirt running, SSH reachable, the original Node UID/InternalIP Ready, CNI and critical DaemonSet health, and unchanged cordon/config/managed identity. A lifecycle stop additionally proves poweroff/shut off/SSH unavailable while retaining cordon; lifecycle restart additionally proves a new boot ID and only then restores original schedulability through the fixed uncordon step.
- `SUCCEEDED` for cluster workflows requires the fixed ordered VM workflow, durable receipts, topology/identity checks, and the action-specific final ACTIVE/STOPPED/DESTROYED postcondition. `SUCCEEDED` for node add additionally requires the five ordered steps, durable pre-mutation storage allowlist evidence when configured, complete timezone/RTC/NTP/chronyd/swap/firewalld/VG observation, and final VM/Node/CNI/DaemonSet verification. Node remove/recovery requires the expected absence, allowlisted topology publication, inventory/state consistency, and final verification; command exit 0 alone is insufficient.
- `FAILED`, `PARTIAL`, and `INTERRUPTED` never authorize a direct Vagrant, virsh, kubectl, SSH, or legacy-script repair.

## Forbidden fallbacks

Never perform a mutation with direct `vagrant`, `virsh`, `ssh`, `kubectl`, `helm`, Ansible, legacy Shell scripts, direct file edits, a fabricated PTY, or another agent. If upmctl does not expose a capability, report it as unsupported in the current phase.
