package operation

import (
	"fmt"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
)

// BuildInspection validates the complete contiguous journal and rebuilds the
// only trusted mutable view of an Operation. It never repairs or omits events.
func BuildInspection(operation Operation, entries []JournalEntry, checkedAt time.Time) (Inspection, error) {
	if checkedAt.IsZero() {
		return Inspection{}, fmt.Errorf("checkedAt is required")
	}
	if err := ValidateIntegrity(operation); err != nil {
		return Inspection{}, err
	}
	result := Inspection{APIVersion: APIVersion, Kind: KindInspection,
		CheckedAt: checkedAt.UTC().Format(time.RFC3339Nano), Operation: operation,
		Status: "CREATED", Phase: "INTENT_RECORDED", UpdatedAt: operation.CreatedAt,
		SideEffectState: "NOT_STARTED", Journal: JournalProjection{Integrity: "VALID", Entries: make([]JournalEntry, 0, len(entries))},
		// An intent is published before its Claim. Before STEP_RUNNING, cancel is
		// the only safe recovery. vm.start may later use its observation-only
		// resume contract; Phase 3a lifecycle workflows deliberately do not
		// expose resume because no command boundary may be inferred or replayed.
		Recovery: RecoveryProjection{OrdinaryApplyAllowed: false, CancelAvailable: true}}
	if len(entries) > 4096 {
		return Inspection{}, fmt.Errorf("journal exceeds 4096 entries")
	}
	var head *string
	var priorRecorded time.Time
	claimed, everStepStarted, attemptStepStarted, attemptCommandCompleted, terminal := false, false, false, false, false
	workflowMode := len(operation.Workflow) != 0
	workflowIndex := 0
	workflowStepInDoubt := false
	workflowPreExecutionObserved := false
	terminalStatus := ""
	var lastObservation *ObservationRecorded
	lastObservationAttempt := 0
	var lastCommand *CommandCompleted
	lastCommandReceiptDigest := ""
	storagePreconditionSeen := false
	storagePreconditionComplete := false
	var storagePrecondition *StoragePreconditionObservation
	// A cluster recovery attempt may prove that a previously started command
	// reached its postcondition after the process crashed before
	// STEP_COMPLETED. Preserve that old durable receipt so the fresh recovery
	// observation can advance exactly one immutable step without inventing a
	// new command receipt or replaying Vagrant.
	recoveryStepID := ""
	recoveryReceiptDigest := ""
	nodeRemovePublicationFenceSeen := false
	activeFencing := operation.Fencing
	currentAttempt := 1
	for index, entry := range entries {
		if err := ValidateJournalEntry(entry, operation); err != nil {
			return Inspection{}, fmt.Errorf("journal sequence %d: %w", index+1, err)
		}
		wantSequence := index + 1
		if entry.Sequence != wantSequence {
			return Inspection{}, fmt.Errorf("journal is not contiguous: got sequence %d, want %d", entry.Sequence, wantSequence)
		}
		if (head == nil) != (entry.PreviousEntryDigest == nil) || (head != nil && *entry.PreviousEntryDigest != *head) {
			return Inspection{}, fmt.Errorf("journal hash chain is invalid at sequence %d", entry.Sequence)
		}
		if index == 0 && entry.Attempt != 1 {
			return Inspection{}, fmt.Errorf("journal first attempt must be 1")
		}
		if entry.Attempt < currentAttempt || entry.Attempt > currentAttempt+1 {
			return Inspection{}, fmt.Errorf("journal attempt is not contiguous at sequence %d", entry.Sequence)
		}
		attemptAdvanced := entry.Attempt == currentAttempt+1
		if attemptAdvanced {
			if nonResumableWorkflow(operation) {
				return Inspection{}, fmt.Errorf("lifecycle workflow resume is unavailable")
			}
			observation, isObservation := entry.Payload.(ObservationRecorded)
			fromRecoverableTerminal := terminal && oneOf(terminalStatus, "PARTIAL", "INTERRUPTED")
			fromOrphanedSideEffectBoundary := !terminal && everStepStarted
			if (!fromRecoverableTerminal && !fromOrphanedSideEffectBoundary) || !isObservation || observation.Phase != "RECOVERY" {
				return Inspection{}, fmt.Errorf("new journal attempt must begin with recovery observation after a recoverable terminal or orphaned side-effect boundary")
			}
			if observation.RecoveryFencing == nil || observation.RecoveryFencing.Token <= activeFencing.Token || observation.RecoveryFencing.LockID != activeFencing.LockID {
				return Inspection{}, fmt.Errorf("RECOVERY observation requires a new environment lease and increasing fencing token")
			}
			activeFencing = *observation.RecoveryFencing
			if workflowMode && workflowStepInDoubt && lastCommandReceiptDigest != "" && lastCommand != nil {
				recoveryStepID = lastCommand.StepID
				recoveryReceiptDigest = lastCommandReceiptDigest
			}
			terminal = false
			terminalStatus = ""
			attemptStepStarted = false
			attemptCommandCompleted = false
			lastCommand = nil
			lastCommandReceiptDigest = ""
			lastObservation = nil
			lastObservationAttempt = 0
			storagePreconditionSeen = false
			storagePreconditionComplete = false
			storagePrecondition = nil
			result.Status = "RUNNING"
			result.Phase = "VERIFYING"
			result.SideEffectState = "MAY_HAVE_STARTED"
			result.CurrentStep = ""
			result.Terminal = nil
			result.Recovery.ResumeRequired = false
			result.Recovery.ResumeAvailable = true
			result.Recovery.CancelAvailable = false
		}
		currentAttempt = entry.Attempt
		recorded, _ := canonicalTime("recordedAt", entry.RecordedAt)
		if !priorRecorded.IsZero() && recorded.Before(priorRecorded) {
			return Inspection{}, fmt.Errorf("journal recordedAt moves backwards at sequence %d", entry.Sequence)
		}
		priorRecorded = recorded
		if terminal {
			return Inspection{}, fmt.Errorf("journal contains an event after terminal state")
		}

		switch payload := entry.Payload.(type) {
		case ClaimRecorded:
			if entry.Attempt != 1 || claimed || everStepStarted {
				return Inspection{}, fmt.Errorf("CLAIM_RECORDED is out of order")
			}
			if payload.ClaimID != operation.ClaimBinding.ClaimID || payload.ClaimDigest != operation.ClaimBinding.ClaimDigest || payload.ClaimedAt != operation.ClaimBinding.ClaimedAt {
				return Inspection{}, fmt.Errorf("claim journal binding does not match operation")
			}
			claimed = true
			result.Status = "RUNNING"
			result.Phase = "CLAIM_RECORDED"
			result.Recovery.OrdinaryApplyAllowed = false
		case ObservationRecorded:
			if !claimed {
				return Inspection{}, fmt.Errorf("observation exists before claim")
			}
			if !observationTargetMatches(operation, workflowIndex, payload.Target) {
				return Inspection{}, fmt.Errorf("observation target does not match operation workflow")
			}
			if payload.Target.GuestBaseline != nil {
				if payload.Phase != "POST_EXECUTION" || workflowIndex < 0 || workflowIndex >= len(operation.Workflow) || operation.Workflow[workflowIndex].StepCode != StepCodeNodeAddGuestBaseline {
					return Inspection{}, fmt.Errorf("Guest Baseline evidence is attached outside the node.add baseline step")
				}
			}
			if payload.Target.StoragePrecondition != nil {
				if payload.Phase != "STORAGE_PRECONDITION" || workflowIndex < 0 || workflowIndex >= len(operation.Workflow) || operation.Workflow[workflowIndex].StepCode != StepCodeNodeAddGuestBaseline {
					return Inspection{}, fmt.Errorf("storage precondition evidence is attached outside the node.add baseline step")
				}
			}
			switch payload.Phase {
			case "PRE_EXECUTION":
				if entry.Attempt != 1 || everStepStarted {
					return Inspection{}, fmt.Errorf("PRE_EXECUTION observation exists after step start")
				}
				if workflowMode && !workflowPreExecutionPostcondition(operation, payload) {
					return Inspection{}, fmt.Errorf("lifecycle PRE_EXECUTION observation does not prove the initial schedulable target")
				}
				if workflowMode {
					workflowPreExecutionObserved = true
				}
			case "STORAGE_PRECONDITION":
				if !attemptStepStarted || attemptCommandCompleted || result.CurrentStep == "" || payload.Target.StoragePrecondition == nil {
					return Inspection{}, fmt.Errorf("STORAGE_PRECONDITION observation is outside the pre-command baseline boundary")
				}
				if storagePreconditionSeen {
					return Inspection{}, fmt.Errorf("node.add baseline contains duplicate storage precondition evidence")
				}
				storagePreconditionSeen = true
				storagePreconditionComplete = payload.ObservationComplete && payload.Target.StoragePrecondition.Complete
				storageCopy := *payload.Target.StoragePrecondition
				storagePrecondition = &storageCopy
				result.Phase = "EXECUTING"
			case "POST_EXECUTION":
				if !attemptStepStarted || !attemptCommandCompleted {
					return Inspection{}, fmt.Errorf("POST_EXECUTION observation exists before command completion")
				}
				if payload.PublicationFencing != nil {
					if nodeRemovePublicationFenceSeen || !nodeRemovePublicationFencingBoundary(operation, workflowIndex, payload, activeFencing) {
						return Inspection{}, fmt.Errorf("publication fencing is not bound to the node.remove topology publication boundary")
					}
					activeFencing = *payload.PublicationFencing
					nodeRemovePublicationFenceSeen = true
				}
				result.Phase = "VERIFYING"
			case "RECOVERY":
				if entry.Attempt < 2 || !attemptAdvanced {
					return Inspection{}, fmt.Errorf("RECOVERY observation requires a later attempt")
				}
				// A fresh recovery observation is the precondition witness for
				// continuing the first unproven cluster step. It is not a command
				// receipt and never permits lifecycle/environment resume.
				if workflowMode {
					workflowPreExecutionObserved = true
				}
				result.Phase = "VERIFYING"
			}
			copy := payload
			lastObservation = &copy
			lastObservationAttempt = entry.Attempt
		case StepRunning:
			if !claimed {
				return Inspection{}, fmt.Errorf("STEP_RUNNING is out of order")
			}
			if workflowMode {
				if workflowIndex >= len(operation.Workflow) || attemptStepStarted || workflowStepInDoubt || result.CurrentStep != "" || !workflowPreExecutionObserved {
					return Inspection{}, fmt.Errorf("workflow STEP_RUNNING is out of order")
				}
				expected := operation.Workflow[workflowIndex]
				if payload.StepID != expected.StepID || payload.StepCode != expected.StepCode {
					return Inspection{}, fmt.Errorf("workflow STEP_RUNNING does not match the next immutable step")
				}
			} else if entry.Attempt != 1 || everStepStarted {
				return Inspection{}, fmt.Errorf("STEP_RUNNING is out of order")
			}
			everStepStarted = true
			attemptStepStarted = true
			workflowStepInDoubt = workflowMode
			storagePreconditionSeen = false
			storagePreconditionComplete = false
			storagePrecondition = nil
			lastCommand = nil
			lastCommandReceiptDigest = ""
			lastObservation = nil
			lastObservationAttempt = 0
			result.Status = "RUNNING"
			result.Phase = "EXECUTING"
			result.SideEffectState = "MAY_HAVE_STARTED"
			result.CurrentStep = payload.StepID
			result.Recovery.CancelAvailable = false
			result.Recovery.ResumeAvailable = !nonResumableWorkflow(operation)
		case CommandCompleted:
			if !attemptStepStarted || attemptCommandCompleted || result.CurrentStep != payload.StepID {
				return Inspection{}, fmt.Errorf("COMMAND_COMPLETED is out of order or has the wrong stepId")
			}
			if workflowMode && workflowIndex < len(operation.Workflow) && operation.Workflow[workflowIndex].StepCode == StepCodeNodeAddGuestBaseline && storagePreconditionSeen && !storagePreconditionComplete {
				return Inspection{}, fmt.Errorf("node.add baseline command cannot follow incomplete storage precondition evidence")
			}
			attemptCommandCompleted = true
			copy := payload
			lastCommand = &copy
			lastCommandReceiptDigest = entry.EntryDigest
			result.Phase = "VERIFYING"
			if !workflowMode {
				result.LastCompletedStep = payload.StepID
			}
			result.CurrentStep = ""
			result.Recovery.ResumeAvailable = !nonResumableWorkflow(operation)
			if payload.Outcome != "START_ERROR" {
				result.SideEffectState = "STARTED"
			}
		case StepCompleted:
			if !workflowMode || workflowIndex >= len(operation.Workflow) {
				return Inspection{}, fmt.Errorf("STEP_COMPLETED requires an immutable workflow step")
			}
			expected := operation.Workflow[workflowIndex]
			if payload.StepID != expected.StepID {
				return Inspection{}, fmt.Errorf("STEP_COMPLETED is out of order or does not match the active workflow step")
			}
			recovered := entry.Attempt > 1 && !attemptStepStarted && !attemptCommandCompleted && lastObservation != nil && lastObservationAttempt == entry.Attempt && lastObservation.Phase == "RECOVERY" && recoveryStepID == payload.StepID && recoveryReceiptDigest != "" && payload.ReceiptDigest == recoveryReceiptDigest && payload.ObservationDigest == lastObservation.ObservedStateDigest && clusterRecoveryStepSucceeded(operation, expected, *lastObservation)
			if !recovered && (!attemptStepStarted || !attemptCommandCompleted || !workflowStepSucceeded(operation, expected, lastCommand, lastObservation) || lastObservation == nil || !lastObservation.ObservationComplete || lastObservationAttempt != entry.Attempt || lastObservation.Phase != "POST_EXECUTION") {
				return Inspection{}, fmt.Errorf("STEP_COMPLETED is out of order or does not match the active workflow step")
			}
			if !recovered && expected.StepCode == StepCodeNodeAddGuestBaseline {
				baseline := lastObservation.Target.GuestBaseline
				if baseline == nil {
					return Inspection{}, fmt.Errorf("node.add baseline completion requires Guest Baseline evidence")
				}
				if baseline.VolumeGroupRequired {
					if !storagePreconditionSeen || !storagePreconditionComplete || storagePrecondition == nil || baseline.ExpectedVolumeGroup == nil || storagePrecondition.ExpectedVolumeGroup != *baseline.ExpectedVolumeGroup {
						return Inspection{}, fmt.Errorf("node.add VolumeGroup baseline requires one complete matching storage precondition witness")
					}
				} else if storagePreconditionSeen {
					return Inspection{}, fmt.Errorf("node.add baseline contains unexpected storage precondition evidence")
				}
			}
			if operation.Action == ActionNodeRemove && expected.StepCode == StepCodeNodeRemoveVM && (lastObservation == nil || lastObservation.TopologyPublicationDigest == nil || lastObservation.PublicationFencing == nil) {
				return Inspection{}, fmt.Errorf("node.remove VM completion requires topology publication and fencing evidence")
			}
			if expected.RequiredReceipt != ReceiptCommand || (!recovered && payload.ReceiptDigest != lastCommandReceiptDigest) || payload.ObservationDigest != lastObservation.ObservedStateDigest {
				return Inspection{}, fmt.Errorf("STEP_COMPLETED receipt or observation binding is invalid")
			}
			workflowIndex++
			workflowStepInDoubt = false
			attemptStepStarted = false
			attemptCommandCompleted = false
			storagePreconditionSeen = false
			storagePreconditionComplete = false
			storagePrecondition = nil
			result.Phase = "VERIFYING"
			result.CurrentStep = ""
			result.LastCompletedStep = payload.StepID
			result.Recovery.ResumeAvailable = !nonResumableWorkflow(operation)
			recoveryStepID = ""
			recoveryReceiptDigest = ""
		case OperationTerminal:
			if !claimed && (payload.Status != "BLOCKED" && payload.Status != "FAILED" && payload.Status != "CANCELLED") {
				return Inspection{}, fmt.Errorf("unclaimed operation has an invalid terminal status")
			}
			if payload.Status == "CANCELLED" && everStepStarted {
				return Inspection{}, fmt.Errorf("CANCELLED terminal cannot follow a started step")
			}
			if !everStepStarted {
				if payload.SideEffectState != "NOT_STARTED" {
					return Inspection{}, fmt.Errorf("pre-execution terminal claims a side effect")
				}
				if payload.Status != "BLOCKED" && payload.Status != "FAILED" && payload.Status != "CANCELLED" {
					return Inspection{}, fmt.Errorf("pre-execution terminal has an invalid status")
				}
			}
			if payload.Status == "SUCCEEDED" {
				if workflowMode && (workflowIndex != len(operation.Workflow) || workflowStepInDoubt) {
					return Inspection{}, fmt.Errorf("SUCCEEDED terminal requires every immutable workflow step receipt")
				}
				freshHealthy := lastObservationAttempt == entry.Attempt && successfulObservation(operation, lastObservation)
				postExecutionSuccess := freshHealthy && lastObservation.Phase == "POST_EXECUTION" && successfulFinalCommand(lastCommand)
				recoverySuccess := freshHealthy && lastObservation.Phase == "RECOVERY" && everStepStarted && lastObservation.RecoveryFencing != nil && *lastObservation.RecoveryFencing == activeFencing
				if payload.SideEffectState != "STARTED" || (!postExecutionSuccess && !recoverySuccess) {
					return Inspection{}, fmt.Errorf("SUCCEEDED terminal lacks verified healthy postconditions")
				}
			}
			terminal = true
			terminalStatus = payload.Status
			result.Status = payload.Status
			result.Phase = "TERMINAL"
			result.SideEffectState = payload.SideEffectState
			result.Terminal = &TerminalProjection{ReasonCode: payload.ReasonCode, Message: payload.Message, CompletedAt: payload.CompletedAt, Evidence: append([]string(nil), payload.Evidence...)}
			result.Recovery.ResumeRequired = !nonResumableWorkflow(operation) && (payload.Status == "PARTIAL" || payload.Status == "INTERRUPTED")
			result.Recovery.ResumeAvailable = result.Recovery.ResumeRequired
			result.Recovery.CancelAvailable = false
		default:
			return Inspection{}, fmt.Errorf("unknown journal payload type %T", entry.Payload)
		}
		copy := entry
		result.Journal.Entries = append(result.Journal.Entries, copy)
		headValue := entry.EntryDigest
		head = &headValue
		result.UpdatedAt = entry.RecordedAt
	}
	result.Journal.EntryCount = len(entries)
	result.Journal.LastSequence = len(entries)
	result.Journal.HeadDigest = cloneString(head)
	return result, nil
}

func successfulCommand(value *CommandCompleted) bool {
	return value != nil && value.Outcome == "EXITED" && value.ExitCode != nil && *value.ExitCode == 0
}

// workflowStepSucceeded requires both a successful process boundary and the
// immutable step-specific postcondition. A Vagrant halt with a non-zero exit
// can still leave useful observation evidence, but it cannot produce a
// STEP_COMPLETED receipt: the Operation must conservatively remain partial or
// interrupted for an operator to inspect.
func workflowStepSucceeded(operation Operation, step WorkflowStep, command *CommandCompleted, observation *ObservationRecorded) bool {
	if command == nil || observation == nil || !observation.ObservationComplete {
		return false
	}
	if !successfulCommand(command) {
		return false
	}
	if isClusterAction(operation.Action) {
		return ClusterStepPostcondition(operation, step, *observation)
	}
	if isEnvironmentAction(operation.Action) {
		return EnvironmentStepPostcondition(operation, step, *observation)
	}
	return LifecycleStepPostcondition(operation, step, *observation)
}

func successfulFinalCommand(command *CommandCompleted) bool {
	return successfulCommand(command)
}

func successfulObservation(operation Operation, value *ObservationRecorded) bool {
	if isClusterAction(operation.Action) {
		return successfulClusterObservation(operation, value)
	}
	if isEnvironmentAction(operation.Action) {
		return successfulEnvironmentObservation(operation, value)
	}
	if value == nil || !oneOf(value.Phase, "POST_EXECUTION", "RECOVERY") || !value.ObservationComplete || value.Target.LibvirtUUID == nil || *value.Target.LibvirtUUID != operation.Target.LibvirtUUID || value.Target.InternalIP == nil || *value.Target.InternalIP != operation.Target.InternalIP {
		return false
	}
	if operation.Target.KubernetesNodeUID != nil && (value.Target.KubernetesNodeUID == nil || *value.Target.KubernetesNodeUID != *operation.Target.KubernetesNodeUID) {
		return false
	}
	if operation.Action == ActionVMStop {
		return successfulStoppedObservation(value)
	}
	if operation.Action == ActionVMRestart {
		return value.Target.Health == "RUNNING_HEALTHY" && value.Target.VagrantState == "running" && value.Target.LibvirtState == "running" && value.Target.SSHState == "reachable" && value.Target.KubernetesState == "ready" && value.Target.NodeReady != nil && *value.Target.NodeReady && value.Target.NodeUnschedulable != nil && !*value.Target.NodeUnschedulable && value.Target.BootID != nil && *value.Target.BootID != "" && *value.Target.BootID != operation.Target.InitialBootID && value.Target.CNIHealthy != nil && *value.Target.CNIHealthy && value.Target.CriticalDaemonSetsHealthy != nil && *value.Target.CriticalDaemonSetsHealthy
	}
	return value.Target.Health == "RUNNING_HEALTHY" && value.Target.VagrantState == "running" && value.Target.LibvirtState == "running" && value.Target.SSHState == "reachable" && value.Target.KubernetesState == "ready" && value.Target.NodeReady != nil && *value.Target.NodeReady && value.Target.CNIHealthy != nil && *value.Target.CNIHealthy && value.Target.CriticalDaemonSetsHealthy != nil && *value.Target.CriticalDaemonSetsHealthy
}

func successfulClusterObservation(operation Operation, value *ObservationRecorded) bool {
	if value == nil || !oneOf(value.Phase, "POST_EXECUTION", "RECOVERY") || !value.ObservationComplete || value.Target.LibvirtUUID == nil || *value.Target.LibvirtUUID == "" {
		return false
	}
	if operation.Action == ActionClusterStop {
		return value.Target.Health == "STOPPED" && value.Target.VagrantState == "poweroff" && value.Target.LibvirtState == "shut off" && value.Target.SSHState == "unavailable"
	}
	return value.Target.Health == "RUNNING_HEALTHY" && value.Target.VagrantState == "running" && value.Target.LibvirtState == "running" && value.Target.SSHState == "reachable" && value.Target.KubernetesState == "ready" && boolIs(value.Target.NodeReady, true) && boolIs(value.Target.CNIHealthy, true) && boolIs(value.Target.CriticalDaemonSetsHealthy, true)
}

func workflowPreExecutionPostcondition(operation Operation, observation ObservationRecorded) bool {
	if isClusterAction(operation.Action) {
		return clusterPreExecutionPostcondition(operation, observation)
	}
	if isEnvironmentAction(operation.Action) {
		return environmentPreExecutionPostcondition(operation, observation)
	}
	return lifecyclePreExecutionPostcondition(operation, observation)
}

func observationTargetMatches(operation Operation, workflowIndex int, target TargetObservation) bool {
	if isClusterAction(operation.Action) {
		if workflowIndex < 0 || workflowIndex >= len(operation.Workflow) {
			return false
		}
		return target.Name == operation.Workflow[workflowIndex].Resource
	}
	if isEnvironmentAction(operation.Action) {
		if workflowIndex < 0 || workflowIndex >= len(operation.Workflow) {
			return false
		}
		return target.Name == operation.Workflow[workflowIndex].Resource
	}
	return target.Name == operation.Target.Name
}

func nonResumableWorkflow(operation Operation) bool {
	return lifecycleWorkflow(operation) || isEnvironmentAction(operation.Action)
}

// nodeRemovePublicationFencingBoundary is deliberately narrower than an
// operation resume. It permits audit of a newly acquired lock only when a
// previously claimed ordinary node.remove has already recorded its successful
// Vagrant-destroy receipt and is publishing the immutable four-file topology
// vector. No other environment workflow step may advance fencing in-place.
func nodeRemovePublicationFencingBoundary(intent Operation, workflowIndex int, observation ObservationRecorded, active Fencing) bool {
	if intent.Action != ActionNodeRemove || workflowIndex < 0 || workflowIndex >= len(intent.Workflow) || intent.Workflow[workflowIndex].StepCode != StepCodeNodeRemoveVM || observation.TopologyPublicationDigest == nil || observation.PublicationFencing == nil {
		return false
	}
	fencing := *observation.PublicationFencing
	if fencing.LockID != intent.Fencing.LockID || fencing.LockID != active.LockID {
		return false
	}
	// The original normal execution records its immutable Claim/Operation
	// fence exactly. A crash-only local publication continuation has no new
	// Claim and may use only a strictly newer token; the publication store
	// enforces that strict advancement before this journal event is appended.
	return (active == intent.Fencing && fencing.Token == intent.Fencing.Token) || fencing.Token > active.Token
}

func clusterRecoveryStepSucceeded(operation Operation, step WorkflowStep, observation ObservationRecorded) bool {
	if !isClusterAction(operation.Action) || observation.Phase != "RECOVERY" || !observation.ObservationComplete {
		return false
	}
	post := observation
	post.Phase = "POST_EXECUTION"
	return ClusterStepPostcondition(operation, step, post)
}

func successfulEnvironmentObservation(operation Operation, value *ObservationRecorded) bool {
	if value == nil || !oneOf(value.Phase, "POST_EXECUTION", "RECOVERY") || !value.ObservationComplete {
		return false
	}
	if len(operation.Workflow) == 0 {
		return false
	}
	return EnvironmentStepPostcondition(operation, operation.Workflow[len(operation.Workflow)-1], *value)
}

func successfulStoppedObservation(value *ObservationRecorded) bool {
	return value != nil && value.Target.Health == "STOPPED" && value.Target.VagrantState == "poweroff" && value.Target.LibvirtState == "shut off" && value.Target.SSHState == "unavailable" && value.Target.NodeUnschedulable != nil && *value.Target.NodeUnschedulable
}

// AttachClaim binds a fully integrity-validated claim to an existing
// inspection without changing its journal-derived status.
func AttachClaim(inspection Inspection, claim admission.PlanClaim) (Inspection, error) {
	if err := admission.ValidatePlanClaimIntegrity(claim); err != nil {
		return Inspection{}, fmt.Errorf("validate claim: %w", err)
	}
	o := inspection.Operation
	if claim.OperationID != o.OperationID || claim.ClaimID != o.ClaimBinding.ClaimID || claim.ClaimDigest != o.ClaimBinding.ClaimDigest || claim.ClaimedAt != o.ClaimBinding.ClaimedAt || claim.PlanID != o.PlanBinding.PlanID || claim.PlanDigest != o.PlanBinding.PlanDigest || claim.ApprovalID != o.ApprovalBinding.ApprovalID || claim.ApprovalDigest != o.ApprovalBinding.ApprovalDigest || claim.EnvironmentID != o.EnvironmentBinding.EnvironmentID || claim.Action != o.Action || claim.Scope != o.Scope || claim.Basis != o.Basis || claim.LockFencing == nil || claim.LockFencing.LockID != o.Fencing.LockID || claim.LockFencing.Token != o.Fencing.Token {
		return Inspection{}, fmt.Errorf("claim does not match operation bindings")
	}
	copy := claim
	inspection.Claim = &copy
	return inspection, nil
}
