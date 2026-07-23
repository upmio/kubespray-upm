package plan

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// VMLifecycleInput supplies the complete read-only evidence for one M1 stop
// or restart Plan. The planner never runs a command; the application layer
// must obtain these observations through the closed inventory and disruption
// readers before calling it.
type VMLifecycleInput struct {
	EnvironmentID       string
	ConfigDigest        string
	ManagedStateDigest  string
	ObservedStateDigest string
	Observed            vm.List
	Inventory           inventory.Result
	Disruption          disruption.Result
	Node                string
	Now                 time.Time
	TTL                 time.Duration
}

func NewVMStop(input VMLifecycleInput) (Plan, error) {
	return newVMLifecycle(ActionVMStop, input)
}

func NewVMRestart(input VMLifecycleInput) (Plan, error) {
	return newVMLifecycle(ActionVMRestart, input)
}

func newVMLifecycle(action string, input VMLifecycleInput) (Plan, error) {
	if action != ActionVMStop && action != ActionVMRestart {
		return Plan{}, fmt.Errorf("unsupported VM lifecycle action %q", action)
	}
	if input.TTL == 0 {
		input.TTL = DefaultTTL
	}
	if input.TTL != DefaultTTL {
		return Plan{}, fmt.Errorf("M1 lifecycle Plan TTL must be exactly %s", DefaultTTL)
	}
	if input.Now.IsZero() {
		return Plan{}, fmt.Errorf("plan creation time is required")
	}
	for name, value := range map[string]string{
		"configDigest": input.ConfigDigest, "managedStateDigest": input.ManagedStateDigest, "observedStateDigest": input.ObservedStateDigest,
	} {
		if !digestPattern.MatchString(value) {
			return Plan{}, fmt.Errorf("%s is invalid", name)
		}
	}

	createdAt := input.Now.UTC()
	result := Plan{
		APIVersion: APIVersion, Kind: Kind, EnvironmentID: input.EnvironmentID, Action: action,
		Disposition: DispositionBlocked, CreatedAt: createdAt.Format(time.RFC3339Nano), ExpiresAt: createdAt.Add(input.TTL).Format(time.RFC3339Nano),
		RiskLevel: "R0", Basis: Basis{ConfigDigest: input.ConfigDigest, ManagedStateDigest: input.ManagedStateDigest, ObservedStateDigest: input.ObservedStateDigest},
		Target: Target{Kind: "VirtualMachine", Name: input.Node}, AffectedResources: []string{input.Node},
		Preconditions: []string{
			"MANAGED_ENVIRONMENT_VALID", "CONFIG_SAFE_COMPLETE", "VAGRANTFILE_DIGEST_MATCHED", "EXPECTED_MACHINE_IDENTITIES_BOUND",
			"INVENTORY_ROLE_EVIDENCE_BOUND", "DISRUPTION_EVIDENCE_SAFE", "PLAN_DIGESTS_UNCHANGED_AT_APPLY",
		},
		Blockers: []string{},
		RejectionConditions: []string{
			"PRIMARY_NODE_SINGLE_LIFECYCLE_UNSUPPORTED", "TARGET_NOT_MANAGED", "TARGET_IDENTITY_INCOMPLETE", "TARGET_STATE_NOT_RUNNING_HEALTHY",
			"INVENTORY_ROLE_EVIDENCE_UNAVAILABLE", "INVENTORY_TOPOLOGY_UNSUPPORTED", "DISRUPTION_PREFLIGHT_BLOCKED", "CONCURRENT_OPERATION",
		},
		IrreversibleActions: []string{}, DataImpact: []string{}, ExpectedDisruption: []string{}, ApprovalScope: "none",
		AcceptanceRefs: []string{"AC-M1-VM-STOP-001", "AC-M1-VM-STOP-002"}, Steps: []Step{},
	}
	if action == ActionVMRestart {
		result.AcceptanceRefs = []string{"AC-M1-VM-STOP-001", "AC-M1-VM-STOP-002", "AC-M1-VM-RESTART-001", "AC-M1-VM-RESTART-002"}
	}

	target, found := findMachine(input.Observed.Machines, input.Node)
	if !found {
		result.Blockers = append(result.Blockers, "TARGET_NOT_FOUND")
		return finalizeVMLifecyclePlan(result)
	}
	result.Blockers = append(result.Blockers, globalBlockers(input.Observed)...)
	result.Blockers = append(result.Blockers, targetBlockers(target, input.Observed)...)
	result.Blockers = append(result.Blockers, lifecycleTargetBlockers(action, target)...)

	if action == ActionVMStop && target.Health == "STOPPED" && len(result.Blockers) == 0 {
		result.Disposition = DispositionNoop
		result.AffectedResources = []string{}
		result.ExpectedDisruption = []string{}
		result.AcceptanceRefs = []string{"AC-M1-VM-STOP-001"}
		return finalizeVMLifecyclePlan(result)
	}
	if target.Health != "RUNNING_HEALTHY" && len(result.Blockers) == 0 {
		result.Blockers = append(result.Blockers, "TARGET_STATE_NOT_RUNNING_HEALTHY")
	}

	binding, topologyErr := topology.Bind(input.Inventory)
	if topologyErr != nil {
		result.Blockers = append(result.Blockers, lifecycleTopologyBlocker(topologyErr))
		return finalizeVMLifecyclePlan(result)
	}
	evidence, evidenceErr := NewMaintenanceEvidence(binding, input.Disruption)
	if evidenceErr != nil {
		result.Blockers = append(result.Blockers, lifecycleDisruptionBlockers(input.Disruption, evidenceErr)...)
		return finalizeVMLifecyclePlan(result)
	}
	result.Blockers = append(result.Blockers, lifecycleEvidenceBlockers(action, target, evidence)...)
	if len(result.Blockers) != 0 {
		return finalizeVMLifecyclePlan(result)
	}

	role, _ := evidence.Role(target.Name)
	result.Disposition = DispositionActionRequired
	result.RiskLevel = "R2"
	if role == topology.RoleService {
		result.RiskLevel = "R3"
	}
	result.ApprovalScope = action + ":" + target.Name
	result.Basis.InventoryDigest = evidence.Topology.InventoryDigest
	result.Basis.DisruptionDigest = evidence.Disruption.Digest
	result.Maintenance = &evidence
	result.ExpectedDisruption = lifecycleDisruption(action, target)
	result.DataImpact = lifecycleImpact(evidence.Disruption)
	if action == ActionVMStop {
		result.Steps = stopSteps(target)
	} else {
		result.Steps = restartSteps(target)
	}
	return finalizeVMLifecyclePlan(result)
}

func lifecycleTargetBlockers(action string, target vm.Machine) []string {
	blockers := []string{}
	if target.Name == "k8s-1" {
		blockers = append(blockers, "PRIMARY_NODE_SINGLE_LIFECYCLE_UNSUPPORTED")
	}
	if target.Health != "STOPPED" && target.Health != "RUNNING_HEALTHY" {
		blockers = append(blockers, "TARGET_STATE_NOT_RUNNING_HEALTHY")
	}
	if target.Health == "RUNNING_HEALTHY" && (target.VagrantState != "running" || target.LibvirtState != "running" || !target.Kubernetes.Present || !target.Kubernetes.Ready) {
		blockers = append(blockers, "TARGET_RUNTIME_STATE_INCOMPLETE")
	}
	if action == ActionVMRestart && target.Health == "STOPPED" {
		blockers = append(blockers, "TARGET_STATE_NOT_RUNNING_HEALTHY")
	}
	return blockers
}

func lifecycleTopologyBlocker(err error) string {
	if strings.Contains(err.Error(), "digest") {
		return "INVENTORY_ROLE_EVIDENCE_UNAVAILABLE"
	}
	return "INVENTORY_TOPOLOGY_UNSUPPORTED"
}

func lifecycleDisruptionBlockers(result disruption.Result, _ error) []string {
	blockers := []string{"DISRUPTION_PREFLIGHT_BLOCKED"}
	for _, finding := range result.Findings {
		if finding.Severity == "BLOCKER" {
			blockers = append(blockers, finding.Code)
		}
	}
	return blockers
}

func lifecycleEvidenceBlockers(action string, target vm.Machine, evidence MaintenanceEvidence) []string {
	blockers := []string{}
	role, found := evidence.Role(target.Name)
	if !found {
		return append(blockers, "INVENTORY_ROLE_EVIDENCE_UNAVAILABLE")
	}
	if role == topology.RolePrimary {
		blockers = append(blockers, "PRIMARY_NODE_SINGLE_LIFECYCLE_UNSUPPORTED")
	}
	if target.Role != role {
		blockers = append(blockers, "TARGET_ROLE_INVENTORY_MISMATCH")
	}
	node := evidence.Disruption.Snapshot.TargetNode
	if node.Name != target.Name || node.UID != target.Identity.KubernetesNodeUID || node.Unschedulable != target.Kubernetes.Unschedulable {
		blockers = append(blockers, "TARGET_KUBERNETES_IDENTITY_DRIFT")
	}
	if target.Kubernetes.BootID != node.BootID {
		blockers = append(blockers, "TARGET_BOOT_ID_DRIFT")
	}
	if action == ActionVMRestart && node.BootID == "" {
		blockers = append(blockers, "TARGET_BOOT_ID_UNAVAILABLE")
	}
	return blockers
}

func lifecycleDisruption(action string, target vm.Machine) []string {
	if action == ActionVMStop {
		return []string{"target is cordoned and drained, then remains unavailable and cordoned after graceful halt"}
	}
	if target.Kubernetes.Unschedulable {
		return []string{"target remains cordoned across controlled halt/start because it was cordoned before restart"}
	}
	return []string{"target is cordoned and drained during restart; it is uncordoned only after a new bootID and full health verification"}
}

func lifecycleImpact(safety disruption.Result) []string {
	impact := []string{
		fmt.Sprintf("target node UID %s is bound", safety.Snapshot.TargetNode.UID),
		fmt.Sprintf("%d target pod(s) were observed", len(safety.Snapshot.TargetPods)),
		fmt.Sprintf("%d target persistent volume relation(s) were observed", len(safety.Snapshot.PersistentVolumes)),
		fmt.Sprintf("%d matching PodDisruptionBudget(s) were observed", len(safety.Snapshot.PDBs)),
	}
	sort.Strings(impact)
	return impact
}

func stopSteps(target vm.Machine) []Step {
	refs := []string{"AC-M1-VM-STOP-002", "AC-M1-VM-STOP-003", "AC-M1-VM-STOP-004"}
	return []Step{
		{ID: "vm-stop-01-revalidate", Code: "REVALIDATE_MAINTENANCE_BASIS", Resource: target.Name, Postconditions: []string{"fresh inventory and Kubernetes disruption evidence match the immutable Plan"}, AcceptanceRefs: refs},
		{ID: "vm-stop-02-cordon", Code: "KUBECTL_CORDON", Resource: target.Name, Postconditions: []string{"target Kubernetes Node is cordoned"}, AcceptanceRefs: refs},
		{ID: "vm-stop-03-drain", Code: "KUBECTL_DRAIN_SAFE", Resource: target.Name, Postconditions: []string{"evictable workloads are drained without force or PDB bypass"}, AcceptanceRefs: refs},
		{ID: "vm-stop-04-halt", Code: "VAGRANT_HALT", Resource: target.Name, Postconditions: []string{"only the bound VM receives a graceful Vagrant halt"}, AcceptanceRefs: refs},
		{ID: "vm-stop-05-verify", Code: "VERIFY_VM_STOP_POSTCONDITIONS", Resource: target.Name, Postconditions: []string{"same UUID is shut off, SSH is unreachable, and Node remains cordoned"}, AcceptanceRefs: refs},
	}
}

func restartSteps(target vm.Machine) []Step {
	steps := append([]Step(nil), stopSteps(target)...)
	refs := []string{"AC-M1-VM-RESTART-001", "AC-M1-VM-RESTART-002"}
	steps = append(steps,
		Step{ID: "vm-restart-06-start", Code: "VAGRANT_UP_NO_PROVISION", Resource: target.Name, Postconditions: []string{"same stopped VM is started without provision or reload"}, AcceptanceRefs: refs},
		Step{ID: "vm-restart-07-verify", Code: "VERIFY_VM_RESTART_POSTCONDITIONS", Resource: target.Name, Postconditions: []string{"same Node UID/InternalIP has a new bootID and full health"}, AcceptanceRefs: refs},
	)
	if !target.Kubernetes.Unschedulable {
		steps = append(steps, Step{ID: "vm-restart-08-uncordon", Code: "KUBECTL_UNCORDON", Resource: target.Name, Postconditions: []string{"node returns to its pre-restart schedulable state only after full verification"}, AcceptanceRefs: refs})
	}
	return steps
}

func finalizeVMLifecyclePlan(result Plan) (Plan, error) {
	result.Blockers = uniqueSorted(result.Blockers)
	if result.Disposition != DispositionActionRequired && len(result.Blockers) > 0 {
		result.Disposition = DispositionBlocked
		result.RiskLevel, result.ApprovalScope, result.Steps, result.Maintenance = "R0", "none", []Step{}, nil
		result.Basis.InventoryDigest, result.Basis.DisruptionDigest = "", ""
	}
	if result.Disposition == DispositionBlocked && len(result.Blockers) == 0 {
		result.Blockers = []string{"PLAN_INTERNAL_BLOCKED"}
	}
	digest, err := result.ExpectedDigest()
	if err != nil {
		return Plan{}, err
	}
	result.PlanDigest = digest
	planID, err := result.ExpectedID()
	if err != nil {
		return Plan{}, err
	}
	result.PlanID = planID
	if err := Validate(result); err != nil {
		return Plan{}, err
	}
	return result, nil
}
