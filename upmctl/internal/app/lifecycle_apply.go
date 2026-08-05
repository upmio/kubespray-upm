package app

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/kubectlmaintenance"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstop"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

// lifecycleRuntime is a fresh, bounded observation made under the Environment
// lock. It intentionally carries only facts required at the next fixed
// workflow boundary; raw kubectl and process output never enters it.
type lifecycleRuntime struct {
	Deployment upmcontext.Deployment
	Config     upmconfig.Config
	Observed   vm.List
	Digest     string
	Target     vm.Machine
}

// lifecycleCommandEvidence is the common, privacy-minimized process receipt
// shape written to the immutable journal. Every command outcome, including an
// unknown result, gets a durable receipt before the operation is classified.
type lifecycleCommandEvidence struct {
	Outcome         string
	ExitCode        *int
	Started         bool
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

func (value lifecycleCommandEvidence) successfulExit() bool {
	return value.Outcome == "EXITED" && value.ExitCode != nil && *value.ExitCode == 0
}

// applyLifecyclePlan is the deliberately separate Phase 3a Apply path. It
// must never reuse continueNewApply: vm.start has a single Vagrant boundary,
// whereas stop/restart has durable cordon, drain, halt, start and uncordon
// receipts with action-specific postconditions.
func (s *Service) applyLifecyclePlan(ctx context.Context, cwd, workspace, planID string, request ApplyRequest, clock func() time.Time) (ApplyResult, *Error) {
	if clock == nil {
		clock = time.Now
	}
	requestedAt := clock().UTC()
	if err := validateApplyRequest(request); err != nil {
		return ApplyResult{}, err
	}
	initial, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if initial.Workspace == "" {
		return ApplyResult{}, workspaceNotFound(initial)
	}
	if !initial.Managed || initial.Trust != upmcontext.TrustManagedValid || initial.EnvironmentID == "" {
		return ApplyResult{}, applyError("UPMCTL_WORKSPACE_UNTRUSTED", "Lifecycle Apply requires a digest-bound Managed Environment", "repair or re-adopt the Managed Environment before Apply", 3)
	}
	initialPlan, appErr := readStoredPlan(initial.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if appErr := validateLifecycleApplyCapability(initialPlan); appErr != nil {
		return ApplyResult{}, appErr
	}

	lease, err := envlock.Acquire(ctx, initial.Workspace, initial.EnvironmentID)
	if err != nil {
		code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
		if errors.Is(err, envlock.ErrBusy) {
			code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
		}
		return ApplyResult{}, applyError(code, err.Error(), "wait for the current Environment operation to finish and inspect its Operation", exitCode)
	}
	defer lease.Release()

	deployment, appErr := s.DiscoverContext(cwd, lease.Workspace)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if deployment.Workspace != lease.Workspace || deployment.EnvironmentID != lease.EnvironmentID || !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed while acquiring the lock", "inspect the workspace identity and generate a new Plan", 3)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if appErr := validatePlanEnvironmentConfig(deployment, candidate); appErr != nil {
		return ApplyResult{}, appErr
	}
	if appErr := validateLifecycleApplyCapability(candidate); appErr != nil {
		return ApplyResult{}, appErr
	}

	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_MISSING", "A valid human Approval is required before lifecycle Apply", "grant human Approval for this exact Plan from the local controlling terminal", 3)
	}
	if err := approval.Validate(approved, candidate); err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", err.Error(), "inspect and replace the invalid Plan/Approval lifecycle", 3)
	}
	operationID, err := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPLY_INVALID", err.Error(), "generate a new valid Plan and Approval", 3)
	}
	opStore := operation.NewStore(deployment.Workspace)
	if existing, found, existingErr := inspectExistingApply(opStore, admission.NewStore(deployment.Workspace), candidate, approved, operationID, clock()); found || existingErr != nil {
		if existingErr != nil {
			return ApplyResult{}, existingErr
		}
		return newApplyResult(request, requestedAt, dispositionForExisting(existing), existing), nil
	}
	if artifact, readErr := admission.NewStore(deployment.Workspace).Read(candidate.PlanID); readErr == nil {
		if artifact.Revocation != nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "The Approval for this Plan has been revoked", "generate a new Plan and obtain fresh human Approval", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", "The Plan admission slot is already occupied", "inspect Approval and Operation state; do not replay Apply", 3)
	} else if !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair the immutable Admission store before Apply", 3)
	}
	if err := upmplan.ValidateTiming(candidate, clock()); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh Plan", 3)
	}
	if expired, expiryErr := approved.Expired(clock()); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "The Approval is no longer current", "generate a new Plan and Approval", 3)
	}

	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return ApplyResult{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete for lifecycle Apply", "repair config validation findings and generate a new Plan", 3)
	}
	observed, observeErr := s.observe(ctx, deployment, validation.Config)
	if observeErr != nil {
		return ApplyResult{}, lifecycleObservationError(observeErr)
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair observation before Apply", 3)
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "repair Managed Environment state and generate a new Plan", 3)
	}
	if appErr := validatePlanEnvironmentConfig(deployment, candidate); appErr != nil {
		return ApplyResult{}, appErr
	}
	if validation.Digest != candidate.Basis.ConfigDigest || managedDigest != candidate.Basis.ManagedStateDigest || observedDigest != candidate.Basis.ObservedStateDigest {
		return ApplyResult{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "Config, Managed State, or observed-state basis changed after planning", "inspect the drift and generate a new Plan", 3)
	}
	admitted, appErr := s.verifyLifecycleAdmission(ctx, deployment, validation.Config, candidate, observed)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	// Re-read every local binding immediately before deriving the one-time
	// Claim. Observation is repeated after Claim publication before any command.
	finalDeployment, finalErr := s.DiscoverContext(cwd, deployment.Workspace)
	if finalErr != nil || finalDeployment.Workspace != deployment.Workspace || finalDeployment.EnvironmentID != candidate.EnvironmentID {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Environment changed during lifecycle Apply admission", "generate a new Plan after restoring stable state", 3)
	}
	finalPlan, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil || !reflect.DeepEqual(finalPlan, candidate) {
		return ApplyResult{}, applyError("UPMCTL_PLAN_INVALID", "Plan changed during lifecycle Apply admission", "do not execute; inspect immutable Plan storage", 3)
	}
	finalApproval, readErr := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if readErr != nil || !reflect.DeepEqual(finalApproval, approved) {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", "Approval changed during lifecycle Apply admission", "do not execute; inspect immutable Approval storage", 3)
	}
	if _, readErr := admission.NewStore(deployment.Workspace).Read(candidate.PlanID); !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		if readErr == nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "Approval was revoked or claimed during lifecycle Apply admission", "inspect the Admission artifact", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair Admission state before Apply", 3)
	}
	claimAt := clock().UTC()
	if err := upmplan.ValidateTiming(candidate, claimAt); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh Plan", 3)
	}
	if expired, expiryErr := approved.Expired(claimAt); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "Approval expired before Claim publication", "generate a new Plan and Approval", 3)
	}
	actor, actorErr := observeLocalActor()
	if actorErr != nil {
		return ApplyResult{}, actorErr
	}
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
		Subject: actor.Subject, UID: actor.UID, Username: actor.Username, Hostname: actor.Hostname,
		Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: claimAt.Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_CLAIM_INVALID", err.Error(), "do not execute; inspect Plan and Approval bindings", 3)
	}
	intent, err := s.buildLifecycleOperationIntent(deployment, candidate, approved, claim, observed, admitted.Target, admitted, request, lease.LockID, lease.Token, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not execute; inspect the closed lifecycle executor configuration", 3)
	}
	if _, err := opStore.Save(intent); err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_STORE_FAILED", err.Error(), "inspect the private Operation store before retrying", 4)
	}
	return s.continueLifecycleApply(ctx, cwd, deployment, candidate, approved, claim, intent, admitted, request, requestedAt, lease, opStore, clock)
}

func validateLifecycleApplyCapability(candidate upmplan.Plan) *Error {
	if err := upmplan.Validate(candidate); err != nil {
		return applyError("UPMCTL_PLAN_INVALID", err.Error(), "inspect or regenerate the immutable Plan", 3)
	}
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return applyError("UPMCTL_PLAN_UNSUPPORTED", err.Error(), "generate a supported lifecycle Plan", 3)
	}
	if !lifecycleExecutionCandidate(candidate) {
		return planOnlyCapabilityError(candidate)
	}
	return nil
}

func (s *Service) continueLifecycleApply(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, intent operation.Operation, admitted lifecycleAdmission, request ApplyRequest, requestedAt time.Time, lease *envlock.Lease, store *operation.Store, clock func() time.Time) (ApplyResult, *Error) {
	admissionStore := admission.NewStore(deployment.Workspace)
	if _, err := admissionStore.Save(admission.ClaimArtifact(claim)); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "BLOCKED", "NOT_STARTED", "ADMISSION_CLAIM_FAILED", "Plan Claim could not be published; no lifecycle command was run", []string{"admission claim publication failed"}, clock)
	}
	artifact, err := admissionStore.Read(candidate.PlanID)
	if err != nil || artifact.Claim == nil || admission.ValidatePlanClaim(*artifact.Claim, approved, candidate) != nil || artifact.Claim.ClaimID != claim.ClaimID {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "FAILED", "NOT_STARTED", "ADMISSION_CLAIM_READBACK_FAILED", "Plan Claim did not pass strict readback; no lifecycle command was run", []string{"claim readback invalid"}, clock)
	}
	claim = *artifact.Claim
	if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.ClaimRecorded{Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt}); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}

	pre, freshAdmission, appErr := s.lifecycleInitialRuntime(ctx, cwd, deployment, candidate, intent)
	if appErr != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "EXECUTION_BOUNDARY_DRIFT", appErr.Message, []string{"fresh lifecycle admission failed before the first command"}, clock)
	}
	admitted = freshAdmission
	preAt := clock()
	if _, _, err := store.Append(intent.OperationID, 1, preAt, observationPayload("PRE_EXECUTION", pre.Target, pre.Digest, true, nil, nil, preAt)); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}
	vagrantEnvironment, err := s.mutationEnv()
	if err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "MUTATION_ENVIRONMENT_INVALID", "The fixed Vagrant mutation environment could not be established; no lifecycle command was run", []string{"Vagrant environment validation failed"}, clock)
	}
	kubectlEnvironment, err := lifecycleKubectlEnvironment(vagrantEnvironment)
	if err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "MUTATION_ENVIRONMENT_INVALID", "The fixed kubectl mutation environment could not be established; no lifecycle command was run", []string{"kubectl environment validation failed"}, clock)
	}

	cordonReceipt, drainReceipt := false, false
	var restartHealth postconditionEvidence
	completedSteps := 0
	for _, step := range intent.Workflow {
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed before a lifecycle command", []string{"no command replay is permitted"}, clock)
		}
		runtime, appErr := s.lifecycleRuntimeObservation(ctx, cwd, deployment, candidate, intent)
		if appErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "LIFECYCLE_OBSERVATION_FAILED", appErr.Message, []string{"fresh lifecycle observation failed"}, clock)
		}
		deployment = runtime.Deployment
		if appErr := lifecycleStepPrecondition(step, runtime, intent, cordonReceipt, drainReceipt, restartHealth); appErr != nil {
			status, sideEffect := "FAILED", "NOT_STARTED"
			if completedSteps > 0 {
				status, sideEffect = "PARTIAL", "MAY_HAVE_STARTED"
			}
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, "LIFECYCLE_STEP_PRECONDITION_FAILED", appErr.Message, []string{"the next immutable lifecycle step was not executed"}, clock)
		}

		var drainBefore *upmdisruption.Result
		if step.StepCode == operation.StepCodeNodeDrain {
			result, appErr := s.freshLifecycleDisruption(ctx, admitted, runtime.Target)
			if appErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "DRAIN_PREFLIGHT_FAILED", appErr.Message, []string{"drain was not executed without complete fresh disruption evidence"}, clock)
			}
			drainBefore = &result
		}

		startedAt := clock()
		if _, _, err := store.Append(intent.OperationID, 1, startedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: startedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed at a lifecycle command boundary", []string{"no command replay is permitted"}, clock)
		}

		command, commandErr := s.executeLifecycleStep(ctx, step, runtime, admitted, intent, vagrantEnvironment, kubectlEnvironment, cordonReceipt, drainReceipt, restartHealth, drainBefore)
		receipt, receiptErr := appendLifecycleCommandReceipt(store, intent.OperationID, step.StepID, command, clock)
		if receiptErr != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), receiptErr)
		}
		// The command boundary is now durable, but the Environment lease can
		// still be lost while it ran. Do not let a stale holder observe the
		// result and advance or complete a workflow step; preserve the in-doubt
		// boundary for human inspection instead.
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed after a lifecycle command receipt", []string{"no command replay is permitted"}, clock)
		}

		post, appErr := s.lifecycleRuntimeObservation(ctx, cwd, deployment, candidate, intent)
		if appErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_LIFECYCLE_OBSERVATION_FAILED", appErr.Message, []string{"the command result is durable but the postcondition is unknown"}, clock)
		}
		deployment = post.Deployment
		var health postconditionEvidence
		if step.StepCode == operation.StepCodeVMStartNoProvision || step.StepCode == operation.StepCodeNodeUncordon {
			health = s.lifecyclePostcondition(ctx, post)
			if commandErr == nil && command.successfulExit() {
				post, health, appErr = s.waitForLifecyclePostcondition(ctx, cwd, deployment, candidate, intent, step, lease, post, health)
				if appErr != nil {
					reason := "POST_LIFECYCLE_OBSERVATION_FAILED"
					if appErr.Code == "UPMCTL_ENVIRONMENT_LEASE_LOST" {
						reason = "ENVIRONMENT_LEASE_LOST"
					}
					return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", reason, appErr.Message, []string{"the command result is durable but lifecycle health verification did not finish"}, clock)
				}
				deployment = post.Deployment
			}
		}
		observation := observationPayload("POST_EXECUTION", post.Target, post.Digest, lifecycleObservationComplete(step, post.Target, health), health.CNIHealthy, health.CriticalDaemonSetsHealthy, clock())
		var drainPostconditionErr *Error
		if step.StepCode == operation.StepCodeNodeDrain {
			result, disruptionErr := s.freshLifecycleDisruption(ctx, admitted, post.Target)
			if disruptionErr == nil {
				drained := lifecycleWorkloadsDrained(result)
				observation.Target.WorkloadsDrained = &drained
				if result.Digest != "" {
					digest := result.Digest
					observation.Target.DrainEvidenceDigest = &digest
				}
			} else {
				observation.ObservationComplete = false
				drainPostconditionErr = disruptionErr
			}
		}
		if _, _, err := store.Append(intent.OperationID, 1, clock(), observation); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed before lifecycle step completion", []string{"no command replay is permitted"}, clock)
		}
		if drainPostconditionErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "DRAIN_POSTCONDITION_FAILED", drainPostconditionErr.Message, []string{"drain did not produce complete, safe workload-removal evidence; halt was not attempted"}, clock)
		}

		// A malformed alternate Runner could report exit code zero together with
		// an execution error. Treat that contradiction as in-doubt rather than
		// advancing a durable workflow boundary on the exit code alone.
		if commandErr == nil && command.successfulExit() && operation.LifecycleStepPostcondition(intent, step, observation) {
			if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: observation.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
				return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
			}
			completedSteps++
			switch step.StepCode {
			case operation.StepCodeNodeCordon:
				cordonReceipt = true
			case operation.StepCodeNodeDrain:
				drainReceipt = true
			case operation.StepCodeVMStartNoProvision:
				restartHealth = health
			}
			continue
		}

		status, sideEffect, reason, message := classifyLifecycleStepFailure(command, commandErr, completedSteps)
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, reason, message, boundedEvidence(health.Codes), clock)
	}
	if err := lease.Validate(); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed before lifecycle success was recorded", []string{"no command replay is permitted"}, clock)
	}
	return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "SUCCEEDED", "STARTED", "LIFECYCLE_WORKFLOW_SUCCEEDED", "Every fixed lifecycle command completed with its required fresh postcondition", []string{"all immutable workflow receipts and postconditions verified"}, clock)
}

func (s *Service) lifecycleInitialRuntime(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation) (lifecycleRuntime, lifecycleAdmission, *Error) {
	runtime, appErr := s.lifecycleRuntimeObservation(ctx, cwd, deployment, candidate, intent)
	if appErr != nil {
		return lifecycleRuntime{}, lifecycleAdmission{}, appErr
	}
	if runtime.Digest != candidate.Basis.ObservedStateDigest {
		return lifecycleRuntime{}, lifecycleAdmission{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "Observed State changed before lifecycle execution", "generate a new Plan after reviewing the changed environment", 3)
	}
	admitted, appErr := s.verifyLifecycleAdmission(ctx, runtime.Deployment, runtime.Config, candidate, runtime.Observed)
	if appErr != nil {
		return lifecycleRuntime{}, lifecycleAdmission{}, appErr
	}
	return runtime, admitted, nil
}

func (s *Service) lifecycleRuntimeObservation(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation) (lifecycleRuntime, *Error) {
	fresh, appErr := s.DiscoverContext(cwd, deployment.Workspace)
	if appErr != nil {
		return lifecycleRuntime{}, appErr
	}
	if fresh.Workspace != deployment.Workspace || fresh.EnvironmentID != candidate.EnvironmentID || !fresh.Managed || fresh.Trust != upmcontext.TrustManagedValid {
		return lifecycleRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed during lifecycle execution", "do not continue; inspect the bound workspace", 3)
	}
	validation := upmconfig.ParseFile(fresh.ConfigFile)
	managedDigest, managedErr := managedStateDigest(fresh.StateFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Digest != candidate.Basis.ConfigDigest || managedErr != nil || managedDigest != candidate.Basis.ManagedStateDigest {
		return lifecycleRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "Config or Managed State changed during lifecycle execution", "do not continue; inspect the locked environment basis", 3)
	}
	observed, observeErr := s.observe(ctx, fresh, validation.Config)
	if observeErr != nil {
		return lifecycleRuntime{}, lifecycleObservationError(observeErr)
	}
	digest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return lifecycleRuntime{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair observation before continuing", 3)
	}
	target, found := findMachine(observed, candidate.Target.Name)
	if !found || !observedStateSafe(observed) {
		return lifecycleRuntime{}, applyError("UPMCTL_LIFECYCLE_OBSERVATION_UNSAFE", "Fresh lifecycle observation is incomplete or unsafe", "restore Vagrant, libvirt, SSH, and Kubernetes observation before continuing", 3)
	}
	if err := operation.ValidateLifecycleBaseline(intent, observed); err != nil {
		return lifecycleRuntime{}, applyError("UPMCTL_OPERATION_IDENTITY_DRIFT", err.Error(), "do not continue or replay a lifecycle command", 3)
	}
	return lifecycleRuntime{Deployment: fresh, Config: validation.Config, Observed: observed, Digest: digest, Target: target}, nil
}

// lifecyclePostcondition derives the bounded CNI/DaemonSet health proof for a
// fresh VM observation. The observation itself remains the application
// boundary: an unavailable source is never interpreted as healthy.
func (s *Service) lifecyclePostcondition(ctx context.Context, runtime lifecycleRuntime) postconditionEvidence {
	health := s.postcondition(ctx, runtime.Deployment, runtime.Config, runtime.Target)
	if !observedStateSafe(runtime.Observed) {
		health.Complete = false
		health.Codes = append(health.Codes, "UPMCTL_POST_OBSERVATION_UNSAFE")
	}
	return health
}

// waitForLifecyclePostcondition gives a successful restart start/uncordon a
// bounded convergence window. It never replays a command: every iteration is
// a fresh identity/basis/baseline observation under the existing lease, and
// only the final observation is written as the step's POST_EXECUTION proof.
func (s *Service) waitForLifecyclePostcondition(ctx context.Context, cwd string, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, lease *envlock.Lease, current lifecycleRuntime, health postconditionEvidence) (lifecycleRuntime, postconditionEvidence, *Error) {
	if lifecyclePostconditionMet(intent, step, current, health) || s.postconditionTimeout <= 0 {
		return current, health, nil
	}
	now := s.postconditionNow
	if now == nil {
		now = time.Now
	}
	waiter := s.postconditionWait
	if waiter == nil {
		waiter = waitContext
	}
	verifyContext, cancel := context.WithTimeout(ctx, s.postconditionTimeout)
	defer cancel()
	deadline := now().Add(s.postconditionTimeout)
	for {
		if err := lease.Validate(); err != nil {
			return current, health, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", "The Environment lock identity changed during lifecycle postcondition verification", "do not complete or replay the lifecycle step", 3)
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
			return current, health, nil
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && verifyContext.Err() == context.DeadlineExceeded {
				health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return current, health, nil
			}
			return current, health, lifecycleObservationError(err)
		}
		next, appErr := s.lifecycleRuntimeObservation(verifyContext, cwd, deployment, candidate, intent)
		if appErr != nil {
			if errors.Is(verifyContext.Err(), context.DeadlineExceeded) {
				health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				return current, health, nil
			}
			return current, health, appErr
		}
		current = next
		deployment = next.Deployment
		health = s.lifecyclePostcondition(verifyContext, current)
		if lifecyclePostconditionMet(intent, step, current, health) {
			return current, health, nil
		}
	}
}

func lifecyclePostconditionMet(intent operation.Operation, step operation.WorkflowStep, runtime lifecycleRuntime, health postconditionEvidence) bool {
	observedAt := time.Now().UTC()
	observation := observationPayload("POST_EXECUTION", runtime.Target, runtime.Digest, lifecycleObservationComplete(step, runtime.Target, health), health.CNIHealthy, health.CriticalDaemonSetsHealthy, observedAt)
	return operation.LifecycleStepPostcondition(intent, step, observation)
}

func (s *Service) freshLifecycleDisruption(ctx context.Context, admitted lifecycleAdmission, target vm.Machine) (upmdisruption.Result, *Error) {
	if s.disruptionChecker == nil || s.kubectlExecutable == "" {
		return upmdisruption.Result{}, applyError("UPMCTL_DISRUPTION_PREFLIGHT_UNAVAILABLE", "Lifecycle execution requires a canonical kubectl disruption observer", "restore the approved kubectl executable before retrying", 4)
	}
	result, err := s.disruptionChecker.Check(ctx, upmdisruption.Request{KubectlExecutable: s.kubectlExecutable, Kubeconfig: admitted.Kubeconfig, Node: target.Name, Timeout: 30 * time.Second})
	if err != nil {
		return result, lifecycleObservationError(err)
	}
	if !result.Snapshot.Complete || !result.Safe || result.Snapshot.TargetNode.Name != target.Name || result.Snapshot.TargetNode.UID != target.Identity.KubernetesNodeUID {
		return result, applyError("UPMCTL_DISRUPTION_PREFLIGHT_BLOCKED", "Fresh Kubernetes disruption evidence is incomplete, unsafe, or identity-drifted", "resolve the reported workload, storage, PDB, or capacity blocker before continuing", 3)
	}
	return result, nil
}

func lifecycleWorkloadsDrained(result upmdisruption.Result) bool {
	if !result.Snapshot.Complete || !result.Safe || result.Digest == "" {
		return false
	}
	for _, pod := range result.Snapshot.TargetPods {
		// The disruption observer has already failed closed for arbitrary
		// static Pods. A remaining static Pod here is therefore an explicitly
		// recognised node-local infrastructure Pod (for example Kubespray's
		// nginx-proxy mirror), which kubectl drain intentionally leaves in
		// place and kubelet recreates when the node returns.
		if !pod.DaemonSet && !pod.Static {
			return false
		}
	}
	return true
}

func lifecycleStepPrecondition(step operation.WorkflowStep, runtime lifecycleRuntime, intent operation.Operation, cordonReceipt, drainReceipt bool, restartHealth postconditionEvidence) *Error {
	target := runtime.Target
	switch step.StepCode {
	case operation.StepCodeNodeCordon:
		if target.Health != "RUNNING_HEALTHY" || !target.Kubernetes.Ready || target.Kubernetes.Unschedulable {
			return applyError("UPMCTL_LIFECYCLE_TARGET_NOT_ELIGIBLE", "Cordon requires the original Worker to be healthy, Ready, and schedulable", "do not use lifecycle Apply to repair an already cordoned or unhealthy Node", 3)
		}
	case operation.StepCodeNodeDrain:
		if target.Health != "RUNNING_HEALTHY" || !target.Kubernetes.Ready || !target.Kubernetes.Unschedulable || !cordonReceipt {
			return applyError("UPMCTL_LIFECYCLE_CORDON_RECEIPT_REQUIRED", "Drain requires the durable cordon receipt and a fresh cordoned healthy target", "inspect the existing Operation; do not retry lifecycle Apply", 3)
		}
	case operation.StepCodeVMStopGraceful:
		if target.Health != "RUNNING_HEALTHY" || !target.Kubernetes.Unschedulable || !cordonReceipt || !drainReceipt {
			return applyError("UPMCTL_LIFECYCLE_DRAIN_RECEIPT_REQUIRED", "Graceful halt requires durable cordon and drain receipts plus a fresh cordoned target", "inspect the existing Operation; do not retry lifecycle Apply", 3)
		}
	case operation.StepCodeVMStartNoProvision:
		if intent.Action != upmplan.ActionVMRestart || target.Health != "STOPPED" || target.VagrantState != "poweroff" || target.LibvirtState != "shut off" || target.Network.SSHState != "unavailable" || !target.Kubernetes.Unschedulable || !cordonReceipt || !drainReceipt {
			return applyError("UPMCTL_LIFECYCLE_STOP_POSTCONDITION_REQUIRED", "Restart start requires the durable stop postcondition and retained cordon", "inspect the existing Operation; do not replay lifecycle Apply", 3)
		}
	case operation.StepCodeNodeUncordon:
		if intent.Action != upmplan.ActionVMRestart || target.Health != "RUNNING_HEALTHY" || !target.Kubernetes.Ready || !target.Kubernetes.Unschedulable || target.Kubernetes.BootID == "" || target.Kubernetes.BootID == intent.Target.InitialBootID || !cordonReceipt || !drainReceipt || !restartHealth.Complete || restartHealth.CNIHealthy == nil || !*restartHealth.CNIHealthy || restartHealth.CriticalDaemonSetsHealthy == nil || !*restartHealth.CriticalDaemonSetsHealthy {
			return applyError("UPMCTL_LIFECYCLE_RESTART_POSTCONDITION_REQUIRED", "Uncordon requires a healthy restarted target with a new boot ID and retained cordon", "inspect the existing Operation; do not bypass the fixed lifecycle workflow", 3)
		}
	default:
		return applyError("UPMCTL_OPERATION_INVALID", "Lifecycle Operation contains an unsupported workflow step", "inspect immutable Operation integrity", 3)
	}
	return nil
}

func (s *Service) executeLifecycleStep(ctx context.Context, step operation.WorkflowStep, runtime lifecycleRuntime, admitted lifecycleAdmission, intent operation.Operation, vagrantEnvironment vmstart.Environment, kubectlEnvironment kubectlmaintenance.Environment, cordonReceipt, drainReceipt bool, restartHealth postconditionEvidence, drainBefore *upmdisruption.Result) (lifecycleCommandEvidence, error) {
	identity := kubectlmaintenance.NodeIdentity{
		BaselineName: intent.Target.Name, BaselineUID: *intent.Target.KubernetesNodeUID, BaselineInternalIP: intent.Target.InternalIP,
		ObservedName: runtime.Target.Identity.KubernetesNode, ObservedUID: runtime.Target.Identity.KubernetesNodeUID, ObservedInternalIP: runtime.Target.Network.InternalIP,
	}
	kubectlRequest := kubectlmaintenance.Request{Target: intent.Target.Name, RiskLevel: intent.RiskLevel, Topology: admitted.Topology, NodeIdentity: identity, KubectlExecutable: s.kubectlExecutable, Kubeconfig: admitted.Kubeconfig, Workspace: runtime.Deployment.Workspace, Environment: kubectlEnvironment}
	switch step.StepCode {
	case operation.StepCodeNodeCordon:
		result, err := s.kubectlMaintenance.Cordon(ctx, kubectlmaintenance.CordonRequest{Request: kubectlRequest, VMHealth: runtime.Target.Health, NodeReady: runtime.Target.Kubernetes.Ready, NodeSchedulable: !runtime.Target.Kubernetes.Unschedulable})
		return lifecycleEvidenceFromKubectl(result), err
	case operation.StepCodeNodeDrain:
		if drainBefore == nil {
			return lifecycleCommandEvidence{Outcome: "START_ERROR"}, fmt.Errorf("drain preflight evidence is missing")
		}
		result, err := s.kubectlMaintenance.Drain(ctx, kubectlmaintenance.DrainRequest{Request: kubectlRequest, VMHealth: runtime.Target.Health, NodeReady: runtime.Target.Kubernetes.Ready, NodeCordoned: runtime.Target.Kubernetes.Unschedulable, CordonReceipt: cordonReceipt, DisruptionSafe: drainBefore.Safe, DisruptionDigest: drainBefore.Digest})
		return lifecycleEvidenceFromKubectl(result), err
	case operation.StepCodeVMStopGraceful:
		result, err := s.vmStop.Execute(ctx, vmstop.Request{Action: intent.Action, RiskLevel: intent.RiskLevel, Provider: vmstop.Provider, Target: intent.Target.Name, TargetRole: vmstop.RoleWorker, TargetExists: true, InitialState: vmstop.StateRunningHealthy, Cordoned: runtime.Target.Kubernetes.Unschedulable, WorkloadsDrained: drainReceipt, VagrantExecutable: s.vagrantExecutable, Workspace: runtime.Deployment.Workspace, Environment: vmstop.Environment(vagrantEnvironment), Timeout: vmstop.ExecutionTimeout})
		return lifecycleEvidenceFromVMStop(result), err
	case operation.StepCodeVMStartNoProvision:
		result, err := s.vmStart.Execute(ctx, vmstart.Request{Action: vmstart.ActionVMRestart, RiskLevel: vmstart.RiskR2, Provider: vmstart.Provider, Target: intent.Target.Name, TargetRole: vmstart.RoleWorker, TargetExists: true, InitialState: vmstart.StateStopped, VagrantExecutable: s.vagrantExecutable, Workspace: runtime.Deployment.Workspace, Environment: vagrantEnvironment, Timeout: defaultExecuteTimeout})
		return lifecycleEvidenceFromVMStart(result), err
	case operation.StepCodeNodeUncordon:
		// The durable post-start observation is the health proof that authorizes
		// uncordon. Do not perform a second unjournaled health read between the
		// final lease validation and the kubectl mutation boundary.
		result, err := s.kubectlMaintenance.Uncordon(ctx, kubectlmaintenance.UncordonRequest{Request: kubectlRequest, VMHealth: runtime.Target.Health, NodeReady: runtime.Target.Kubernetes.Ready, NodeCordoned: runtime.Target.Kubernetes.Unschedulable, CordonReceipt: cordonReceipt, DrainReceipt: drainReceipt, PreOperationSchedulable: admitted.WasScheduled, FreshRestartHealthVerified: restartHealth.Complete, CNIHealthy: restartHealth.CNIHealthy != nil && *restartHealth.CNIHealthy, CriticalDaemonSetsHealthy: restartHealth.CriticalDaemonSetsHealthy != nil && *restartHealth.CriticalDaemonSetsHealthy, BootIDBefore: intent.Target.InitialBootID, BootIDAfter: runtime.Target.Kubernetes.BootID})
		return lifecycleEvidenceFromKubectl(result), err
	default:
		return lifecycleCommandEvidence{Outcome: "START_ERROR"}, fmt.Errorf("unsupported lifecycle step %q", step.StepCode)
	}
}

func lifecycleEvidenceFromKubectl(result kubectlmaintenance.Result) lifecycleCommandEvidence {
	return lifecycleCommandEvidence{Outcome: string(result.Outcome), ExitCode: result.ExitCode, Started: result.Started, Stdout: result.Stdout, Stderr: result.Stderr, StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}
}

func lifecycleEvidenceFromVMStop(result vmstop.Result) lifecycleCommandEvidence {
	return lifecycleCommandEvidence{Outcome: string(result.Outcome), ExitCode: result.ExitCode, Started: result.Started, Stdout: result.Stdout, Stderr: result.Stderr, StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}
}

func lifecycleEvidenceFromVMStart(result vmstart.Result) lifecycleCommandEvidence {
	return lifecycleCommandEvidence{Outcome: string(result.Outcome), ExitCode: result.ExitCode, Started: result.Started, Stdout: result.Stdout, Stderr: result.Stderr, StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}
}

func appendLifecycleCommandReceipt(store *operation.Store, operationID, stepID string, command lifecycleCommandEvidence, clock func() time.Time) (operation.JournalEntry, error) {
	return appendLifecycleCommandReceiptAtAttempt(store, operationID, 1, stepID, command, clock)
}

func appendLifecycleCommandReceiptAtAttempt(store *operation.Store, operationID string, attempt int, stepID string, command lifecycleCommandEvidence, clock func() time.Time) (operation.JournalEntry, error) {
	stdoutDigest, err := upmdigest.Sum(command.Stdout)
	if err != nil {
		return operation.JournalEntry{}, err
	}
	stderrDigest, err := upmdigest.Sum(command.Stderr)
	if err != nil {
		return operation.JournalEntry{}, err
	}
	entry, _, err := store.Append(operationID, attempt, clock(), operation.CommandCompleted{Type: operation.PayloadCommandCompleted, StepID: stepID, Outcome: command.Outcome, ExitCode: command.ExitCode, StdoutDigest: stdoutDigest, StderrDigest: stderrDigest, StdoutBytes: len(command.Stdout), StderrBytes: len(command.Stderr), StdoutTruncated: command.StdoutTruncated, StderrTruncated: command.StderrTruncated, FinishedAt: clock().UTC().Format(time.RFC3339Nano), FailureSummary: commandFailureSummary(command)})
	return entry, err
}

// commandFailureSummary deliberately does not serialize process output or the
// Go error returned by a runner. Those values can contain credentials,
// kubeconfig paths, inventory details, or user supplied text. It only emits a
// fixed outcome classifier plus a small known-safe infrastructure diagnosis.
func commandFailureSummary(command lifecycleCommandEvidence) *operation.FailureSummary {
	if command.successfulExit() {
		return nil
	}
	code, message := operation.FailureSummaryCodeCommandUnknown, "the fixed command outcome could not be determined"
	switch command.Outcome {
	case "EXITED":
		code, message = operation.FailureSummaryCodeCommandExitNonzero, "the fixed command exited with a non-zero status"
		if containsLibvirtConnectionFailure(command.Stderr, command.Stdout) {
			message = "unable to connect to libvirt daemon"
		}
	case "START_ERROR":
		code, message = operation.FailureSummaryCodeCommandStartError, "the fixed command could not start"
	case "TIMED_OUT":
		code, message = operation.FailureSummaryCodeCommandTimedOut, "the fixed command timed out; its final effect may be unknown"
	case "SIGNALED":
		code, message = operation.FailureSummaryCodeCommandSignaled, "the fixed command was interrupted; its final effect may be unknown"
	}
	return &operation.FailureSummary{Code: code, Message: message}
}

func containsLibvirtConnectionFailure(values ...string) bool {
	for _, value := range values {
		lower := strings.ToLower(value)
		if strings.Contains(lower, "libvirt") &&
			(strings.Contains(lower, "unable to connect") || strings.Contains(lower, "failed to connect")) {
			return true
		}
	}
	return false
}

func lifecycleObservationComplete(step operation.WorkflowStep, target vm.Machine, health postconditionEvidence) bool {
	if !target.Expected || !target.Managed || target.Identity.LibvirtUUID == "" || target.Identity.KubernetesNodeUID == "" || target.Network.InternalIP == "" {
		return false
	}
	switch step.StepCode {
	case operation.StepCodeVMStartNoProvision, operation.StepCodeNodeUncordon:
		return health.Complete
	default:
		return true
	}
}

func classifyLifecycleStepFailure(command lifecycleCommandEvidence, commandErr error, completedSteps int) (string, string, string, string) {
	if command.Outcome == "UNKNOWN" || command.Outcome == "TIMED_OUT" || command.Outcome == "SIGNALED" || errors.Is(commandErr, context.Canceled) || errors.Is(commandErr, context.DeadlineExceeded) {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "LIFECYCLE_COMMAND_OUTCOME_UNKNOWN", "The lifecycle command outcome cannot be proven; preserve the cordon and inspect the durable Operation"
	}
	if command.Outcome == "START_ERROR" && completedSteps == 0 {
		return "FAILED", "MAY_HAVE_STARTED", "LIFECYCLE_COMMAND_START_FAILED", "The first lifecycle command could not start; no automatic remediation was attempted"
	}
	if !command.successfulExit() {
		return "PARTIAL", "MAY_HAVE_STARTED", "LIFECYCLE_COMMAND_FAILED", "A lifecycle command exited unsuccessfully or could not start after earlier durable steps; the environment was left unchanged by automatic compensation"
	}
	return "PARTIAL", "MAY_HAVE_STARTED", "LIFECYCLE_POSTCONDITION_FAILED", "The lifecycle step could not be durably completed"
}

func lifecycleKubectlEnvironment(vagrant vmstart.Environment) (kubectlmaintenance.Environment, error) {
	allowed := map[string]struct{}{"HOME": {}, "LANG": {}, "LC_ALL": {}, "LOGNAME": {}, "TMPDIR": {}, "USER": {}}
	result := make([]string, 0, len(allowed))
	seen := make(map[string]struct{}, len(allowed))
	for _, item := range vagrant {
		key, _, found := strings.Cut(item, "=")
		if !found {
			return nil, fmt.Errorf("invalid Vagrant environment entry")
		}
		if _, accepted := allowed[key]; !accepted {
			continue
		}
		if _, duplicate := seen[key]; duplicate {
			return nil, fmt.Errorf("duplicate kubectl environment key %q", key)
		}
		seen[key] = struct{}{}
		result = append(result, item)
	}
	sort.Strings(result)
	return kubectlmaintenance.Environment(result), nil
}

func lifecycleObservationError(err error) *Error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return applyError("UPMCTL_INTERRUPTED", err.Error(), "rerun only the explicitly supported recovery command after inspecting the Operation", 6)
	}
	return applyError("UPMCTL_VM_OBSERVE_FAILED", err.Error(), "restore complete read-only Vagrant, libvirt, SSH, and Kubernetes observation", 4)
}
