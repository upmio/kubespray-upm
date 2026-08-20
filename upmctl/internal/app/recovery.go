package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// CancelOperation records a durable cancellation only while the journal proves
// that no execution step has started. It never signals a process or performs a
// compensating infrastructure mutation.
func (s *Service) CancelOperation(ctx context.Context, cwd, workspace, operationID string, clock func() time.Time) (operation.Inspection, *Error) {
	if clock == nil {
		clock = time.Now
	}
	initial, appErr := s.recoveryContext(cwd, workspace)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	lease, appErr := acquireOperationLease(ctx, initial)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	defer lease.Release()

	deployment, appErr := s.lockedRecoveryContext(cwd, initial, lease)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	store := operation.NewStore(deployment.Workspace)
	inspection, appErr := inspectOperationAdmission(deployment, store, operationID, clock())
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	if inspection.Claim != nil {
		if _, _, bindingErr := validateRecoveryBindings(deployment, inspection); bindingErr != nil {
			return operation.Inspection{}, bindingErr
		}
	} else if bindingErr := validateOrphanCancelBindings(deployment, inspection); bindingErr != nil {
		return operation.Inspection{}, bindingErr
	}
	// Repeated cancellation of any trustworthy terminal is idempotent. In
	// particular it does not turn PARTIAL into CANCELLED.
	if inspection.Terminal != nil {
		return inspection, nil
	}
	if !inspection.Recovery.CancelAvailable {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_NOT_AVAILABLE", "The Operation cannot be cancelled after an execution step has started", "inspect the Operation and use its action-specific recovery workflow", 3)
	}
	if err := lease.Validate(); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "reacquire a stable local Environment lock before cancellation", 4)
	}
	attempt := currentAttempt(inspection)
	completedAt := clock().UTC()
	if _, _, err := store.Append(operationID, attempt, completedAt, operation.OperationTerminal{
		Type: operation.PayloadOperationTerminal, Status: "CANCELLED", SideEffectState: "NOT_STARTED",
		ReasonCode: "OPERATION_CANCELLED", Message: "The Operation was cancelled before any execution step started",
		CompletedAt: completedAt.Format(time.RFC3339Nano), Evidence: []string{"journal proves no STEP_RUNNING event exists"},
	}); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable Operation journal; do not retry blindly", 70)
	}
	return inspectOperationAdmission(deployment, store, operationID, clock())
}

func isClusterLifecycleAction(action string) bool {
	return action == operation.ActionClusterStart || action == operation.ActionClusterStop || action == operation.ActionClusterRestart
}

type clusterResumeBoundary struct {
	WorkflowIndex int
	Started       bool
	Receipt       *operation.CommandCompleted
	ReceiptDigest string
}

// clusterResumeBoundary derives only facts already present in the immutable
// journal. It deliberately treats a STEP_RUNNING without a durable command
// receipt as an unknown command boundary; resume will fail closed instead of
// guessing whether Vagrant started.
func deriveClusterResumeBoundary(inspection operation.Inspection) clusterResumeBoundary {
	result := clusterResumeBoundary{}
	for _, entry := range inspection.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			result.Started = true
			result.Receipt = nil
			result.ReceiptDigest = ""
		case operation.CommandCompleted:
			if result.Started && result.WorkflowIndex < len(inspection.Operation.Workflow) && payload.StepID == inspection.Operation.Workflow[result.WorkflowIndex].StepID {
				copy := payload
				result.Receipt = &copy
				result.ReceiptDigest = entry.EntryDigest
			}
		case operation.StepCompleted:
			result.WorkflowIndex++
			result.Started = false
			result.Receipt = nil
			result.ReceiptDigest = ""
		}
	}
	return result
}

func clusterRecoveryObservationSafe(observed vm.List) bool {
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" {
		return false
	}
	for _, finding := range observed.Findings {
		if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") {
			return false
		}
	}
	for _, machine := range observed.Machines {
		if machine.Managed && (machine.Health == "ORPHANED" || machine.Health == "INCONSISTENT" || machine.Health == "MISSING" || machine.Health == "UNKNOWN") {
			return false
		}
	}
	return true
}

func (s *Service) resumeClusterOperation(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, inspection operation.Inspection, store *operation.Store, lease *envlock.Lease, clock func() time.Time) (operation.Inspection, *Error) {
	intent := inspection.Operation
	if !isClusterLifecycleAction(intent.Action) || inspection.Claim == nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "cluster recovery is missing its immutable Claim or action binding", "inspect the Plan, Approval, Claim, and Operation artifacts", 3)
	}
	boundary := deriveClusterResumeBoundary(inspection)
	if boundary.WorkflowIndex < 0 || boundary.WorkflowIndex >= len(intent.Workflow) {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "cluster recovery has no remaining immutable workflow step", "inspect the terminal Operation instead of retrying it", 3)
	}
	step := intent.Workflow[boundary.WorkflowIndex]
	currentAttempt := currentAttempt(inspection)
	attempt := currentAttempt + 1

	// Observe the complete bound environment before publishing the recovery
	// event. Config, Managed State, VM UUIDs, Node UID/IP and inventory are
	// checked under the newly acquired fencing lease; only the intended power
	// fields may differ from the original Plan observation.
	runtime, appErr := s.clusterRuntimeObservation(ctx, cwd, deployment, candidate, intent, false)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	validation := upmconfig.ParseFile(runtime.Deployment.ConfigFile)
	inventoryResult, inventoryErr := upminventory.Load(runtime.Deployment.Workspace, lifecycleExpectedNodeNames(validation.Config))
	if inventoryErr != nil {
		return operation.Inspection{}, lifecycleInventoryError(inventoryErr)
	}
	if inventoryResult.SemanticDigest != candidate.Basis.InventoryDigest {
		return operation.Inspection{}, recoveryError("UPMCTL_CLUSTER_INVENTORY_DRIFT", "fresh Kubespray inventory does not match the immutable cluster Operation", "restore the bound inventory and generate a new cluster Plan", 3)
	}
	if !clusterRecoveryObservationSafe(runtime.Observed) {
		return operation.Inspection{}, recoveryError("UPMCTL_CLUSTER_OBSERVATION_UNSAFE", "fresh cluster recovery observation contains an unsafe identity or source finding", "repair Vagrant/libvirt/Kubernetes observation before recovery", 3)
	}

	target, found := findMachine(runtime.Observed, step.Resource)
	if !found || target.Identity.LibvirtUUID == "" {
		return operation.Inspection{}, recoveryError("UPMCTL_CLUSTER_IDENTITY_DRIFT", "the recovery target is missing its bound libvirt identity", "do not replay Vagrant; repair the replaced or missing VM identity", 3)
	}
	if err := operation.ValidateClusterIdentityBaseline(intent, runtime.Observed); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_CLUSTER_IDENTITY_DRIFT", err.Error(), "do not replay the cluster workflow; repair identity and generate a new Plan", 3)
	}

	health := postconditionEvidence{}
	if step.StepCode == operation.StepCodeClusterUp && s.clusterNodeHealth != nil {
		health = s.clusterNodeHealth(ctx, runtime.Deployment, runtime.Config, step.Resource)
	}
	complete := clusterStepCompletionPostcondition(intent, step, target, health)
	if boundary.Started && boundary.Receipt != nil && boundary.Receipt.Outcome == "EXITED" && boundary.Receipt.ExitCode != nil && *boundary.Receipt.ExitCode == 0 && !complete && step.StepCode == operation.StepCodeClusterUp {
		var waitErr *Error
		runtime, health, waitErr = s.waitForClusterUpPostcondition(ctx, cwd, runtime.Deployment, candidate, intent, step, lease, runtime, health)
		if waitErr != nil {
			return operation.Inspection{}, waitErr
		}
		target, found = findMachine(runtime.Observed, step.Resource)
		complete = found && clusterStepCompletionPostcondition(intent, step, target, health)
	}
	if complete && boundary.WorkflowIndex == len(intent.Workflow)-1 {
		verification, verifyErr := s.waitForClusterFullVerify(ctx, cwd, runtime.Deployment, candidate, intent, lease, runtime)
		if verifyErr != nil {
			return operation.Inspection{}, verifyErr
		}
		runtime = verification.Runtime
		target, found = findMachine(runtime.Observed, step.Resource)
		if step.StepCode == operation.StepCodeClusterUp && s.clusterNodeHealth != nil {
			health = s.clusterNodeHealth(ctx, runtime.Deployment, runtime.Config, step.Resource)
		}
		complete = found && clusterStepCompletionPostcondition(intent, step, target, health) && verification.Evidence.Complete
	}

	recovery := clusterObservationPayload("RECOVERY", runtime, step.Resource, clusterRecoveryObservationSafe(runtime.Observed), health, clock())
	recovery.RecoveryFencing = &operation.Fencing{LockID: lease.LockID, Token: lease.Token}
	if _, _, err := store.Append(intent.OperationID, attempt, clock(), recovery); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable recovery journal; do not replay Vagrant", 70)
	}

	if boundary.Started {
		if boundary.Receipt == nil || boundary.Receipt.Outcome != "EXITED" || boundary.Receipt.ExitCode == nil || *boundary.Receipt.ExitCode != 0 {
			return appendClusterRecoveryTerminal(store, intent, *inspection.Claim, attempt, clock, "INTERRUPTED", "MAY_HAVE_STARTED", "CLUSTER_COMMAND_OUTCOME_UNKNOWN", "the prior cluster command boundary is not a proven successful receipt", []string{"the fresh recovery observation is durable", "no Vagrant command was replayed"})
		}
		if !complete {
			return appendClusterRecoveryTerminal(store, intent, *inspection.Claim, attempt, clock, "PARTIAL", "MAY_HAVE_STARTED", "CLUSTER_POSTCONDITION_NOT_PROVEN", "the prior cluster command receipt exists but its fresh postcondition is not proven", []string{"the fresh recovery observation is durable", "no Vagrant command was replayed"})
		}
		if _, _, err := store.Append(intent.OperationID, attempt, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: recovery.ObservedStateDigest, ReceiptDigest: boundary.ReceiptDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
			return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable recovery journal; do not replay Vagrant", 70)
		}
	} else if !clusterStepPrecondition(intent, step, target) {
		return appendClusterRecoveryTerminal(store, intent, *inspection.Claim, attempt, clock, "PARTIAL", "MAY_HAVE_STARTED", "CLUSTER_STEP_PRECONDITION_FAILED", "the next cluster step is not safe for the fresh recovery observation", []string{"the fresh recovery observation is durable", "no Vagrant command was replayed"})
	}

	completedSteps := boundary.WorkflowIndex + 1
	if !boundary.Started {
		completedSteps = boundary.WorkflowIndex
	}
	if boundary.Started && completedSteps >= len(intent.Workflow) {
		return appendClusterRecoveryTerminal(store, intent, *inspection.Claim, attempt, clock, "SUCCEEDED", "STARTED", "CLUSTER_WORKFLOW_RECOVERED", "fresh recovery observation proved the remaining cluster step and full postcondition", []string{"no Vagrant command was replayed", "all cluster identities remained bound"})
	}
	result, applyErr := s.executeClusterWorkflowFrom(ctx, cwd, runtime.Deployment, candidate, *inspection.Claim, intent, ApplyRequest{RequestID: intent.RequestID, CLIVersion: intent.CLIVersion}, clock(), store, lease, clock, attempt, completedSteps, completedSteps, &runtime, false, false)
	if applyErr != nil {
		return operation.Inspection{}, recoveryError(applyErr.Code, applyErr.Message, applyErr.Remediation, applyErr.ExitCode)
	}
	return result.Operation, nil
}

func appendClusterRecoveryTerminal(store *operation.Store, intent operation.Operation, claim admission.PlanClaim, attempt int, clock func() time.Time, status, sideEffect, reason, message string, evidence []string) (operation.Inspection, *Error) {
	if _, _, err := store.Append(intent.OperationID, attempt, clock(), operation.OperationTerminal{Type: operation.PayloadOperationTerminal, Status: status, SideEffectState: sideEffect, ReasonCode: reason, Message: message, CompletedAt: clock().UTC().Format(time.RFC3339Nano), Evidence: boundedEvidence(evidence)}); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable recovery journal; do not replay Vagrant", 70)
	}
	inspection, err := store.Inspect(intent.OperationID, clock())
	if err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the immutable Operation journal", 70)
	}
	attached, err := operation.AttachClaim(inspection, claim)
	if err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the immutable Claim and Operation bindings", 70)
	}
	return attached, nil
}

// ResumeOperation implements the first M1 recovery slice: a PARTIAL or
// INTERRUPTED vm.start is recovered by fresh observation only. No executor or
// mutation runner is reachable from this method.
func (s *Service) ResumeOperation(ctx context.Context, cwd, workspace, operationID string, clock func() time.Time) (operation.Inspection, *Error) {
	if clock == nil {
		clock = time.Now
	}
	initial, appErr := s.recoveryContext(cwd, workspace)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	lease, appErr := acquireOperationLease(ctx, initial)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	defer lease.Release()

	deployment, appErr := s.lockedRecoveryContext(cwd, initial, lease)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	store := operation.NewStore(deployment.Workspace)
	inspection, appErr := inspectOperationAdmission(deployment, store, operationID, clock())
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	recoverableTerminal := inspection.Terminal != nil && (inspection.Status == "PARTIAL" || inspection.Status == "INTERRUPTED")
	orphanedSideEffectBoundary := inspection.Terminal == nil && inspection.Status == "RUNNING" && inspection.SideEffectState != "NOT_STARTED"
	if isClusterLifecycleAction(inspection.Operation.Action) {
		if !inspection.Recovery.ResumeAvailable || (!recoverableTerminal && !orphanedSideEffectBoundary) {
			return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_NOT_AVAILABLE", "Only a recoverable cluster lifecycle side-effect boundary can be resumed", "inspect recovery.resumeAvailable and use the exact cluster Operation", 3)
		}
		candidate, _, bindingErr := validateRecoveryBindings(deployment, inspection)
		if bindingErr != nil {
			return operation.Inspection{}, bindingErr
		}
		return s.resumeClusterOperation(ctx, cwd, deployment, candidate, inspection, store, lease, clock)
	}
	if inspection.Operation.Action == operation.ActionVMStop || inspection.Operation.Action == operation.ActionVMRestart {
		return operation.Inspection{}, recoveryError("UPMCTL_LIFECYCLE_RESUME_UNAVAILABLE", "Phase 3a lifecycle Operations never resume or replay a cordon, drain, halt, start, or uncordon boundary", "inspect the immutable journal and use a future action-specific recovery contract", 3)
	}
	if !inspection.Recovery.ResumeAvailable || (!recoverableTerminal && !orphanedSideEffectBoundary) {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_NOT_AVAILABLE", "Only a recoverable vm.start side-effect boundary can be resumed by this recovery slice", "inspect recovery.resumeAvailable and use the action-specific workflow", 3)
	}
	if inspection.Operation.Action != operation.ActionVMStart || inspection.Operation.Executor.Kind != operation.ExecutorVagrantStart {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_NOT_AVAILABLE", "Observation-only resume is not available for this Operation action", "use a supported vm.start Operation or wait for its action-specific recovery contract", 3)
	}
	candidate, config, appErr := validateRecoveryBindings(deployment, inspection)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}

	verifyNow := s.postconditionNow
	if verifyNow == nil {
		verifyNow = time.Now
	}
	waiter := s.postconditionWait
	if waiter == nil {
		waiter = waitContext
	}
	verifyContext := ctx
	timeout := s.postconditionTimeout
	if timeout <= 0 {
		timeout = time.Duration(inspection.Operation.Executor.PostconditionTimeoutSeconds) * time.Second
	}
	var cancel context.CancelFunc
	if timeout > 0 {
		verifyContext, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	deadline := verifyNow().Add(timeout)
	attempt := currentAttempt(inspection) + 1

	var first vm.List
	var latest vm.List
	var target vm.Machine
	var observedDigest string
	var health postconditionEvidence
	var interruptedReason string
	for observationNumber := 0; ; observationNumber++ {
		if err := lease.Validate(); err != nil {
			return operation.Inspection{}, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "inspect the held Environment lock and retry recovery", 4)
		}
		freshDeployment, freshConfig, observed, digest, observedTarget, observeErr := s.recoveryObservation(verifyContext, cwd, deployment, inspection.Operation, candidate)
		if observeErr != nil {
			if observationNumber == 0 {
				return operation.Inspection{}, observeErr
			}
			interruptedReason = "RECOVERY_OBSERVATION_INTERRUPTED"
			break
		}
		deployment, config, latest, observedDigest, target = freshDeployment, freshConfig, observed, digest, observedTarget
		if err := validateFreshRecoveryBaseline(inspection.Operation, observed); err != nil {
			return operation.Inspection{}, err
		}
		if observationNumber == 0 {
			first = cloneObservedList(observed)
		} else if !allowedVMStartDelta(first, observed, inspection.Operation.Target.Name) {
			return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_IDENTITY_DRIFT", "The Environment changed outside the allowed vm.start recovery delta", "inspect concurrent VM, Node, disk, source, or cordon changes before recovery", 3)
		}
		if !recoveryTargetIdentityMatches(inspection.Operation, target) {
			return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_IDENTITY_DRIFT", "The observed VM or Kubernetes Node identity does not match the immutable Operation", "do not replay Vagrant; investigate the replaced or drifted target", 3)
		}
		if target.Health == "STOPPED" {
			break
		}
		health = s.postcondition(verifyContext, deployment, config, target)
		if !observedStateSafe(observed) {
			health.Complete = false
			health.Codes = append(health.Codes, "UPMCTL_RECOVERY_OBSERVATION_UNSAFE")
		}
		if postconditionSatisfied(target, health) {
			break
		}
		remaining := deadline.Sub(verifyNow())
		if timeout <= 0 || remaining <= 0 {
			break
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			interruptedReason = "RECOVERY_WAIT_INTERRUPTED"
			break
		}
	}

	if err := lease.Validate(); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "inspect the held Environment lock and retry recovery", 4)
	}
	if observedDigest == "" {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_OBSERVATION_FAILED", "Recovery ended without a complete target observation", "restore read-only Vagrant, libvirt, and Kubernetes observation", 4)
	}
	boundaryInspection, boundaryErr := inspectOperationAdmission(deployment, store, operationID, clock())
	if boundaryErr != nil || boundaryInspection.Operation.OperationDigest != inspection.Operation.OperationDigest || currentAttempt(boundaryInspection)+1 != attempt {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "Operation or journal state changed at the recovery observation boundary", "inspect immutable Operation state before retrying", 3)
	}
	if _, _, bindingErr := validateRecoveryBindings(deployment, boundaryInspection); bindingErr != nil {
		return operation.Inspection{}, bindingErr
	}
	observedAt := clock().UTC()
	observationComplete := observedStateSafe(latest) && interruptedReason == "" && (target.Health == "STOPPED" || health.Complete)
	observation := observationPayload("RECOVERY", target, observedDigest, observationComplete, health.CNIHealthy, health.CriticalDaemonSetsHealthy, observedAt)
	observation.RecoveryFencing = &operation.Fencing{LockID: lease.LockID, Token: lease.Token}
	if _, _, err := store.Append(operationID, attempt, observedAt, observation); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable recovery journal; never replay Vagrant automatically", 70)
	}

	status, sideEffect, reason, message, evidence := classifyRecovery(target, health, interruptedReason)
	if err := lease.Validate(); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "inspect the held Environment lock and continue recovery from the durable observation", 4)
	}
	terminalBoundary, terminalBoundaryErr := inspectOperationAdmission(deployment, store, operationID, clock())
	if terminalBoundaryErr != nil || terminalBoundary.Operation.OperationDigest != inspection.Operation.OperationDigest || currentAttempt(terminalBoundary) != attempt {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "Operation or journal state changed before the recovery terminal boundary", "inspect the durable recovery observation and resume safely", 3)
	}
	if _, _, bindingErr := validateRecoveryBindings(deployment, terminalBoundary); bindingErr != nil {
		return operation.Inspection{}, bindingErr
	}
	completedAt := clock().UTC()
	if _, _, err := store.Append(operationID, attempt, completedAt, operation.OperationTerminal{
		Type: operation.PayloadOperationTerminal, Status: status, SideEffectState: sideEffect,
		ReasonCode: reason, Message: message, CompletedAt: completedAt.Format(time.RFC3339Nano), Evidence: boundedEvidence(evidence),
	}); err != nil {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "inspect the immutable recovery journal; never replay Vagrant automatically", 70)
	}
	return inspectOperationAdmission(deployment, store, operationID, clock())
}

func (s *Service) recoveryContext(cwd, workspace string) (upmcontext.Deployment, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return upmcontext.Deployment{}, appErr
	}
	if deployment.Workspace == "" {
		return upmcontext.Deployment{}, workspaceNotFound(deployment)
	}
	if !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid || deployment.EnvironmentID == "" {
		return upmcontext.Deployment{}, recoveryError("UPMCTL_OPERATION_INVALID", "Operation management requires a digest-bound Managed Environment", "repair or re-adopt the Managed Environment", 3)
	}
	return deployment, nil
}

func acquireOperationLease(ctx context.Context, deployment upmcontext.Deployment) (*envlock.Lease, *Error) {
	lease, err := envlock.Acquire(ctx, deployment.Workspace, deployment.EnvironmentID)
	if err == nil {
		return lease, nil
	}
	if errors.Is(err, envlock.ErrBusy) {
		return nil, recoveryError("UPMCTL_ENVIRONMENT_BUSY", err.Error(), "wait for the current Environment operation to finish", 3)
	}
	return nil, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "repair the local Environment lock state", 4)
}

func (s *Service) lockedRecoveryContext(cwd string, initial upmcontext.Deployment, lease *envlock.Lease) (upmcontext.Deployment, *Error) {
	if err := lease.Validate(); err != nil {
		return upmcontext.Deployment{}, recoveryError("UPMCTL_ENVIRONMENT_LOCK_FAILED", err.Error(), "repair the local Environment lock state", 4)
	}
	deployment, appErr := s.recoveryContext(cwd, lease.Workspace)
	if appErr != nil {
		return upmcontext.Deployment{}, appErr
	}
	if deployment.EnvironmentID != initial.EnvironmentID || deployment.Workspace != lease.Workspace || deployment.EnvironmentID != lease.EnvironmentID {
		return upmcontext.Deployment{}, recoveryError("UPMCTL_OPERATION_INVALID", "Managed Environment identity changed while acquiring its lock", "inspect workspace identity before retrying", 3)
	}
	return deployment, nil
}

func inspectOperationAdmission(deployment upmcontext.Deployment, store *operation.Store, operationID string, checkedAt time.Time) (operation.Inspection, *Error) {
	inspection, err := store.Inspect(operationID, checkedAt)
	if err != nil {
		code := "UPMCTL_OPERATION_INVALID"
		if errors.Is(err, operation.ErrOperationNotFound) {
			code = "UPMCTL_OPERATION_NOT_FOUND"
		}
		return operation.Inspection{}, recoveryError(code, err.Error(), "inspect the exact Operation ID and immutable journal", 3)
	}
	if inspection.Operation.EnvironmentBinding.EnvironmentID != deployment.EnvironmentID {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "Operation is bound to a different Managed Environment", "use the Operation's exact workspace", 3)
	}
	artifact, admissionErr := admission.NewStore(deployment.Workspace).Read(inspection.Operation.PlanBinding.PlanID)
	if admissionErr == nil && artifact.Claim != nil {
		inspection, err = operation.AttachClaim(inspection, *artifact.Claim)
		if err != nil {
			return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect immutable Operation and Claim bindings", 3)
		}
	} else if inspection.Journal.EntryCount != 0 && !(inspection.Terminal != nil && inspection.SideEffectState == "NOT_STARTED" && (inspection.Status == "BLOCKED" || inspection.Status == "FAILED" || inspection.Status == "CANCELLED")) {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", "Operation journal exists without its exact Plan Claim", "inspect Admission and Operation storage; do not replay", 3)
	} else if admissionErr != nil && !errors.Is(admissionErr, admission.ErrAdmissionNotFound) {
		return operation.Inspection{}, recoveryError("UPMCTL_OPERATION_INVALID", admissionErr.Error(), "repair immutable Admission storage", 3)
	}
	return inspection, nil
}

func validateRecoveryBindings(deployment upmcontext.Deployment, inspection operation.Inspection) (upmplan.Plan, upmconfig.Config, *Error) {
	o := inspection.Operation
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil || workspaceDigest != o.EnvironmentBinding.WorkspaceDigest {
		return upmplan.Plan{}, upmconfig.Config{}, recoveryError("UPMCTL_OPERATION_INVALID", "Canonical workspace binding does not match the Operation", "use the exact original Managed Environment workspace", 3)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, o.PlanBinding.PlanID)
	if appErr != nil || candidate.PlanDigest != o.PlanBinding.PlanDigest || candidate.EnvironmentID != o.EnvironmentBinding.EnvironmentID || candidate.Action != o.Action || candidate.ApprovalScope != o.Scope || candidate.Basis != o.Basis {
		return upmplan.Plan{}, upmconfig.Config{}, recoveryError("UPMCTL_OPERATION_INVALID", "Stored Plan does not match the immutable Operation bindings", "inspect Plan and Operation integrity", 3)
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil || approval.Validate(approved, candidate) != nil || approved.ApprovalID != o.ApprovalBinding.ApprovalID || approved.ApprovalDigest != o.ApprovalBinding.ApprovalDigest {
		return upmplan.Plan{}, upmconfig.Config{}, recoveryError("UPMCTL_OPERATION_INVALID", "Stored Approval does not match the immutable Operation", "inspect Approval, Plan, and Operation bindings", 3)
	}
	artifact, err := admission.NewStore(deployment.Workspace).Read(candidate.PlanID)
	if err != nil || artifact.Claim == nil || admission.ValidatePlanClaim(*artifact.Claim, approved, candidate) != nil || inspection.Claim == nil || artifact.Claim.ClaimID != inspection.Claim.ClaimID {
		return upmplan.Plan{}, upmconfig.Config{}, recoveryError("UPMCTL_OPERATION_INVALID", "Stored Claim does not match the Plan, Approval, and Operation", "inspect immutable Admission state", 3)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	managedDigest, managedErr := managedStateDigest(deployment.StateFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Digest != o.Basis.ConfigDigest || managedErr != nil || managedDigest != o.Basis.ManagedStateDigest || managedDigest != o.EnvironmentBinding.ManagedEnvironmentDigest {
		return upmplan.Plan{}, upmconfig.Config{}, recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Config or Managed Environment state no longer matches the Operation basis", "restore the bound local basis or create a new administrator workflow", 3)
	}
	return candidate, validation.Config, nil
}

func validateOrphanCancelBindings(deployment upmcontext.Deployment, inspection operation.Inspection) *Error {
	o := inspection.Operation
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil || workspaceDigest != o.EnvironmentBinding.WorkspaceDigest {
		return recoveryError("UPMCTL_OPERATION_INVALID", "Canonical workspace binding does not match the orphan Operation", "use the exact original Managed Environment workspace", 3)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, o.PlanBinding.PlanID)
	if appErr != nil || candidate.PlanDigest != o.PlanBinding.PlanDigest || candidate.EnvironmentID != o.EnvironmentBinding.EnvironmentID || candidate.Action != o.Action || candidate.ApprovalScope != o.Scope || candidate.Basis != o.Basis {
		return recoveryError("UPMCTL_OPERATION_INVALID", "Stored Plan does not match the orphan Operation", "inspect Plan and Operation integrity", 3)
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil || approval.Validate(approved, candidate) != nil || approved.ApprovalID != o.ApprovalBinding.ApprovalID || approved.ApprovalDigest != o.ApprovalBinding.ApprovalDigest {
		return recoveryError("UPMCTL_OPERATION_INVALID", "Stored Approval does not match the orphan Operation", "inspect Approval, Plan, and Operation bindings", 3)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	managedDigest, managedErr := managedStateDigest(deployment.StateFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Digest != o.Basis.ConfigDigest || managedErr != nil || managedDigest != o.Basis.ManagedStateDigest || managedDigest != o.EnvironmentBinding.ManagedEnvironmentDigest {
		return recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Config or Managed Environment state no longer matches the orphan Operation", "restore the bound local basis before cancellation", 3)
	}
	return nil
}

func (s *Service) recoveryObservation(ctx context.Context, cwd string, deployment upmcontext.Deployment, intent operation.Operation, candidate upmplan.Plan) (upmcontext.Deployment, upmconfig.Config, vm.List, string, vm.Machine, *Error) {
	fresh, appErr := s.recoveryContext(cwd, deployment.Workspace)
	if appErr != nil || fresh.Workspace != deployment.Workspace || fresh.EnvironmentID != intent.EnvironmentBinding.EnvironmentID {
		return upmcontext.Deployment{}, upmconfig.Config{}, vm.List{}, "", vm.Machine{}, recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Managed Environment context changed during recovery", "restore the exact bound workspace before retrying", 3)
	}
	// The complete historical admission tuple was validated under the same
	// lock before polling. Revalidate mutable local basis on every observation.
	validation := upmconfig.ParseFile(fresh.ConfigFile)
	managedDigest, managedErr := managedStateDigest(fresh.StateFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Digest != intent.Basis.ConfigDigest || managedErr != nil || managedDigest != intent.Basis.ManagedStateDigest {
		return upmcontext.Deployment{}, upmconfig.Config{}, vm.List{}, "", vm.Machine{}, recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Config or Managed Environment state changed during recovery", "restore the bound local basis before retrying", 3)
	}
	config := validation.Config
	observed, err := s.observe(ctx, fresh, config)
	if err != nil {
		return upmcontext.Deployment{}, upmconfig.Config{}, vm.List{}, "", vm.Machine{}, recoveryError("UPMCTL_OPERATION_OBSERVATION_FAILED", err.Error(), "restore Vagrant, libvirt, and Kubernetes read-only observation", 4)
	}
	digest, err := upmplan.ObservedDigest(observed)
	target, found := findMachine(observed, candidate.Target.Name)
	if err != nil || !found {
		return upmcontext.Deployment{}, upmconfig.Config{}, vm.List{}, "", vm.Machine{}, recoveryError("UPMCTL_OPERATION_OBSERVATION_FAILED", "Fresh observation did not contain a digestible target", "repair the observation sources before retrying", 4)
	}
	return fresh, config, observed, digest, target, nil
}

func recoveryTargetIdentityMatches(intent operation.Operation, target vm.Machine) bool {
	return target.Name == intent.Target.Name && target.Expected && target.Managed && target.Role == "worker" &&
		strings.EqualFold(target.Identity.LibvirtUUID, intent.Target.LibvirtUUID) &&
		intent.Target.KubernetesNodeName != nil && target.Identity.KubernetesNode == *intent.Target.KubernetesNodeName &&
		intent.Target.KubernetesNodeUID != nil && target.Identity.KubernetesNodeUID == *intent.Target.KubernetesNodeUID &&
		target.Network.InternalIP == intent.Target.InternalIP && target.Kubernetes.UID == *intent.Target.KubernetesNodeUID &&
		target.Kubernetes.InternalIP == intent.Target.InternalIP
}

// validateFreshRecoveryBaseline proves the full environment allowed-delta
// against the pre-mutation snapshot, never against a first resume observation.
// Only the target's vm.start-dynamic fields may differ; every unrelated VM is
// bound by its complete canonical MachineDigest.
func validateFreshRecoveryBaseline(intent operation.Operation, observed vm.List) *Error {
	fresh, err := operation.NewBaselineSnapshot(observed, intent.Target.Name)
	if err != nil || !fresh.SourcesComplete {
		message := "Fresh recovery observation cannot produce a complete baseline"
		if err != nil {
			message = err.Error()
		}
		return recoveryError("UPMCTL_OPERATION_OBSERVATION_FAILED", message, "restore complete Vagrant, libvirt, and Kubernetes observation", 4)
	}
	bound := intent.Baseline
	if fresh.SourcesDigest != bound.SourcesDigest || fresh.EnvironmentFindingsDigest != bound.EnvironmentFindingsDigest || len(fresh.VMs) != len(bound.VMs) {
		return recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Environment sources, findings, or managed VM set changed from the Operation baseline", "inspect the full environment delta; never replay Vagrant automatically", 3)
	}
	for index := range bound.VMs {
		before, after := bound.VMs[index], fresh.VMs[index]
		if before.Name != after.Name {
			return recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "Managed VM membership changed from the Operation baseline", "inspect the full environment delta", 3)
		}
		if before.Name == intent.Target.Name {
			if before.VMStartStaticDigest != after.VMStartStaticDigest || before.DisksDigest != after.DisksDigest {
				return recoveryError("UPMCTL_OPERATION_IDENTITY_DRIFT", "Target identity, network, resources, disks, metadata, or cordon state changed outside vm.start", "investigate the target before any new action", 3)
			}
			continue
		}
		if before.MachineDigest != after.MachineDigest {
			return recoveryError("UPMCTL_OPERATION_BASIS_DRIFT", "An unrelated managed VM changed from the pre-mutation baseline", "inspect concurrent environment changes before recovery", 3)
		}
	}
	return nil
}

func classifyRecovery(target vm.Machine, health postconditionEvidence, interruptedReason string) (string, string, string, string, []string) {
	evidence := append([]string{}, health.Codes...)
	if interruptedReason != "" {
		return "INTERRUPTED", "MAY_HAVE_STARTED", interruptedReason, "Observation-only recovery was interrupted before health could be proven", append(evidence, "no external mutation was replayed")
	}
	if target.Health == "STOPPED" {
		return "PARTIAL", "MAY_HAVE_STARTED", "RECOVERY_VM_STOPPED", "The original VM remains stopped; this recovery slice will not replay Vagrant", append(evidence, "manual diagnosis or a new explicitly approved action is required")
	}
	if postconditionSatisfied(target, health) {
		return "SUCCEEDED", "STARTED", "VM_START_RECOVERY_SUCCEEDED", "Fresh recovery observation proved the original Worker VM and Node healthy", append(evidence, "no external mutation was replayed")
	}
	return "PARTIAL", "MAY_HAVE_STARTED", "RECOVERY_POSTCONDITION_TIMEOUT", "The original VM is running but did not become fully healthy within the bounded recovery window", append(evidence, "no external mutation was replayed")
}

func currentAttempt(inspection operation.Inspection) int {
	if count := len(inspection.Journal.Entries); count != 0 {
		return inspection.Journal.Entries[count-1].Attempt
	}
	return 1
}

func cloneObservedList(value vm.List) vm.List {
	copy := value
	copy.Machines = append([]vm.Machine(nil), value.Machines...)
	copy.Findings = append([]vm.Finding(nil), value.Findings...)
	return copy
}

func recoveryError(code, message, remediation string, exitCode int) *Error {
	return &Error{Code: code, Message: message, Remediation: remediation, ExitCode: exitCode, Details: map[string]any{}}
}
