package plan

import (
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// EnvironmentMutationInput is the read-only evidence used by cluster deploy /
// destroy and tail-worker add / remove planning.  It deliberately contains no
// command or executable fields; those are selected only by the Application
// Service after the immutable Plan has been approved.
type EnvironmentMutationInput struct {
	EnvironmentID       string
	ConfigDigest        string
	ManagedStateDigest  string
	ObservedStateDigest string
	InventoryDigest     string
	Observed            vm.List
	NodeCount           int
	Prefix              string
	Action              string
	Node                string
	Now                 time.Time
	TTL                 time.Duration
	RecoveryOperationID string
	// RecoveryNeedsKubespray is derived from the referenced node.add journal
	// and current read-only observation.  It is intentionally represented by
	// the immutable step list rather than a caller-controlled command flag.
	RecoveryNeedsKubespray bool
	// RecoveryMaintenance binds the complete workload/storage disruption proof
	// only for the recover-add variant that will invoke remove-node. The
	// no-remove-node variant must leave this nil.
	RecoveryMaintenance *MaintenanceEvidence
}

func NewClusterDeploy(input EnvironmentMutationInput) (Plan, error) {
	return newEnvironmentMutation(input, ActionClusterDeploy, "cluster")
}

func NewClusterDestroy(input EnvironmentMutationInput) (Plan, error) {
	return newEnvironmentMutation(input, ActionClusterDestroy, "cluster")
}

func NewNodeAdd(input EnvironmentMutationInput) (Plan, error) {
	if input.Node == "" {
		input.Node = fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount+1)
	}
	return newEnvironmentMutation(input, ActionNodeAdd, input.Node)
}

func NewNodeRemove(input EnvironmentMutationInput) (Plan, error) {
	if input.Node == "" {
		input.Node = fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount)
	}
	return newEnvironmentMutation(input, ActionNodeRemove, input.Node)
}

// NewNodeAddRecovery creates a new, independently approvable cleanup Plan for
// an interrupted node.add whose VM boundary completed but Kubernetes scaling
// did not. It never resumes or replays the old Operation.
func NewNodeAddRecovery(input EnvironmentMutationInput, operationID string) (Plan, error) {
	if !regexp.MustCompile(`^operation-[0-9a-f]{64}$`).MatchString(operationID) {
		return Plan{}, fmt.Errorf("recovery operation ID is invalid")
	}
	if input.Node == "" {
		input.Node = fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount)
	}
	input.RecoveryOperationID = operationID
	return newEnvironmentMutation(input, ActionNodeAddRecovery, input.Node)
}

// NewNodeRemoveRecovery creates an independently approvable topology repair
// Plan after node.remove crossed the VM destroy boundary but stopped before
// publishing the reduced generated inventory and Managed State.
func NewNodeRemoveRecovery(input EnvironmentMutationInput, operationID string) (Plan, error) {
	if !regexp.MustCompile(`^operation-[0-9a-f]{64}$`).MatchString(operationID) {
		return Plan{}, fmt.Errorf("recovery operation ID is invalid")
	}
	if input.Node == "" {
		input.Node = fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount+1)
	}
	input.RecoveryOperationID = operationID
	return newEnvironmentMutation(input, ActionNodeRemoveRecovery, input.Node)
}

func newEnvironmentMutation(input EnvironmentMutationInput, action, target string) (Plan, error) {
	if input.TTL == 0 {
		input.TTL = DefaultTTL
	}
	if input.TTL != DefaultTTL || input.Now.IsZero() {
		return Plan{}, fmt.Errorf("environment mutation Plan requires the fixed %s TTL and creation time", DefaultTTL)
	}
	for name, value := range map[string]string{
		"configDigest": input.ConfigDigest, "managedStateDigest": input.ManagedStateDigest,
		"observedStateDigest": input.ObservedStateDigest, "inventoryDigest": input.InventoryDigest,
	} {
		if !digestPattern.MatchString(value) {
			return Plan{}, fmt.Errorf("%s is invalid", name)
		}
	}
	if input.EnvironmentID == "" || input.NodeCount < 3 || input.NodeCount > 8 {
		return Plan{}, fmt.Errorf("environment mutation topology is invalid")
	}
	if action == ActionNodeAdd && (input.NodeCount >= 8 || !workerPattern.MatchString(target)) {
		return Plan{}, fmt.Errorf("node add target is outside the supported tail-worker range")
	}
	if action == ActionNodeRemove && (input.NodeCount <= 3 || !workerPattern.MatchString(target)) {
		return Plan{}, fmt.Errorf("node remove target is outside the supported tail-worker range")
	}
	if action == ActionNodeAddRecovery && !workerPattern.MatchString(target) {
		return Plan{}, fmt.Errorf("node add recovery target is outside the supported tail-worker range")
	}
	if action == ActionNodeRemoveRecovery && !workerPattern.MatchString(target) {
		return Plan{}, fmt.Errorf("node remove recovery target is outside the supported tail-worker range")
	}
	if action == ActionClusterDeploy || action == ActionClusterDestroy {
		target = "cluster"
	}
	created := input.Now.UTC()
	risks := map[string]string{
		ActionClusterDeploy: "R3", ActionClusterDestroy: "R3",
		ActionNodeAdd: "R3", ActionNodeRemove: "R2", ActionNodeAddRecovery: "R2", ActionNodeRemoveRecovery: "R2",
	}
	steps := environmentSteps(action, target, input.RecoveryNeedsKubespray)
	refs := []string{"AC-M1-ENV-001", "AC-M1-ENV-002", "AC-M1-ENV-003"}
	plan := Plan{
		APIVersion: APIVersion, Kind: Kind, EnvironmentID: input.EnvironmentID, Action: action,
		Disposition: DispositionActionRequired, CreatedAt: created.Format(time.RFC3339Nano),
		ExpiresAt: created.Add(input.TTL).Format(time.RFC3339Nano), RiskLevel: risks[action],
		Basis:  Basis{ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest, InventoryDigest: input.InventoryDigest},
		Target: Target{Kind: "Cluster", Name: target}, AffectedResources: []string{target},
		Preconditions: []string{"MANAGED_ENVIRONMENT_VALID", "CONFIG_SAFE_COMPLETE", "FIXED_LIBVIRT_TOPOLOGY", "NO_CONCURRENT_OPERATION", "PLAN_DIGESTS_UNCHANGED_AT_APPLY"},
		Blockers:      []string{}, RejectionConditions: []string{"CONFIG_DRIFT", "MANAGED_STATE_DRIFT", "OBSERVED_STATE_DRIFT", "TOPOLOGY_DRIFT", "UNSAFE_WORKLOAD_OR_STORAGE_STATE", "CONCURRENT_OPERATION"},
		IrreversibleActions: []string{}, DataImpact: []string{}, ExpectedDisruption: []string{"managed environment topology changes"},
		ApprovalScope: action + ":" + target, AcceptanceRefs: refs, Steps: steps,
	}
	if action == ActionNodeAddRecovery || action == ActionNodeRemoveRecovery {
		plan.Target.Kind = "Node"
		plan.RecoveryOfOperationID = input.RecoveryOperationID
	}
	if action == ActionNodeAddRecovery {
		if input.RecoveryNeedsKubespray {
			if input.RecoveryMaintenance == nil {
				return Plan{}, fmt.Errorf("node add recovery remove-node requires immutable disruption evidence")
			}
			copy := *input.RecoveryMaintenance
			plan.Maintenance = &copy
			plan.Basis.DisruptionDigest = copy.Disruption.Digest
		} else if input.RecoveryMaintenance != nil {
			return Plan{}, fmt.Errorf("node add recovery without remove-node must not carry disruption evidence")
		}
		plan.DataImpact = []string{"remove only the VM and topology declaration left by the interrupted node.add"}
		plan.ExpectedDisruption = []string{"the partially created tail Worker is removed"}
	}
	if action == ActionNodeRemoveRecovery {
		plan.DataImpact = []string{"publish only the reduced config, generated inventory, and Managed State after node.remove VM destruction"}
		plan.ExpectedDisruption = []string{"no external VM or Kubernetes command is executed"}
	}
	if action == ActionNodeAdd || action == ActionNodeRemove {
		plan.Target.Kind = "Node"
		plan.DataImpact = []string{"managed Vagrant/Kubespray topology changes for one tail Worker"}
	}
	if action == ActionClusterDestroy {
		plan.IrreversibleActions = []string{"destroy all managed cluster VMs and their Vagrant metadata"}
		plan.DataImpact = []string{"all cluster workloads and local VM data become unavailable"}
	}
	// The planner is intentionally conservative about obvious current-state
	// no-ops and topology mistakes.  It never invokes Vagrant or Kubernetes.
	if action == ActionClusterDestroy && len(input.Observed.Machines) == 0 {
		plan.Disposition, plan.RiskLevel, plan.ApprovalScope, plan.Steps, plan.AffectedResources, plan.Basis.InventoryDigest = DispositionNoop, "R0", "none", []Step{}, []string{}, ""
	}
	if action == ActionNodeAdd && input.NodeCount >= 8 {
		plan = blockedEnvironmentPlan(plan, "NODE_COUNT_LIMIT_REACHED")
	}
	if action == ActionNodeRemove && input.NodeCount <= 3 {
		plan = blockedEnvironmentPlan(plan, "NODE_COUNT_LIMIT_REACHED")
	}
	if action == ActionNodeRemove && target != fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount) {
		plan = blockedEnvironmentPlan(plan, "ONLY_HIGHEST_WORKER_CAN_BE_REMOVED")
	}
	if action == ActionNodeAdd && target != fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount+1) {
		plan = blockedEnvironmentPlan(plan, "ONLY_NEXT_CONTIGUOUS_WORKER_CAN_BE_ADDED")
	}
	if action == ActionNodeAddRecovery && target != fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount) {
		plan = blockedEnvironmentPlan(plan, "RECOVERY_TARGET_MUST_BE_CURRENT_TAIL_WORKER")
	}
	if action == ActionNodeRemoveRecovery && target != fmt.Sprintf("%s-%d", input.Prefix, input.NodeCount+1) {
		plan = blockedEnvironmentPlan(plan, "RECOVERY_TARGET_MUST_BE_REMOVED_TAIL_WORKER")
	}
	// vm.Service.List includes config-declared nodes even when a destroyed
	// workspace has no Vagrant metadata or libvirt identity.  A deploy baseline
	// is empty when no expected machine retains a managed identity; checking the
	// slice length would incorrectly block every redeploy after destroy.
	if action == ActionClusterDeploy && hasManagedMachines(input.Observed) {
		plan = blockedEnvironmentPlan(plan, "CLUSTER_ALREADY_HAS_MANAGED_MACHINES")
	}
	digest, err := plan.ExpectedDigest()
	if err != nil {
		return Plan{}, err
	}
	plan.PlanDigest = digest
	plan.PlanID, err = plan.ExpectedID()
	if err != nil {
		return Plan{}, err
	}
	if err := Validate(plan); err != nil {
		return Plan{}, err
	}
	if plan.Disposition == DispositionActionRequired {
		if err := ValidateActionContract(plan); err != nil {
			return Plan{}, err
		}
	}
	return plan, nil
}

func hasManagedMachines(observed vm.List) bool {
	for _, machine := range observed.Machines {
		if machine.Managed && machine.Identity.LibvirtUUID != "" {
			return true
		}
	}
	return false
}

func environmentSteps(action, target string, recoveryNeedsKubespray bool) []Step {
	codes := map[string][]string{
		ActionClusterDeploy:      {"VAGRANT_UP_PROVISION", "VERIFY_CLUSTER"},
		ActionClusterDestroy:     {"VAGRANT_DESTROY_CLUSTER", "VERIFY_CLUSTER_ABSENT"},
		ActionNodeAdd:            {"VAGRANT_UP_NO_PROVISION", "VAGRANT_GUEST_BASELINE", "KUBESPRAY_FACTS", "KUBESPRAY_SCALE", "VERIFY_NODE_ADD"},
		ActionNodeRemove:         {"KUBECTL_DRAIN_NODE", "KUBESPRAY_REMOVE_NODE", "VAGRANT_DESTROY_NODE", "VERIFY_NODE_REMOVE"},
		ActionNodeAddRecovery:    {"VAGRANT_DESTROY_NODE_RECOVERY", "VERIFY_NODE_ADD_RECOVERY"},
		ActionNodeRemoveRecovery: {"RECONCILE_NODE_REMOVE_TOPOLOGY", "VERIFY_NODE_REMOVE_RECOVERY"},
	}
	if action == ActionNodeAddRecovery && recoveryNeedsKubespray {
		codes[action] = []string{"KUBESPRAY_REMOVE_NODE", "VAGRANT_DESTROY_NODE_RECOVERY", "VERIFY_NODE_ADD_RECOVERY"}
	}
	result := make([]Step, 0, len(codes[action]))
	for index, code := range codes[action] {
		result = append(result, Step{ID: fmt.Sprintf("%s-%02d", action, index+1), Code: code, Resource: target, Postconditions: []string{"fixed executor boundary completed and fresh postcondition was observed"}, AcceptanceRefs: []string{"AC-M1-ENV-001", "AC-M1-ENV-002", "AC-M1-ENV-003"}})
	}
	return result
}

func blockedEnvironmentPlan(value Plan, blocker string) Plan {
	value.Disposition, value.RiskLevel, value.ApprovalScope = DispositionBlocked, "R0", "none"
	value.Blockers = append(value.Blockers, blocker)
	value.Steps, value.AffectedResources = []Step{}, []string{}
	value.Basis.InventoryDigest = ""
	value.Basis.DisruptionDigest = ""
	value.Maintenance = nil
	return value
}

// EnvironmentMutationTargetNames returns the canonical node names represented
// by a fixed tail-worker plan.  It is kept small and deterministic for callers
// that need to render an impact summary.
func EnvironmentMutationTargetNames(p Plan) []string {
	if p.Target.Kind == "Node" {
		return []string{p.Target.Name}
	}
	return append([]string(nil), p.AffectedResources...)
}

func sortEnvironmentSteps(steps []Step) []Step {
	result := append([]Step(nil), steps...)
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}
