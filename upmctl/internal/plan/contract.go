package plan

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// ValidateActionContract verifies that a persisted Plan uses the exact closed
// semantic template implemented by this binary. A caller must never interpret
// an arbitrary schema-valid step code as an executable capability.
func ValidateActionContract(p Plan) error {
	if p.Disposition != DispositionActionRequired {
		return fmt.Errorf("action %q with disposition %q is not supported by the current action contract", p.Action, p.Disposition)
	}
	switch p.Action {
	case ActionVMStart:
		return validateVMStartContract(p)
	case ActionVMStop, ActionVMRestart:
		return validateVMLifecycleContract(p)
	case ActionClusterStart, ActionClusterStop, ActionClusterRestart:
		return validateClusterLifecycleContract(p)
	case ActionClusterDeploy, ActionClusterDestroy, ActionNodeAdd, ActionNodeRemove, ActionNodeAddRecovery, ActionNodeRemoveRecovery:
		return validateEnvironmentMutationContract(p)
	default:
		return fmt.Errorf("action %q with disposition %q is not supported by the current action contract", p.Action, p.Disposition)
	}
}

// ValidateReadableActionContract limits persisted Plan inspection to the
// contracts this binary can identify unambiguously. Current contracts remain
// executable only through ValidateActionContract. The sole read-only
// compatibility exception is the exact four-step node.add contract published
// before the Guest Baseline boundary was introduced.
func ValidateReadableActionContract(p Plan) error {
	if err := Validate(p); err != nil {
		return err
	}
	if err := ValidateActionContract(p); err == nil {
		return nil
	}
	if IsHistoricalNodeAddContract(p) {
		return nil
	}
	return fmt.Errorf("Plan does not match a current or supported historical action contract")
}

// IsHistoricalNodeAddContract reports whether p is the one historical Plan
// shape retained for audit compatibility. It is deliberately exact: accepting
// an arbitrary digest-valid workflow here would turn plan get into an
// unbounded compatibility surface.
func IsHistoricalNodeAddContract(p Plan) bool {
	if err := Validate(p); err != nil {
		return false
	}
	if p.Action != ActionNodeAdd || p.Disposition != DispositionActionRequired ||
		p.Target.Kind != "Node" || !workerPattern.MatchString(p.Target.Name) ||
		p.RiskLevel != "R2" || p.ApprovalScope != ActionNodeAdd+":"+p.Target.Name ||
		!digestPattern.MatchString(p.Basis.InventoryDigest) || p.Basis.DisruptionDigest != "" ||
		p.Maintenance != nil || p.RecoveryOfOperationID != "" {
		return false
	}
	wantAcceptance := []string{"AC-M1-ENV-001", "AC-M1-ENV-002", "AC-M1-ENV-003"}
	wantSteps := make([]Step, 0, 4)
	for index, code := range []string{"VAGRANT_UP_NO_PROVISION", "KUBESPRAY_FACTS", "KUBESPRAY_SCALE", "VERIFY_NODE_ADD"} {
		wantSteps = append(wantSteps, Step{
			ID:             fmt.Sprintf("%s-%02d", ActionNodeAdd, index+1),
			Code:           code,
			Resource:       p.Target.Name,
			Postconditions: []string{"fixed executor boundary completed and fresh postcondition was observed"},
			AcceptanceRefs: append([]string(nil), wantAcceptance...),
		})
	}
	return reflect.DeepEqual(p.AffectedResources, []string{p.Target.Name}) &&
		reflect.DeepEqual(p.Preconditions, []string{"MANAGED_ENVIRONMENT_VALID", "CONFIG_SAFE_COMPLETE", "FIXED_LIBVIRT_TOPOLOGY", "NO_CONCURRENT_OPERATION", "PLAN_DIGESTS_UNCHANGED_AT_APPLY"}) &&
		reflect.DeepEqual(p.Blockers, []string{}) &&
		reflect.DeepEqual(p.RejectionConditions, []string{"CONFIG_DRIFT", "MANAGED_STATE_DRIFT", "OBSERVED_STATE_DRIFT", "TOPOLOGY_DRIFT", "UNSAFE_WORKLOAD_OR_STORAGE_STATE", "CONCURRENT_OPERATION"}) &&
		reflect.DeepEqual(p.IrreversibleActions, []string{}) &&
		reflect.DeepEqual(p.DataImpact, []string{"managed Vagrant/Kubespray topology changes for one tail Worker"}) &&
		reflect.DeepEqual(p.ExpectedDisruption, []string{"managed environment topology changes"}) &&
		reflect.DeepEqual(p.AcceptanceRefs, wantAcceptance) &&
		reflect.DeepEqual(p.Steps, wantSteps)
}

// validateEnvironmentMutationContract is the closed M1 contract for cluster
// provisioning/destruction and tail-worker scaling.  It intentionally keeps
// the command sequence in the Plan model; the executor may only consume this
// exact sequence and cannot accept caller supplied argv.
func validateEnvironmentMutationContract(p Plan) error {
	if p.Disposition != DispositionActionRequired || !digestPattern.MatchString(p.Basis.InventoryDigest) {
		return fmt.Errorf("environment mutation Plan has no closed target or evidence contract")
	}
	if (p.Action == ActionClusterDeploy || p.Action == ActionClusterDestroy) && (p.Target.Kind != "Cluster" || p.Target.Name != "cluster" || p.RiskLevel != "R3" || p.ApprovalScope != p.Action+":cluster") {
		return fmt.Errorf("cluster mutation target contract is invalid")
	}
	if p.Action == ActionNodeAdd && (p.Target.Kind != "Node" || !workerPattern.MatchString(p.Target.Name) || p.RiskLevel != "R3" || p.ApprovalScope != p.Action+":"+p.Target.Name) {
		return fmt.Errorf("node add target contract is invalid")
	}
	if (p.Action == ActionNodeRemove || p.Action == ActionNodeAddRecovery || p.Action == ActionNodeRemoveRecovery) && (p.Target.Kind != "Node" || !workerPattern.MatchString(p.Target.Name) || p.RiskLevel != "R2" || p.ApprovalScope != p.Action+":"+p.Target.Name) {
		return fmt.Errorf("node mutation target contract is invalid")
	}
	if (p.Action == ActionNodeAddRecovery || p.Action == ActionNodeRemoveRecovery) && !operationIDPattern.MatchString(p.RecoveryOfOperationID) {
		return fmt.Errorf("node recovery must bind the interrupted Operation")
	}
	if len(p.Steps) == 0 || len(p.Steps) > 8 || p.Steps[0].Resource == "" {
		return fmt.Errorf("environment mutation Plan has invalid steps")
	}
	wantCodes := map[string][][]string{
		ActionClusterDeploy:      {{"VAGRANT_UP_PROVISION", "VERIFY_CLUSTER"}},
		ActionClusterDestroy:     {{"VAGRANT_DESTROY_CLUSTER", "VERIFY_CLUSTER_ABSENT"}},
		ActionNodeAdd:            {{"VAGRANT_UP_NO_PROVISION", "VAGRANT_GUEST_BASELINE", "KUBESPRAY_FACTS", "KUBESPRAY_SCALE", "VERIFY_NODE_ADD"}},
		ActionNodeRemove:         {{"KUBECTL_DRAIN_NODE", "KUBESPRAY_REMOVE_NODE", "VAGRANT_DESTROY_NODE", "VERIFY_NODE_REMOVE"}},
		ActionNodeAddRecovery:    {{"VAGRANT_DESTROY_NODE_RECOVERY", "VERIFY_NODE_ADD_RECOVERY"}},
		ActionNodeRemoveRecovery: {{"RECONCILE_NODE_REMOVE_TOPOLOGY", "VERIFY_NODE_REMOVE_RECOVERY"}},
	}
	if p.Action == ActionNodeAddRecovery {
		wantCodes[p.Action] = nil
		if len(p.Steps) == 2 {
			wantCodes[p.Action] = [][]string{{"VAGRANT_DESTROY_NODE_RECOVERY", "VERIFY_NODE_ADD_RECOVERY"}}
		} else if len(p.Steps) == 3 {
			wantCodes[p.Action] = [][]string{{"KUBESPRAY_REMOVE_NODE", "VAGRANT_DESTROY_NODE_RECOVERY", "VERIFY_NODE_ADD_RECOVERY"}}
		}
	}
	variants, ok := wantCodes[p.Action]
	if !ok {
		return fmt.Errorf("environment mutation Plan step count is invalid")
	}
	var want []string
	for _, candidate := range variants {
		if len(candidate) == len(p.Steps) {
			want = candidate
			break
		}
	}
	if len(want) == 0 {
		return fmt.Errorf("environment mutation Plan step count is invalid")
	}
	for index, code := range want {
		step := p.Steps[index]
		if step.ID != fmt.Sprintf("%s-%02d", p.Action, index+1) || step.Code != code || len(step.Postconditions) == 0 || len(step.AcceptanceRefs) == 0 {
			return fmt.Errorf("environment mutation Plan step %d is invalid", index+1)
		}
		if p.Action == ActionClusterDeploy || p.Action == ActionClusterDestroy {
			if step.Resource != "cluster" {
				return fmt.Errorf("cluster mutation step resource is invalid")
			}
		} else if step.Resource != p.Target.Name {
			return fmt.Errorf("node mutation step resource does not match target")
		}
	}
	needsDisruption := p.Action == ActionNodeAddRecovery && len(want) > 0 && want[0] == "KUBESPRAY_REMOVE_NODE"
	if needsDisruption {
		if p.Maintenance == nil || !digestPattern.MatchString(p.Basis.DisruptionDigest) || p.Basis.DisruptionDigest != p.Maintenance.Disruption.Digest || p.Basis.InventoryDigest != p.Maintenance.Topology.InventoryDigest {
			return fmt.Errorf("recover-add remove-node evidence contract is invalid")
		}
	} else if p.Maintenance != nil || p.Basis.DisruptionDigest != "" {
		return fmt.Errorf("environment mutation carries unexpected disruption evidence")
	}
	return nil
}

func validateClusterLifecycleContract(p Plan) error {
	if p.Target.Kind != "Cluster" || p.Target.Name != "cluster" || p.RiskLevel != "R3" || p.ApprovalScope != p.Action+":cluster" || !digestPattern.MatchString(p.Basis.InventoryDigest) || p.Basis.DisruptionDigest != "" || p.Maintenance != nil || len(p.Steps) < 4 {
		return fmt.Errorf("cluster lifecycle Plan has no closed target or evidence contract")
	}
	if p.Steps[0].Code != "REVALIDATE_CLUSTER_BASIS" || p.Steps[0].Resource != "cluster" {
		return fmt.Errorf("cluster lifecycle Plan does not begin with basis revalidation")
	}
	resources := make([]string, 0, len(p.Steps)-1)
	for index, step := range p.Steps[1:] {
		if step.Resource == "cluster" || !isCanonicalClusterNode(step.Resource) || step.ID != fmt.Sprintf("cluster-%02d-%s", index+2, step.Code) {
			return fmt.Errorf("cluster lifecycle Plan has an invalid fixed step identity")
		}
		resources = append(resources, step.Resource)
	}
	if !reflect.DeepEqual(p.AffectedResources, resources) {
		return fmt.Errorf("cluster lifecycle Plan affected resources do not match steps")
	}
	if err := validateClusterStepSequence(p.Action, p.Steps[1:]); err != nil {
		return err
	}
	return nil
}

func validateClusterStepSequence(action string, steps []Step) error {
	if len(steps) < 3 || len(steps) > 16 {
		return fmt.Errorf("cluster lifecycle Plan has an invalid node count")
	}
	nodes := make([]int, len(steps))
	for index, step := range steps {
		value, _ := strconv.Atoi(strings.TrimPrefix(step.Resource, "k8s-"))
		nodes[index] = value
	}
	validatePhase := func(offset int, values []int, code string, descending bool) error {
		for index, node := range values {
			step := steps[offset+index]
			if step.Code != code || node != expectedClusterNode(index, len(values), descending) {
				return fmt.Errorf("cluster lifecycle Plan does not match the fixed %s sequence", action)
			}
		}
		return nil
	}
	switch action {
	case ActionClusterStart:
		return validatePhase(0, nodes, "VAGRANT_UP_NO_PROVISION", false)
	case ActionClusterStop:
		return validatePhase(0, nodes, "VAGRANT_HALT", true)
	case ActionClusterRestart:
		if len(nodes)%2 != 0 {
			return fmt.Errorf("cluster restart Plan has an invalid phase boundary")
		}
		half := len(nodes) / 2
		if err := validatePhase(0, nodes[:half], "VAGRANT_HALT", true); err != nil {
			return err
		}
		return validatePhase(half, nodes[half:], "VAGRANT_UP_NO_PROVISION", false)
	default:
		return fmt.Errorf("cluster lifecycle Plan action is invalid")
	}
}

func isCanonicalClusterNode(name string) bool {
	if !strings.HasPrefix(name, "k8s-") {
		return false
	}
	value, err := strconv.Atoi(strings.TrimPrefix(name, "k8s-"))
	return err == nil && value >= 1 && value <= 8 && name == fmt.Sprintf("k8s-%d", value)
}

func expectedClusterNode(index, count int, descending bool) int {
	if descending {
		return count - index
	}
	return index + 1
}

func validateVMStartContract(p Plan) error {
	index := 0
	for _, candidate := range []struct {
		name  string
		index int
	}{{"k8s-1", 1}, {"k8s-2", 2}, {"k8s-3", 3}, {"k8s-4", 4}, {"k8s-5", 5}, {"k8s-6", 6}, {"k8s-7", 7}, {"k8s-8", 8}} {
		if p.Target.Name == candidate.name {
			index = candidate.index
			break
		}
	}
	if index == 0 || p.Target.Kind != "VirtualMachine" {
		return fmt.Errorf("VM start target is not supported")
	}
	wantRisk := riskForStart(p.Target.Name)
	wantApproval := "vm.start:" + p.Target.Name
	wantAffected := []string{p.Target.Name}
	wantPreconditions := []string{
		"MANAGED_ENVIRONMENT_VALID", "CONFIG_SAFE_COMPLETE", "VAGRANTFILE_DIGEST_MATCHED",
		"EXPECTED_MACHINE_IDENTITIES_BOUND", "NO_ORPHANED_RESOURCES", "NO_INCONSISTENT_IDENTITIES",
		"PLAN_DIGESTS_UNCHANGED_AT_APPLY",
	}
	wantRejections := []string{
		"TARGET_NOT_EXPECTED", "TARGET_NOT_MANAGED", "TARGET_IDENTITY_INCOMPLETE",
		"TARGET_STATE_NOT_STOPPED", "TARGET_RUNNING_DEGRADED", "CONCURRENT_OPERATION",
	}
	wantDisruption := []string{"target node remains unavailable until future readiness checks complete"}
	wantAcceptance := []string{"AC-PLAN-002", "AC-PLAN-005", "AC-PLAN-006", "AC-PLAN-007"}
	wantSteps := startSteps(vm.Machine{Name: p.Target.Name, Index: index})

	if p.RiskLevel != wantRisk || p.ApprovalScope != wantApproval ||
		!reflect.DeepEqual(p.AffectedResources, wantAffected) ||
		!reflect.DeepEqual(p.Preconditions, wantPreconditions) ||
		!reflect.DeepEqual(p.RejectionConditions, wantRejections) ||
		!reflect.DeepEqual(p.IrreversibleActions, []string{}) ||
		!reflect.DeepEqual(p.DataImpact, []string{}) ||
		!reflect.DeepEqual(p.ExpectedDisruption, wantDisruption) ||
		!reflect.DeepEqual(p.AcceptanceRefs, wantAcceptance) ||
		!reflect.DeepEqual(p.Blockers, []string{}) ||
		!reflect.DeepEqual(p.Steps, wantSteps) {
		return fmt.Errorf("Plan does not match the current closed vm.start action template")
	}
	return nil
}

func validateVMLifecycleContract(p Plan) error {
	if p.Target.Kind != "VirtualMachine" || p.Maintenance == nil {
		return fmt.Errorf("M1 VM lifecycle Plan has no closed target or evidence contract")
	}
	if err := p.Maintenance.Validate(p.Action); err != nil {
		return fmt.Errorf("M1 VM lifecycle maintenance evidence is invalid: %w", err)
	}
	role, found := p.Maintenance.Role(p.Target.Name)
	if !found || p.Target.Name == "k8s-1" || role == topologyRolePrimary {
		return fmt.Errorf("M1 VM lifecycle target is not supported")
	}
	wantRisk := "R2"
	if role == topologyRoleService {
		wantRisk = "R3"
	}
	if role != topologyRoleWorker && role != topologyRoleService {
		return fmt.Errorf("M1 VM lifecycle target role is not supported")
	}
	wantPreconditions := []string{
		"MANAGED_ENVIRONMENT_VALID", "CONFIG_SAFE_COMPLETE", "VAGRANTFILE_DIGEST_MATCHED", "EXPECTED_MACHINE_IDENTITIES_BOUND",
		"INVENTORY_ROLE_EVIDENCE_BOUND", "DISRUPTION_EVIDENCE_SAFE", "PLAN_DIGESTS_UNCHANGED_AT_APPLY",
	}
	wantRejections := []string{
		"PRIMARY_NODE_SINGLE_LIFECYCLE_UNSUPPORTED", "TARGET_NOT_MANAGED", "TARGET_IDENTITY_INCOMPLETE", "TARGET_STATE_NOT_RUNNING_HEALTHY",
		"INVENTORY_ROLE_EVIDENCE_UNAVAILABLE", "INVENTORY_TOPOLOGY_UNSUPPORTED", "DISRUPTION_PREFLIGHT_BLOCKED", "CONCURRENT_OPERATION",
	}
	wantAcceptance := []string{"AC-M1-VM-STOP-001", "AC-M1-VM-STOP-002"}
	wantSteps := stopSteps(vm.Machine{Name: p.Target.Name, Kubernetes: vm.Kubernetes{Unschedulable: p.Maintenance.Disruption.Snapshot.TargetNode.Unschedulable}})
	if p.Action == ActionVMRestart {
		wantAcceptance = []string{"AC-M1-VM-STOP-001", "AC-M1-VM-STOP-002", "AC-M1-VM-RESTART-001", "AC-M1-VM-RESTART-002"}
		wantSteps = restartSteps(vm.Machine{Name: p.Target.Name, Kubernetes: vm.Kubernetes{Unschedulable: p.Maintenance.Disruption.Snapshot.TargetNode.Unschedulable}})
	}
	if p.RiskLevel != wantRisk || p.ApprovalScope != p.Action+":"+p.Target.Name ||
		p.Basis.InventoryDigest != p.Maintenance.Topology.InventoryDigest || p.Basis.DisruptionDigest != p.Maintenance.Disruption.Digest ||
		!reflect.DeepEqual(p.AffectedResources, []string{p.Target.Name}) ||
		!reflect.DeepEqual(p.Preconditions, wantPreconditions) ||
		!reflect.DeepEqual(p.RejectionConditions, wantRejections) ||
		!reflect.DeepEqual(p.IrreversibleActions, []string{}) ||
		!reflect.DeepEqual(p.DataImpact, lifecycleImpact(p.Maintenance.Disruption)) ||
		!reflect.DeepEqual(p.ExpectedDisruption, lifecycleDisruption(p.Action, vm.Machine{Kubernetes: vm.Kubernetes{Unschedulable: p.Maintenance.Disruption.Snapshot.TargetNode.Unschedulable}})) ||
		!reflect.DeepEqual(p.AcceptanceRefs, wantAcceptance) ||
		!reflect.DeepEqual(p.Blockers, []string{}) ||
		!reflect.DeepEqual(p.Steps, wantSteps) {
		return fmt.Errorf("Plan does not match the current closed %s action template", p.Action)
	}
	return nil
}
