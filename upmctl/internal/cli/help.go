package cli

import "fmt"

const rootHelp = `upmctl - Kubespray UPM environment CLI (Phase 3a; M1 Worker VM lifecycle; Phase 3b declarative config)

Usage:
  upmctl [global options] COMMAND [arguments]
  upmctl help [approval|apply|operation|plan|vm|environment|config]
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
  plan                   Create or inspect immutable VM lifecycle Plans
  approval               Human TTY approval and read-only approval queries
  apply                  Execute one approved eligible ordinary-Worker VM Plan
  operation              Inspect, safely cancel, or observation-resume vm.start Operations

Other available commands:
  version
  capabilities
  preflight --plan-id PLAN_ID

Safety boundary:
  Phase 3a executes immutable Plans only for ordinary Workers k8s-3 through
  k8s-8 managed by libvirt. vm.start is R1; vm.stop and vm.restart are R2 and
  require local human controlling-TTY approval. Lifecycle changes use the fixed
  workflow cordon -> drain -> halt -> [start -> health and new boot ID ->
  uncordon]. A successful stop remains cordoned; restart uncordons only after
  its required fresh postcondition. k8s-1 and k8s-2 lifecycle Plans cannot be
  approved or applied. Control-plane VM mutation, provisioning, cluster
  deployment, node changes, force, and argument passthrough remain unavailable.
  Operation cancel never stops a process or rolls back side effects. Lifecycle
  Operation resume is unavailable; vm.start resume only re-observes recovery
  state and never replays Vagrant.

Run "upmctl help GROUP" for group-specific help.
`

const configHelp = `upmctl config help (Phase 3b; declarative configuration)

Usage:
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
  The interactive wizard is not available in this Phase 3b slice.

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

Commands:
  list                   List expected VMs and correlated health
  status [NODE]          Show all VM status or one named VM
  inspect NODE           Show the complete read-only VM inspection

Boundary:
  VM observation commands are read-only. Direct VM start, stop, restart, ssh,
  repair, destroy, and argument passthrough are not available. An eligible
  ordinary Worker k8s-3 through k8s-8 can change only through Plan, local human
  TTY approval, fresh preflight, and apply. vm.stop/vm.restart use their fixed
  maintenance workflow; Plan creation itself never changes the target
  environment. k8s-1 and k8s-2 lifecycle execution remains unavailable.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const planHelp = `upmctl plan help (Phase 3a; M1 Worker VM lifecycle)

Usage:
  upmctl plan vm start --node k8s-N [--workspace PATH]
  upmctl plan vm stop --node k8s-N [--workspace PATH]
  upmctl plan vm restart --node k8s-N [--workspace PATH]
  upmctl plan cluster start|stop|restart [--workspace PATH]
  upmctl plan get PLAN_ID [--workspace PATH]
  upmctl plan validate PLAN_ID [--workspace PATH]
  upmctl preflight --plan-id PLAN_ID [--workspace PATH]

Commands:
  plan vm start          Produce NOOP, BLOCKED, or ACTION_REQUIRED; never execute
  plan vm stop           Produce an R2 safety-assessed lifecycle Plan; never execute here
  plan vm restart        Produce an R2 safety-assessed lifecycle Plan; never execute here
  plan cluster ...       Produce an R3 full-cluster lifecycle Plan; never execute here
  plan get               Safely read and inspect an immutable stored Plan
  plan validate          Validate Plan integrity, TTL, and local basis bindings
  preflight              Re-observe read-only state and report conservative readiness

Boundary:
  A Plan command is read-only for the target environment. Eligible ordinary
  Worker vm.start (R1) and vm.stop/vm.restart (R2) Plans can subsequently enter
  local human TTY approval and apply. Lifecycle execution is limited to
  k8s-3 through k8s-8 and binds inventory, VM, disruption, and restart boot-ID
  evidence into the immutable Plan. k8s-1 and k8s-2 lifecycle Plans cannot be
  approved or applied. cluster, node, and addon Plans remain unavailable. Every
  Plan command rejects force, provision, provider, command, and argument-
  passthrough options.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const approvalHelp = `upmctl approval help (Phase 3a; M1 Worker VM lifecycle)

Usage:
  upmctl approval grant --plan-id PLAN_ID [--workspace PATH]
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

Execution boundary:
  Approval records human intent only and never executes a Plan. Eligible Plans
  are R1 vm.start and R2 vm.stop/vm.restart for ordinary Workers k8s-3 through
  k8s-8. Apply re-observes and revalidates the exact immutable Plan under the
  environment lock. A Claim consumes an Approval once; Claim and revocation are
  mutually exclusive. k8s-1 and k8s-2 lifecycle Plans cannot be approved.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const applyHelp = `upmctl apply help (Phase 3a; M1 Worker VM lifecycle)

Usage:
  upmctl apply --plan-id PLAN_ID [--workspace PATH]

Boundary:
  Apply accepts only one immutable Plan ID. It does not accept node, provider,
  force, provision, reason, challenge, or external-command arguments. Executable
  scope is ordinary Worker k8s-3 through k8s-8: R1 vm.start and R2 vm.stop or
  vm.restart. Lifecycle Apply requires local human TTY approval and uses only
  cordon -> drain -> halt, plus start -> verified health/new boot ID -> uncordon
  for restart. Apply takes the environment lock, re-observes all Plan bases, and
  records durable Operation intent and a one-use Claim before each fixed command.
  k8s-1 and k8s-2 lifecycle Plans are rejected. Stop and partial lifecycle work
  remain cordoned; no rollback, automatic compensation, or command replay occurs.

Global options include --output, --request-id, --timeout, --log-file,
--workspace, and --no-color. Run "upmctl help" for their descriptions.
`

const operationHelp = `upmctl operation help (Phase 3a; vm.start recovery only)

Usage:
  upmctl operation get OPERATION_ID [--workspace PATH]
  upmctl operation cancel OPERATION_ID [--workspace PATH]
  upmctl operation resume OPERATION_ID [--workspace PATH]

Commands:
  get                    Strictly reconstruct immutable Operation state offline
  cancel                 Cancel only before any execution step has started
  resume                 Re-observe a PARTIAL or INTERRUPTED vm.start Operation

Boundary:
  get reads and validates the Operation header, Claim, and complete journal. It
  does not acquire execution rights, observe infrastructure, repair artifacts,
  or write state. cancel takes the Environment lock and can append CANCELLED only
  while no STEP_RUNNING event exists; it never sends a signal, stops a VM, or
  rolls back effects. resume takes the same lock and begins a recovery attempt
  with fresh observation. The vm.start recovery path never replays Vagrant.
  vm.stop and vm.restart Operations do not support resume; their workflow is
  never guessed, replayed, or automatically compensated.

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
		return "", true, fmt.Errorf("help topic must be one of approval, apply, operation, plan, vm, environment, or config")
	}
	return args[1], true, nil
}

func knownHelpTopic(topic string) bool {
	switch topic {
	case "approval", "apply", "operation", "plan", "vm", "environment", "config":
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
	case "environment":
		return environmentHelp
	case "config":
		return configHelp
	default:
		return rootHelp
	}
}
