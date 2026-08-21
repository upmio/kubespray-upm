package cli

import "fmt"

const rootHelp = `upmctl - Kubespray UPM environment CLI (Phase 3a; M1 Worker VM lifecycle; M1 managed environment operations)

Usage:
  upmctl [global options] COMMAND [arguments]
  upmctl help [approval|apply|operation|plan|vm|node|environment|config|verify|report]
  upmctl --help
  upmctl -h

Global options:
  --workspace PATH       Deployment workspace (prefer an absolute path)
  --output FORMAT        text, json, or jsonl; help itself is always text
  --request-id ID        Correlation ID for output and optional runtime logs
  --timeout DURATION     Positive Go duration such as 30s or 2m
  --log-file PATH        Append privacy-minimized JSONL lifecycle logs
  --no-color             Keep text output color-free

Available command groups:
  environment            Adopt, discover, validate, and observe an environment
  config                 Initialize or statically validate declarative environment input
  vm                     List and inspect Vagrant/libvirt-backed VMs
  node                   List and inspect Kubernetes Nodes
  plan                   Create or inspect immutable VM, cluster, and node Plans
  approval               Human approval, test-only auto approval, and queries
  apply                  Execute one approved fixed VM, cluster, or node Plan
  operation              Inspect or safely control durable Operations
  verify                 Verify current VM, Kubernetes, and cluster health
  report                 Generate a current-state operational report

Other available commands:
  version
  capabilities
  preflight --plan-id PLAN_ID

Safety boundary:
  All mutations execute immutable Plans for a managed libvirt workspace and
  require local human controlling-TTY approval, except for the explicitly tagged
  disposable test candidate's audited --test-auto path. VM lifecycle changes use the fixed
  workflow cordon -> drain -> halt -> [start -> health and new boot ID ->
  uncordon]. A successful stop remains cordoned; restart uncordons only after
  its required fresh postcondition. Cluster deploy/destroy and one-tail-Worker
  add/remove use fixed Vagrant, Kubespray, and Kubernetes drain workflows.
  vm.stop and vm.restart are R2 safety-assessed lifecycle operations; only
  eligible ordinary Workers may cross the approval and apply boundary. k8s-1 and k8s-2 lifecycle Plans cannot be
  approved or applied.
  Control-plane and service-node scaling, Addon lifecycle, MCP writes, force, and
  argument passthrough remain unavailable. Operation cancel never stops a process
  or rolls back side effects.

Run "upmctl help GROUP" for group-specific help.
`

const configHelp = `upmctl config help (Phase 3b; declarative configuration)

Usage:
  upmctl config init --file FILE --interactive
  upmctl config init --file FILE --from SOURCE --non-interactive
  upmctl config validate --file FILE
  upmctl config validate [--workspace PATH]

Commands:
  init                   Strictly normalize and create a new private JSON config
  validate --file        Statically validate one YAML or JSON EnvironmentConfig
  validate               Validate the legacy workspace config.rb allowlist

Boundary:
  The non-interactive init path reads only SOURCE and creates only a previously
  absent FILE with no-overwrite semantics. It does not create a workspace or
  .upmctl state and never calls Vagrant, libvirt, Kubespray, kubectl, Helm, or
  Shell. SOURCE may be YAML or JSON; the generated file is normalized JSON.
  --file commands do not accept --workspace. Secret values and full secret
  reference paths are never displayed. Host capacity, bridge/address occupancy,
  and secret-file readability remain NOT_CHECKED until a future deploy phase.
  The interactive wizard reads only typed values from the local controlling
  TTY, displays a redacted static summary, and requires an exact confirmation
  challenge before publishing. It never asks for passwords or tokens, never
  reads workspace/host state, and publishes through the same private 0600
  no-overwrite boundary as non-interactive init. Blank input accepts the
  displayed default; typing cancel or closing the terminal returns
  UPMCTL_INTERRUPTED. A non-TTY invocation returns UPMCTL_INTERACTIVE_REQUIRED.

Global options include --output, --request-id, --timeout, --log-file, and
--no-color. Run "upmctl help" for their descriptions.
`

const environmentHelp = `upmctl environment help (Phase 3a; M1 Worker VM lifecycle)

Usage:
  upmctl environment adopt --environment-id ENV_ID --workspace PATH
  upmctl context discover [--workspace PATH]
  upmctl config validate [--workspace PATH]
  upmctl status [--workspace PATH]

Commands:
  environment adopt      Bind a verified legacy libvirt workspace as managed
  context discover       Find the repository/deployment workspace without mutation
  config validate        Parse the supported config.rb subset without executing Ruby
  status                 Correlate context, config, VM, and Kubernetes observations

Boundary:
  Adoption is the only environment command that writes local control state. It
  creates only .upmctl/state.json, never runs Vagrant, virsh, kubectl, or Ruby,
  and refuses existing control-state, other providers, or unsafe metadata.
  Legacy or invalid workspaces receive conservative, limited observation. Managed
  VM observation requires a valid .upmctl/state.json binding. These commands do
  not deploy, repair, start, stop, or otherwise change the target environment.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const vmHelp = `upmctl vm help (Phase 3a; M1 Worker VM lifecycle)

Usage:
  upmctl vm list [--workspace PATH]
  upmctl vm status [NODE] [--workspace PATH]
  upmctl vm inspect NODE [--workspace PATH]
  upmctl vm ssh NODE [--workspace PATH]

Commands:
  list                   List expected VMs and correlated health
  status [NODE]          Show all VM status or one named VM
  inspect NODE           Show the complete read-only VM inspection

Boundary:
  VM observation commands are read-only. vm ssh is a human-only break-glass
  session: it requires a local controlling TTY, text output, a managed running
  VM with complete identity, and executes only "vagrant ssh NODE". It is not
  available to Skills, MCP, CI, pipes, or automation. Direct VM start, stop,
  restart, repair, destroy, and argument passthrough are not available. An eligible
  ordinary Worker k8s-3 through k8s-8 can change only through Plan, local human
  TTY approval, fresh preflight, and apply. vm.stop/vm.restart use their fixed
  maintenance workflow; Plan creation itself never changes the target
  environment. k8s-1 and k8s-2 lifecycle execution remains unavailable.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const nodeHelp = `upmctl node help (M1 Kubernetes Node observation)

Usage:
  upmctl node list [--workspace PATH]
  upmctl node status [NODE] [--workspace PATH]

Commands:
  list                   List correlated Vagrant/libvirt/Kubernetes Node state
  status [NODE]          Show all Nodes or one exact managed Node

Boundary:
  Node observation is read-only. Scaling is requested through
  plan node add|remove, where only the next contiguous or highest ordinary
  Worker can be changed. Control-plane and service-node scaling, arbitrary
  node names, and direct kubectl mutation are unavailable.
`

const verifyHelp = `upmctl verify help (M1 verification)

Usage:
  upmctl verify [--workspace PATH]

Boundary:
  verify performs bounded read-only Vagrant/libvirt/Kubernetes observation,
  checks Node readiness, CNI, critical DaemonSets and DNS, and returns a
  structured VerificationResult. Exit 0 means complete verification; exit 3
  means a complete result was produced but safety findings remain. It never
  creates Plans, Approvals, Claims or Operations.
`

const reportHelp = `upmctl report help (M1 current-state report)

Usage:
  upmctl report generate [--workspace PATH]

Boundary:
  report generate wraps the current verify result and emits a stable report
  suitable for an incident or change record. It does not invent before/after
  state; immutable Operation journals remain authoritative for mutations. Exit
  0 means complete verification and exit 3 means the report is complete but
  contains blockers.
`

const planHelp = `upmctl plan help (M1 environment lifecycle)

Usage:
  upmctl plan vm start --node k8s-N [--workspace PATH]
  upmctl plan vm stop --node k8s-N [--workspace PATH]
  upmctl plan vm restart --node k8s-N [--workspace PATH]
  upmctl plan cluster start|stop|restart [--workspace PATH]
  upmctl plan cluster deploy|destroy [--workspace PATH]
  upmctl plan node add|remove [--node k8s-N] [--workspace PATH]
  upmctl plan node recover-add --operation-id OPERATION_ID [--node k8s-N] [--workspace PATH]
  upmctl plan node recover-remove --operation-id OPERATION_ID [--node k8s-N] [--workspace PATH]
  upmctl plan get PLAN_ID [--workspace PATH]
  upmctl plan validate PLAN_ID [--workspace PATH]
  upmctl preflight --plan-id PLAN_ID [--workspace PATH]

Commands:
  plan vm start          Produce NOOP, BLOCKED, or ACTION_REQUIRED; never execute
  plan vm stop           Produce an R2 safety-assessed lifecycle Plan; never execute here
  plan vm restart        Produce an R2 safety-assessed lifecycle Plan; never execute here
  plan cluster ...       Produce an R3 lifecycle or deploy/destroy Plan; never execute here
  plan node ...          Produce an R3 add, R2 remove, or audited R2 recovery Plan; never execute here
  plan get               Safely read and inspect an immutable stored Plan
  plan validate          Validate Plan integrity, TTL, and local basis bindings
  preflight              Re-observe read-only state and report conservative readiness

Boundary:
  A Plan command is read-only for the target environment. Eligible ordinary
  Worker vm.start (R1), vm.stop/vm.restart (R2), fixed-topology cluster
  lifecycle/deploy/destroy (R3), one-tail-Worker node add (R3), node remove
  (R2), and audited node recovery (R2)
  Plans can subsequently enter local human TTY approval and apply. Lifecycle
  Plans bind inventory, VM identity, disruption, and restart boot-ID evidence;
  environment Plans bind config, Managed State, inventory and observed state.
  Every Plan command rejects force, provision, provider, command, and
  argument-passthrough options. node add/remove affect only the next/highest
  ordinary Worker and never control-plane or service nodes. recover-add binds
  a terminal partial/interrupted node.add Operation and creates a new cleanup
  Plan; recover-remove binds a terminal node.remove VM boundary and publishes
  only allowlisted topology state; neither resumes or replays the old Operation.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const approvalHelp = `upmctl approval help (M1 managed environment operations)

Usage:
  upmctl approval grant --plan-id PLAN_ID [--workspace PATH]
  upmctl approval grant --plan-id PLAN_ID --test-auto --log-file PATH [--workspace PATH]
  upmctl approval get APPROVAL_ID [--workspace PATH]
  upmctl approval list [--plan-id PLAN_ID] [--workspace PATH]
  upmctl approval revoke APPROVAL_ID [--workspace PATH]

Commands:
  grant                  Create one immutable Approval for an eligible Plan
  get                    Read one Approval and its current status
  list                   Read Approvals, optionally filtered by Plan ID
  revoke                 Create an immutable revocation; never edit the Approval

Human boundary:
  grant and revoke must be run by a human from the local controlling TTY. Reason
  and exact challenge confirmation are read from /dev/tty. Skill, MCP, CI, pipes,
  background jobs, --yes, --force, and reason/actor flags cannot approve or revoke.
  TTY and OS actor observations are audit evidence, not cryptographic proof of a
  real-world identity. get and list are read-only and may be used by an Agent.

Test boundary:
  --test-auto is available only in an explicitly upmctl_test-tagged candidate,
  requires UPMCTL_TEST_AUTO_APPROVAL=1 and an exact UPMCTL_TEST_ENVIRONMENT_ID,
  and requires --log-file. It emits test-auto-approval-v1 evidence with
  automated-audit labels; it is intended only for disposable/CI test workspaces
  and is unavailable in normal release builds. It never changes the human path.

Execution boundary:
  Approval records human intent only and never executes a Plan. Eligible Plans
  are R1 vm.start and R2 vm.stop/vm.restart for ordinary Workers k8s-3 through
  k8s-8, plus node add/remove and R3 fixed
  cluster lifecycle/deploy/destroy. Apply re-observes and revalidates the exact
  immutable Plan under the environment lock. A Claim consumes an Approval once;
  Claim and revocation are mutually exclusive. k8s-1 and k8s-2 lifecycle Plans cannot be approved
  for single-VM execution.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const applyHelp = `upmctl apply help (M1 fixed environment executors)

Usage:
  upmctl apply --plan-id PLAN_ID [--workspace PATH]

Boundary:
  Apply accepts only one immutable Plan ID. It does not accept node, provider,
  force, provision, reason, challenge, or external-command arguments. Fixed
  executors cover ordinary Worker vm.start/stop/restart, cluster
  deploy/destroy/start/stop/restart, and one-tail-Worker node add/remove. VM
  lifecycle uses cordon -> drain -> halt, with restart adding start -> verified
  health/new boot ID -> uncordon. Cluster operations use serial Vagrant
  workflows. R3 node add is exactly Vagrant up without provisioning -> fixed
  named Guest Baseline provisioners -> Kubespray facts -> scale -> verify. If
  typed config requests a data-disk volume group, a complete, durable, read-only
  storage precondition for the exact managed QEMU by-id allowlist must precede
  all baseline mutation. Complete structured Guest evidence must precede facts
  and scale. R2 node remove uses fresh disruption checks, drain, Kubespray
  remove-node, then Vagrant destroy.
  k8s-1 and k8s-2 lifecycle Plans are rejected.
  Every command is guarded by the environment lock, Claim, durable Operation,
  fixed argv, fresh observation and postconditions. No rollback or blind replay
  occurs after PARTIAL or INTERRUPTED results.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const operationHelp = `upmctl operation help (M1 durable Operation controls and action-specific recovery)

Usage:
  upmctl operation get OPERATION_ID [--workspace PATH]
  upmctl operation cancel OPERATION_ID [--workspace PATH]
  upmctl operation resume OPERATION_ID [--workspace PATH]

Commands:
  get                    Strictly reconstruct immutable Operation state offline
  cancel                 Cancel only before any execution step has started
  resume                 Re-observe a PARTIAL or INTERRUPTED vm.start or cluster lifecycle Operation

Boundary:
  get reads and validates the Operation header, Claim, and complete journal. It
  does not acquire execution rights, observe infrastructure, repair artifacts,
  or write state. cancel takes the Environment lock and can append CANCELLED only
  while no STEP_RUNNING event exists; it never sends a signal, stops a VM, or
  rolls back effects. resume takes the same lock and begins a recovery attempt
  with fresh observation. The vm.start recovery path never replays Vagrant.
  Fixed cluster start/stop/restart Operations use their durable per-step receipt
  boundary: a proven completed step is recorded once, and only the first
  unproven step may continue. Unknown receipt, identity/inventory drift, or
  unsafe observation fails closed without replay. vm.stop/vm.restart, node,
  cluster deploy/destroy, and other environment Operations do not support
  resume; their workflow is never guessed, replayed, or automatically
  compensated. Inspect the durable journal and follow the action-specific
  recovery runbook instead.

Arguments:
  cancel and resume accept exactly one OPERATION_ID. They reject force, reason,
  node/target overrides, external commands, provisioning, and argument passthrough.

Exit status:
  successful or idempotent terminal result 0; conflict 3; PARTIAL 5;
  INTERRUPTED or still-running recovery 6; internal/output failure 70.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

func parseHelpRequest(args []string) (topic string, requested bool, err error) {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		return "", true, nil
	}
	if len(args) == 0 || args[0] != "help" {
		return "", false, nil
	}
	if len(args) == 1 {
		return "", true, nil
	}
	if len(args) != 2 || !knownHelpTopic(args[1]) {
		return "", true, fmt.Errorf("help topic must be one of approval, apply, operation, plan, vm, node, environment, config, verify, or report")
	}
	return args[1], true, nil
}

func knownHelpTopic(topic string) bool {
	switch topic {
	case "approval", "apply", "operation", "plan", "vm", "node", "environment", "config", "verify", "report":
		return true
	default:
		return false
	}
}

func helpText(topic string) string {
	switch topic {
	case "approval":
		return approvalHelp
	case "apply":
		return applyHelp
	case "operation":
		return operationHelp
	case "plan":
		return planHelp
	case "vm":
		return vmHelp
	case "node":
		return nodeHelp
	case "environment":
		return environmentHelp
	case "config":
		return configHelp
	case "verify":
		return verifyHelp
	case "report":
		return reportHelp
	default:
		return rootHelp
	}
}
