package app

import (
	"context"
	"errors"
	"reflect"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// lifecycleAdmission is a closed, fresh read-only proof. It deliberately
// contains neither a mutation request nor a runner; callers must still create
// their durable intent and Claim before any executor can run.
type lifecycleAdmission struct {
	Topology     upmtopology.Binding
	Disruption   upmdisruption.Result
	Kubeconfig   string
	Target       vm.Machine
	WasScheduled bool
}

// verifyLifecycleAdmission independently recreates the M1 lifecycle evidence
// immediately before approval or Apply. Phase 3a supports only an initially
// schedulable ordinary Worker: k8s-2 needs its separate R3 storage/platform
// contract, and an already cordoned target needs a distinct durable receipt
// protocol rather than a fabricated cordon step.
func (s *Service) verifyLifecycleAdmission(ctx context.Context, deployment upmcontext.Deployment, config upmconfig.Config, candidate upmplan.Plan, observed vm.List) (lifecycleAdmission, *Error) {
	proof := lifecycleAdmission{}
	if candidate.Action != upmplan.ActionVMStop && candidate.Action != upmplan.ActionVMRestart {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_PLAN_INVALID", "Lifecycle admission requires a vm.stop or vm.restart Plan", "generate a supported lifecycle Plan", 3)
	}
	if candidate.Maintenance == nil || candidate.Disposition != upmplan.DispositionActionRequired {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_PLAN_INVALID", "Lifecycle admission requires an actionable Plan with immutable maintenance evidence", "generate a fresh lifecycle Plan after restoring complete evidence", 3)
	}
	if err := candidate.Maintenance.Validate(candidate.Action); err != nil {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_PLAN_INVALID", err.Error(), "inspect the immutable Plan and generate a new lifecycle Plan", 3)
	}
	if !observedStateSafe(observed) {
		return proof, lifecycleAdmissionError("UPMCTL_OBSERVED_STATE_UNSAFE", "Fresh VM observation is incomplete or has an unsafe identity finding", "restore Vagrant, libvirt and Kubernetes observation before retrying", 3)
	}
	target, found := findMachine(observed, candidate.Target.Name)
	if !found || !target.Expected || !target.Managed || target.Health != "RUNNING_HEALTHY" || target.VagrantState != "running" || target.LibvirtState != "running" || !target.Kubernetes.Present || !target.Kubernetes.Ready || target.Identity.LibvirtUUID == "" || target.Identity.KubernetesNode != candidate.Target.Name || target.Identity.KubernetesNodeUID == "" || target.Network.InternalIP == "" || target.Kubernetes.UID != target.Identity.KubernetesNodeUID || target.Kubernetes.InternalIP != target.Network.InternalIP {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_TARGET_NOT_ELIGIBLE", "Fresh target VM and Kubernetes identity are not a complete running healthy managed instance", "restore the bound target identity and generate a fresh lifecycle Plan", 3)
	}
	proof.Target = target
	proof.WasScheduled = !target.Kubernetes.Unschedulable
	if target.Kubernetes.BootID == "" {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE", "Lifecycle stop and restart require a fresh Kubernetes Node boot ID", "restore Node status observation and generate a fresh lifecycle Plan", 3)
	}
	if target.Kubernetes.Unschedulable {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED", "Phase 3a does not execute an already cordoned Worker", "keep the existing cordon state and use the future action-specific recovery workflow", 3)
	}

	inventoryResult, err := upminventory.Load(deployment.Workspace, lifecycleExpectedNodeNames(config))
	if err != nil {
		return proof, lifecycleInventoryError(err)
	}
	binding, err := upmtopology.Bind(inventoryResult)
	if err != nil {
		return proof, lifecycleAdmissionError("UPMCTL_INVENTORY_TOPOLOGY_DRIFT", err.Error(), "restore the generated Kubespray inventory and create a new lifecycle Plan", 3)
	}
	proof.Topology = binding
	role, found := binding.Role(target.Name)
	if !found || role != upmtopology.RoleWorker || target.Role != upmtopology.RoleWorker || candidate.RiskLevel != "R2" {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_CAPABILITY_UNAVAILABLE", "Phase 3a executes only ordinary R2 Workers k8s-3 through k8s-8", "use planning-only output for k8s-1, k8s-2, or unsupported topology roles", 3)
	}
	if !phase3aOrdinaryWorkerName(target.Name) {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_CAPABILITY_UNAVAILABLE", "Phase 3a target is outside the ordinary Worker range", "use planning-only output for this target", 3)
	}
	if !reflect.DeepEqual(binding, candidate.Maintenance.Topology) || binding.InventoryDigest != candidate.Basis.InventoryDigest {
		return proof, lifecycleAdmissionError("UPMCTL_INVENTORY_DRIFT", "Fresh Kubespray role binding does not match the immutable Plan", "do not execute; inspect topology changes and create a new lifecycle Plan", 3)
	}
	if s.disruptionChecker == nil || s.kubectlExecutable == "" {
		return proof, lifecycleAdmissionError("UPMCTL_DISRUPTION_PREFLIGHT_UNAVAILABLE", "Lifecycle admission requires a canonical kubectl executable", "install or restore the approved kubectl executable before retrying", 4)
	}
	kubeconfig, err := canonicalRegularFile(deployment.Kubeconfig)
	if err != nil {
		return proof, lifecycleAdmissionError("UPMCTL_KUBECONFIG_INVALID", err.Error(), "restore the digest-bound regular kubeconfig before retrying", 3)
	}
	proof.Kubeconfig = kubeconfig
	safety, err := s.disruptionChecker.Check(ctx, upmdisruption.Request{
		KubectlExecutable: s.kubectlExecutable, Kubeconfig: kubeconfig, Node: target.Name, Timeout: 30 * time.Second,
	})
	proof.Disruption = safety
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return proof, lifecycleAdmissionError("UPMCTL_INTERRUPTED", err.Error(), "rerun the lifecycle preflight with a longer outer timeout", 6)
		}
		return proof, lifecycleAdmissionError("UPMCTL_DISRUPTION_PREFLIGHT_FAILED", err.Error(), "restore complete Kubernetes read-only observation before retrying", 4)
	}
	fresh, err := upmplan.NewMaintenanceEvidence(binding, safety)
	if err != nil {
		return proof, lifecycleAdmissionError("UPMCTL_DISRUPTION_PREFLIGHT_BLOCKED", err.Error(), "resolve the reported workload, storage, PDB, or capacity blocker before creating a new Plan", 3)
	}
	if fresh.Disruption.Digest != candidate.Basis.DisruptionDigest || !reflect.DeepEqual(fresh, *candidate.Maintenance) {
		return proof, lifecycleAdmissionError("UPMCTL_DISRUPTION_DRIFT", "Fresh Kubernetes disruption evidence does not match the immutable Plan", "do not execute; inspect the workload change and create a new lifecycle Plan", 3)
	}
	node := fresh.Disruption.Snapshot.TargetNode
	if node.BootID == "" {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE", "Lifecycle stop and restart require a fresh Kubernetes Node boot ID", "restore Node status observation and generate a fresh lifecycle Plan", 3)
	}
	if node.Name != target.Name || node.UID != target.Identity.KubernetesNodeUID || !node.Ready || node.Unschedulable != target.Kubernetes.Unschedulable || node.BootID != target.Kubernetes.BootID {
		return proof, lifecycleAdmissionError("UPMCTL_LIFECYCLE_TARGET_IDENTITY_DRIFT", "Fresh Kubernetes maintenance evidence does not match the observed VM/Node identity", "do not execute; investigate the replaced or changed target and create a new Plan", 3)
	}
	return proof, nil
}

// phase3aOrdinaryWorkerName is intentionally an allow-list rather than a
// lexical range.  It prevents names such as k8s-30 from being mistaken for an
// M1 target between k8s-3 and k8s-8.
func phase3aOrdinaryWorkerName(name string) bool {
	switch name {
	case "k8s-3", "k8s-4", "k8s-5", "k8s-6", "k8s-7", "k8s-8":
		return true
	default:
		return false
	}
}

func lifecycleAdmissionError(code, message, remediation string, exitCode int) *Error {
	return &Error{Code: code, Message: message, Remediation: remediation, ExitCode: exitCode}
}

// lifecycleAdmissionSummary is intentionally narrow and safe for future
// Preflight JSON. It never carries a kubeconfig, raw kubectl output, Pod
// bodies, or executor arguments.
func lifecycleAdmissionSummary(value lifecycleAdmission) map[string]any {
	return map[string]any{
		"inventoryDigest":  value.Topology.InventoryDigest,
		"disruptionDigest": value.Disruption.Digest,
		"targetNodeUID":    value.Disruption.Snapshot.TargetNode.UID,
		"targetBootId":     value.Disruption.Snapshot.TargetNode.BootID,
		"wasScheduled":     value.WasScheduled,
	}
}

// lifecyclePreflightState converts a read-only lifecycle admission attempt
// into the small safe projection rendered by PreflightResult. It preserves
// successfully collected digests while deliberately excluding raw kubectl
// output, kubeconfig paths, and the low-level error text.
func lifecyclePreflightState(value lifecycleAdmission, failure *Error) *readiness.MaintenanceCurrentState {
	state := &readiness.MaintenanceCurrentState{
		InventoryStatus:            readiness.StateUnavailable,
		DisruptionStatus:           readiness.StateUnavailable,
		TargetIdentitySafe:         value.Target.Name != "",
		TargetInitiallySchedulable: value.WasScheduled,
	}
	if value.Topology.InventoryDigest != "" {
		state.InventoryDigest = value.Topology.InventoryDigest
		state.InventoryStatus = readiness.StateValid
	}
	if value.Disruption.Digest != "" {
		state.DisruptionDigest = value.Disruption.Digest
		state.DisruptionStatus = readiness.StateValid
		state.DisruptionSafe = value.Disruption.Safe
	}
	if failure == nil {
		return state
	}
	state.FailureCode = failure.Code
	switch failure.Code {
	case "UPMCTL_INVENTORY_TOPOLOGY_DRIFT", "UPMCTL_INVENTORY_INVALID", "UPMCTL_INVENTORY_UNSAFE":
		state.InventoryStatus = readiness.StateInvalid
	case "UPMCTL_INVENTORY_NOT_FOUND", "UPMCTL_INVENTORY_EVIDENCE_FAILED":
		state.InventoryStatus = readiness.StateUnavailable
	case "UPMCTL_DISRUPTION_PREFLIGHT_FAILED", "UPMCTL_DISRUPTION_PREFLIGHT_UNAVAILABLE", "UPMCTL_KUBECONFIG_INVALID":
		state.DisruptionStatus = readiness.StateUnavailable
	case "UPMCTL_DISRUPTION_PREFLIGHT_BLOCKED":
		state.DisruptionSafe = false
	case "UPMCTL_LIFECYCLE_TARGET_IDENTITY_DRIFT", "UPMCTL_LIFECYCLE_TARGET_NOT_ELIGIBLE", "UPMCTL_OBSERVED_STATE_UNSAFE", "UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE":
		state.TargetIdentitySafe = false
	case "UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED":
		state.TargetIdentitySafe = true
		state.TargetInitiallySchedulable = false
	}
	return state
}
