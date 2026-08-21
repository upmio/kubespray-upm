package operation

import (
	"fmt"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// ValidateLifecycleBaseline compares a fresh complete VM observation with the
// immutable baseline carried by a Phase 3a lifecycle Operation. The target is
// intentionally allowed to change only through lifecycle-dynamic observations
// (power, readiness, boot ID, schedulability, and health); every unrelated VM
// remains bound by its complete canonical machine digest.
//
// This function does not decide whether a particular lifecycle step has
// reached its postcondition. Call LifecycleStepPostcondition for that smaller,
// step-specific proof after recording a fresh post-command observation.
func ValidateLifecycleBaseline(intent Operation, observed vm.List) error {
	if !lifecycleWorkflow(intent) {
		return fmt.Errorf("operation is not a lifecycle workflow")
	}
	if err := ValidateIntegrity(intent); err != nil {
		return fmt.Errorf("validate lifecycle operation: %w", err)
	}
	bound := intent.Baseline
	normalized, err := normalizeLifecycleSSHObservation(observed, bound, intent.Target.Name)
	if err != nil {
		return fmt.Errorf("normalize lifecycle SSH observation: %w", err)
	}
	fresh, err := NewBaselineSnapshot(normalized, intent.Target.Name)
	if err != nil {
		return fmt.Errorf("build fresh lifecycle baseline: %w", err)
	}
	if !fresh.SourcesComplete {
		return fmt.Errorf("fresh lifecycle baseline sources are incomplete")
	}
	if fresh.SourcesDigest != bound.SourcesDigest || fresh.EnvironmentFindingsDigest != bound.EnvironmentFindingsDigest || len(fresh.VMs) != len(bound.VMs) {
		return fmt.Errorf("environment sources, findings, or managed VM set changed from the lifecycle baseline")
	}
	for index := range bound.VMs {
		before, after := bound.VMs[index], fresh.VMs[index]
		if before.Name != after.Name {
			return fmt.Errorf("managed VM membership changed from the lifecycle baseline")
		}
		if before.Name == intent.Target.Name {
			if before.VMLifecycleStaticDigest != after.VMLifecycleStaticDigest {
				return fmt.Errorf("target lifecycle identity, network, resources, disks, or metadata changed outside the allowed lifecycle delta")
			}
			continue
		}
		if before.MachineDigest != after.MachineDigest {
			return fmt.Errorf("an unrelated managed VM changed from the lifecycle baseline")
		}
	}
	return nil
}

// normalizeLifecycleSSHObservation restores the immutable SSH endpoint into a
// stopped target observation when Vagrant cannot report it. vagrant
// ssh-config is expected to fail for a powered-off machine, so an empty
// endpoint is a legal dynamic observation. A partial endpoint, or an
// observed non-empty endpoint that differs from the baseline, is never
// normalized and remains a lifecycle identity drift.
func normalizeLifecycleSSHObservation(observed vm.List, bound BaselineSnapshot, target string) (vm.List, error) {
	result := observed
	result.Machines = append([]vm.Machine(nil), observed.Machines...)

	var baseline *BaselineVM
	for index := range bound.VMs {
		if bound.VMs[index].Name == target {
			baseline = &bound.VMs[index]
			break
		}
	}
	if baseline == nil {
		return result, nil
	}

	baselineConfigured := baseline.SSHHost != "" && baseline.SSHPort > 0
	baselineEmpty := baseline.SSHHost == "" && baseline.SSHPort == 0
	if !baselineConfigured && !baselineEmpty {
		return vm.List{}, fmt.Errorf("lifecycle baseline SSH endpoint is incomplete for %q", target)
	}

	for index := range result.Machines {
		machine := &result.Machines[index]
		if machine.Name != target {
			continue
		}
		observedConfigured := machine.Network.SSHHost != "" && machine.Network.SSHPort > 0
		observedEmpty := machine.Network.SSHHost == "" && machine.Network.SSHPort == 0
		if !observedConfigured && !observedEmpty {
			return vm.List{}, fmt.Errorf("observed lifecycle SSH endpoint is incomplete for %q", target)
		}
		if observedEmpty {
			if baselineConfigured {
				machine.Network.SSHHost = baseline.SSHHost
				machine.Network.SSHPort = baseline.SSHPort
			}
			continue
		}
		if baselineEmpty || machine.Network.SSHHost != baseline.SSHHost || machine.Network.SSHPort != baseline.SSHPort {
			return vm.List{}, fmt.Errorf("observed lifecycle SSH endpoint changed from the baseline for %q", target)
		}
	}
	return result, nil
}

// LifecycleStepPostcondition is the operation-layer proof required before a
// lifecycle STEP_COMPLETED receipt may be persisted. It deliberately consumes
// only the safe, bounded ObservationRecorded projection; the application owns
// the corresponding read-only observers and must still bind the observation's
// digest to the STEP_COMPLETED payload.
func LifecycleStepPostcondition(intent Operation, step WorkflowStep, observation ObservationRecorded) bool {
	if !lifecycleWorkflow(intent) || observation.Phase != "POST_EXECUTION" || !observation.ObservationComplete || !lifecycleTargetIdentityMatches(intent, observation.Target) {
		return false
	}
	switch step.StepCode {
	case StepCodeNodeCordon:
		return runningHealthyReady(observation.Target) && boolIs(observation.Target.NodeUnschedulable, true)
	case StepCodeNodeDrain:
		return runningHealthyReady(observation.Target) && boolIs(observation.Target.NodeUnschedulable, true) &&
			boolIs(observation.Target.WorkloadsDrained, true) && validDigestPointer(observation.Target.DrainEvidenceDigest)
	case StepCodeVMStopGraceful:
		return observation.Target.Health == "STOPPED" && observation.Target.VagrantState == "poweroff" &&
			observation.Target.LibvirtState == "shut off" && observation.Target.SSHState == "unavailable" &&
			boolIs(observation.Target.NodeUnschedulable, true)
	case StepCodeVMStartNoProvision:
		return intent.Action == ActionVMRestart && runningHealthyReady(observation.Target) &&
			boolIs(observation.Target.NodeUnschedulable, true) && restartHealthAndBootTransition(intent, observation.Target)
	case StepCodeNodeUncordon:
		return intent.Action == ActionVMRestart && runningHealthyReady(observation.Target) &&
			boolIs(observation.Target.NodeUnschedulable, false) && restartHealthAndBootTransition(intent, observation.Target)
	default:
		return false
	}
}

// ClusterStepPostcondition is the per-node proof for the fixed R3 cluster
// workflow.  The cluster executor records one bounded observation for the
// node whose Vagrant command just completed; full-cluster verification is
// performed by the application before the final step is marked complete.
// Keeping this predicate in the operation package prevents a caller from
// advancing a durable step on a process exit code alone.
func ClusterStepPostcondition(intent Operation, step WorkflowStep, observation ObservationRecorded) bool {
	if !isClusterAction(intent.Action) || observation.Phase != "POST_EXECUTION" || !observation.ObservationComplete || observation.Target.Name != step.Resource || observation.Target.LibvirtUUID == nil || *observation.Target.LibvirtUUID == "" {
		return false
	}
	switch step.StepCode {
	case StepCodeClusterHalt:
		// Kubernetes may be unavailable after the control-plane VM is halted;
		// Vagrant/libvirt/SSH identity is the authoritative stopped proof.
		return observation.Target.Health == "STOPPED" && observation.Target.VagrantState == "poweroff" && observation.Target.LibvirtState == "shut off" && observation.Target.SSHState == "unavailable"
	case StepCodeClusterUp:
		if !(observation.Target.Health == "RUNNING_HEALTHY" && observation.Target.VagrantState == "running" && observation.Target.LibvirtState == "running" && observation.Target.SSHState == "reachable" && observation.Target.KubernetesState == "ready" && boolIs(observation.Target.NodeReady, true)) {
			return false
		}
		if intent.Action != ActionClusterRestart {
			return clusterStepHealthPostcondition(intent, step, observation.Target)
		}
		for _, baseline := range intent.Baseline.VMs {
			if baseline.Name == step.Resource {
				if baseline.BootID == "" || observation.Target.BootID == nil || *observation.Target.BootID == "" || *observation.Target.BootID == baseline.BootID {
					return false
				}
				return clusterStepHealthPostcondition(intent, step, observation.Target)
			}
		}
		return false
	default:
		return false
	}
}

// clusterStepHealthPostcondition defers CNI and critical DaemonSet health
// until the final VM-up step. During a sequential start/restart, a Ready
// control-plane Node can legitimately precede cluster-wide networking and
// DaemonSet convergence. The application performs the complete cluster
// verification at that final boundary; the journal must model the same
// step-specific contract so it does not reject a valid intermediate receipt.
func clusterStepHealthPostcondition(intent Operation, step WorkflowStep, target TargetObservation) bool {
	for index, workflowStep := range intent.Workflow {
		if workflowStep.StepID == step.StepID {
			if index < len(intent.Workflow)-1 {
				return true
			}
			return boolIs(target.CNIHealthy, true) && boolIs(target.CriticalDaemonSetsHealthy, true)
		}
	}
	return false
}

// EnvironmentStepPostcondition is the operation-layer proof for the fixed
// declarative environment workflow.  The Application Service owns the
// read-only observers and may carry richer evidence internally, but the
// durable journal must still contain enough bounded state to distinguish a
// completed mutation from a process exit alone.  In particular, the
// Kubespray remove-node boundary is not complete while the Kubernetes Node
// identity is still present, and the final VERIFY_* step is what makes the
// Operation's terminal success auditable rather than inferred from the last
// mutating command.
func EnvironmentStepPostcondition(intent Operation, step WorkflowStep, observation ObservationRecorded) bool {
	if !isEnvironmentAction(intent.Action) || observation.Phase != "POST_EXECUTION" || !observation.ObservationComplete {
		return false
	}
	if step.Resource != "" && observation.Target.Name != step.Resource && !(step.Resource == "cluster" && observation.Target.Name == "cluster") {
		return false
	}
	target := observation.Target
	switch step.StepCode {
	case StepCodeClusterProvision:
		return intent.Action == ActionClusterDeploy && target.Name == "cluster" && target.Health == "RUNNING_HEALTHY" && target.VagrantState == "running" && target.LibvirtState == "running" && target.SSHState == "reachable" && target.KubernetesState == "ready"
	case StepCodeClusterDestroy:
		return intent.Action == ActionClusterDestroy && target.Name == "cluster" && environmentTargetAbsent(target)
	case StepCodeNodeAddVM:
		return intent.Action == ActionNodeAdd && target.LibvirtUUID != nil && *target.LibvirtUUID != "" && target.VagrantState == "running" && target.SSHState == "reachable"
	case StepCodeNodeAddGuestBaseline:
		return intent.Action == ActionNodeAdd && target.LibvirtUUID != nil && *target.LibvirtUUID != "" && target.VagrantState == "running" && target.SSHState == "reachable" && guestBaselineComplete(target.GuestBaseline)
	case StepCodeNodeAddFacts:
		return intent.Action == ActionNodeAdd && target.LibvirtUUID != nil && *target.LibvirtUUID != "" && target.VagrantState == "running"
	case StepCodeNodeAddScale:
		return intent.Action == ActionNodeAdd && environmentNodeHealthy(target)
	case StepCodeNodeDrain:
		return intent.Action == ActionNodeRemove && target.LibvirtUUID != nil && *target.LibvirtUUID != "" && target.VagrantState == "running" && boolIs(target.NodeUnschedulable, true)
	case StepCodeNodeRemoveKubespray:
		// The VM remains live for the next step, but the Kubernetes API must
		// prove that both the Node name and its UID have disappeared.
		return (intent.Action == ActionNodeRemove || intent.Action == ActionNodeAddRecovery) && target.LibvirtUUID != nil && *target.LibvirtUUID != "" && target.VagrantState == "running" && target.KubernetesState == "missing" && target.KubernetesNodeUID == nil
	case StepCodeNodeRemoveVM, StepCodeNodeAddRecoveryVM:
		return environmentTargetAbsent(target)
	case StepCodeNodeRemoveRecoveryTopology:
		return intent.Action == ActionNodeRemoveRecovery && environmentTargetAbsent(target)
	case StepCodeEnvironmentVerify:
		switch intent.Action {
		case ActionClusterDeploy:
			return target.Name == "cluster" && target.Health == "RUNNING_HEALTHY" && target.VagrantState == "running" && target.LibvirtState == "running" && target.SSHState == "reachable" && target.KubernetesState == "ready"
		case ActionClusterDestroy:
			return target.Name == "cluster" && environmentTargetAbsent(target)
		case ActionNodeAdd:
			return environmentNodeHealthy(target)
		case ActionNodeRemove, ActionNodeAddRecovery, ActionNodeRemoveRecovery:
			return environmentTargetAbsent(target)
		default:
			return false
		}
	default:
		return false
	}
}

func environmentNodeHealthy(target TargetObservation) bool {
	return target.Health == "RUNNING_HEALTHY" && target.VagrantState == "running" && target.LibvirtState == "running" && target.SSHState == "reachable" && target.KubernetesState == "ready" && boolIs(target.NodeReady, true) && target.LibvirtUUID != nil && *target.LibvirtUUID != ""
}

func environmentTargetAbsent(target TargetObservation) bool {
	return target.Health == "MISSING" && (target.VagrantState == "not_created" || target.VagrantState == "not created") && target.SSHState == "not-applicable" && target.KubernetesState == "missing" && target.LibvirtUUID == nil && target.KubernetesNodeUID == nil
}

func lifecyclePreExecutionPostcondition(intent Operation, observation ObservationRecorded) bool {
	if !lifecycleWorkflow(intent) || observation.Phase != "PRE_EXECUTION" || !observation.ObservationComplete || !lifecycleTargetIdentityMatches(intent, observation.Target) || !runningHealthyReady(observation.Target) || !boolIs(observation.Target.NodeUnschedulable, false) {
		return false
	}
	if intent.Action == ActionVMRestart {
		return observation.Target.BootID != nil && *observation.Target.BootID == intent.Target.InitialBootID
	}
	return true
}

func clusterPreExecutionPostcondition(intent Operation, observation ObservationRecorded) bool {
	if !isClusterAction(intent.Action) || observation.Phase != "PRE_EXECUTION" || !observation.ObservationComplete || observation.Target.LibvirtUUID == nil || *observation.Target.LibvirtUUID == "" {
		return false
	}
	if intent.Action == ActionClusterStart {
		return observation.Target.Health == "STOPPED" && observation.Target.VagrantState == "poweroff" && observation.Target.LibvirtState == "shut off" && observation.Target.SSHState == "unavailable"
	}
	return observation.Target.Health == "RUNNING_HEALTHY" && observation.Target.VagrantState == "running" && observation.Target.LibvirtState == "running" && observation.Target.SSHState == "reachable"
}

func environmentPreExecutionPostcondition(intent Operation, observation ObservationRecorded) bool {
	return isEnvironmentAction(intent.Action) && observation.Phase == "PRE_EXECUTION" && observation.ObservationComplete
}

func lifecycleWorkflow(intent Operation) bool {
	return intent.Action == ActionVMStop || intent.Action == ActionVMRestart
}

func lifecycleTargetIdentityMatches(intent Operation, target TargetObservation) bool {
	return target.Name == intent.Target.Name && target.LibvirtUUID != nil && strings.EqualFold(*target.LibvirtUUID, intent.Target.LibvirtUUID) &&
		intent.Target.KubernetesNodeUID != nil && target.KubernetesNodeUID != nil && *target.KubernetesNodeUID == *intent.Target.KubernetesNodeUID &&
		target.InternalIP != nil && *target.InternalIP == intent.Target.InternalIP
}

func runningHealthyReady(target TargetObservation) bool {
	return target.Health == "RUNNING_HEALTHY" && target.VagrantState == "running" && target.LibvirtState == "running" &&
		target.SSHState == "reachable" && target.KubernetesState == "ready" && boolIs(target.NodeReady, true)
}

func restartHealthAndBootTransition(intent Operation, target TargetObservation) bool {
	return target.BootID != nil && *target.BootID != "" && *target.BootID != intent.Target.InitialBootID &&
		boolIs(target.CNIHealthy, true) && boolIs(target.CriticalDaemonSetsHealthy, true)
}

func boolIs(value *bool, want bool) bool { return value != nil && *value == want }

func validDigestPointer(value *string) bool { return value != nil && digestPattern.MatchString(*value) }
