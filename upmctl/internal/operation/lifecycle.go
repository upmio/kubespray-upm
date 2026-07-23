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
	fresh, err := NewBaselineSnapshot(observed, intent.Target.Name)
	if err != nil {
		return fmt.Errorf("build fresh lifecycle baseline: %w", err)
	}
	if !fresh.SourcesComplete {
		return fmt.Errorf("fresh lifecycle baseline sources are incomplete")
	}
	bound := intent.Baseline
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

func lifecyclePreExecutionPostcondition(intent Operation, observation ObservationRecorded) bool {
	if !lifecycleWorkflow(intent) || observation.Phase != "PRE_EXECUTION" || !observation.ObservationComplete || !lifecycleTargetIdentityMatches(intent, observation.Target) || !runningHealthyReady(observation.Target) || !boolIs(observation.Target.NodeUnschedulable, false) {
		return false
	}
	if intent.Action == ActionVMRestart {
		return observation.Target.BootID != nil && *observation.Target.BootID == intent.Target.InitialBootID
	}
	return true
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
