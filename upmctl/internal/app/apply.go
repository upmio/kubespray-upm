package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	upmdigest "github.com/upmio/kubespray-upm/upmctl/internal/digest"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

const (
	applyAPIVersion       = "upmctl.upm.io/v1alpha1"
	applyKind             = "ApplyResult"
	applyCreated          = "CREATED"
	applyInProgress       = "IN_PROGRESS"
	applyReusedTerminal   = "REUSED_TERMINAL"
	defaultExecuteTimeout = 30 * time.Minute
	defaultVerifyTimeout  = 10 * time.Minute
	vmStartStepID         = "start-worker-vm"
)

var ordinaryWorkerPattern = regexp.MustCompile(`^k8s-[3-8]$`)

// ApplyRequest contains request-scoped audit data. It deliberately contains
// no target, provider, command, environment, timeout, or force override.
type ApplyRequest struct {
	RequestID  string `json:"requestId"`
	CLIVersion string `json:"cliVersion"`
}

// ApplyResult is returned once a durable Operation exists. Disposition
// describes this invocation; the journal-derived Operation status describes
// the actual business result.
type ApplyResult struct {
	APIVersion  string               `json:"apiVersion"`
	Kind        string               `json:"kind"`
	RequestID   string               `json:"requestId"`
	RequestedAt string               `json:"requestedAt"`
	Disposition string               `json:"disposition"`
	Replayed    bool                 `json:"replayed"`
	Operation   operation.Inspection `json:"operation"`
}

// postconditionEvidence is a fail-closed extension point for the independent
// CNI/CriticalDaemonSet observer. nil is unknown, never healthy.
type postconditionEvidence struct {
	CNIHealthy                *bool
	CriticalDaemonSetsHealthy *bool
	Complete                  bool
	Codes                     []string
}

func unavailablePostconditionEvidence(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
	return postconditionEvidence{Codes: []string{"UPMCTL_CNI_OBSERVATION_UNAVAILABLE", "UPMCTL_DAEMONSET_OBSERVATION_UNAVAILABLE"}}
}

// ApplyPlan executes the one closed Phase 2b2b1 mutation. Every artifact
// relevant to admission is re-read under the environment lock. Once the
// Operation intent is durable this function returns an ApplyResult even when
// later protocol or environment steps fail.
func (s *Service) ApplyPlan(ctx context.Context, cwd, workspace, planID string, request ApplyRequest, clock func() time.Time) (ApplyResult, *Error) {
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
	// node.remove.recover is deliberately the only Apply path that can repair
	// a stale Managed State file digest after a terminal node.remove VM
	// boundary. It revalidates the snapshot and exact prior Operation before
	// publishing any allowlisted topology file.
	if initial.Trust != upmcontext.TrustManagedValid {
		// A node.remove publication can intentionally leave config.rb at its
		// reduced image while state.json still contains the old binding if the
		// process crashes between canonical file replacements. This is the one
		// narrow exception to the ordinary trust gate: it is reachable only for
		// an already-claimed RUNNING node.remove Operation with a matching active
		// publication manifest, and can only roll local files forward before the
		// normal read-only verification path runs.
		if result, handled, resumeErr := s.resumePendingUntrustedNodeRemovePublication(ctx, initial, planID, request, requestedAt, clock); handled {
			return result, resumeErr
		}
		if candidate, readErr := readStoredPlan(initial.Workspace, planID); readErr == nil && candidate.Action == upmplan.ActionNodeRemoveRecovery {
			return s.applyNodeRemoveRecoveryPlan(ctx, cwd, workspace, planID, request, clock)
		}
	}
	if !initial.Managed || initial.Trust != upmcontext.TrustManagedValid || initial.EnvironmentID == "" {
		return ApplyResult{}, applyError("UPMCTL_WORKSPACE_UNTRUSTED", "Apply requires a digest-bound Managed Environment", "repair or re-adopt the Managed Environment before Apply", 3)
	}
	// Lifecycle Plans have a dedicated closed workflow. Keep non-eligible
	// lifecycle Plans planning-only before taking a lock or creating any
	// control-state; an R3/service or unsupported topology must never inherit
	// the ordinary Worker executor merely because it has a schema-valid Plan.
	initialPlan, appErr := readStoredPlan(initial.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	// An ordinary node.remove may have already committed its four canonical
	// topology files. That intentionally changes the typed-config digest from
	// the immutable pre-remove Plan, so route only this action to its narrow
	// existing-Operation probe before applying the normal digest gate. Every
	// other action retains the established ordering and behavior.
	if initialPlan.Action == upmplan.ActionNodeRemove && environmentMutationCandidate(initialPlan) {
		return s.applyEnvironmentMutationPlan(ctx, cwd, workspace, planID, request, clock)
	}
	if appErr := validatePlanEnvironmentConfig(initial, initialPlan); appErr != nil {
		return ApplyResult{}, appErr
	}
	if initialPlan.Action == upmplan.ActionVMStop || initialPlan.Action == upmplan.ActionVMRestart {
		if !lifecycleExecutionCandidate(initialPlan) {
			return ApplyResult{}, planOnlyCapabilityError(initialPlan)
		}
		return s.applyLifecyclePlan(ctx, cwd, workspace, planID, request, clock)
	}
	if clusterApprovalCandidate(initialPlan) {
		return s.applyClusterPlan(ctx, cwd, workspace, planID, request, clock)
	}
	if environmentMutationCandidate(initialPlan) {
		return s.applyEnvironmentMutationPlan(ctx, cwd, workspace, planID, request, clock)
	}
	if appErr := planOnlyCapabilityError(initialPlan); appErr != nil {
		return ApplyResult{}, appErr
	}
	lease, err := envlock.Acquire(ctx, initial.Workspace, initial.EnvironmentID)
	if err != nil {
		code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
		if errors.Is(err, envlock.ErrBusy) {
			code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
		}
		return ApplyResult{}, applyError(code, err.Error(), "wait for the current environment operation to finish and inspect its Operation", exitCode)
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
	if appErr := planOnlyCapabilityError(candidate); appErr != nil {
		return ApplyResult{}, appErr
	}
	if err := validateApplyCapability(candidate); err != nil {
		return ApplyResult{}, err
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_MISSING", "A valid Approval is required before Apply", "grant human Approval for this exact Plan", 3)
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

	// The shared Admission slot must still be empty before doing read-only
	// observation or publishing intent. Revocation is a permanent blocker.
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
		return ApplyResult{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete for Apply", "repair config validation findings and generate a new Plan", 3)
	}
	observed, observeErr := s.observe(ctx, deployment, validation.Config)
	if observeErr != nil {
		return ApplyResult{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore read-only observation before Apply", 4)
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair observation before Apply", 3)
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "repair Managed Environment state and generate a new Plan", 3)
	}
	if validation.Digest != candidate.Basis.ConfigDigest || managedDigest != candidate.Basis.ManagedStateDigest || observedDigest != candidate.Basis.ObservedStateDigest {
		return ApplyResult{}, &Error{Code: "UPMCTL_PLAN_BASIS_DRIFT", Message: "Config, Managed State, or observed-state basis changed after planning", Details: map[string]any{"planId": candidate.PlanID}, Remediation: "inspect the drift and generate a new Plan", ExitCode: 3}
	}
	preTarget, ok := findMachine(observed, candidate.Target.Name)
	if !ok || !preTarget.Expected || !preTarget.Managed || preTarget.Role != "worker" || preTarget.Health != "STOPPED" || preTarget.Identity.LibvirtUUID == "" || !preTarget.Kubernetes.Present || preTarget.Identity.KubernetesNode != candidate.Target.Name || preTarget.Identity.KubernetesNodeUID == "" || preTarget.Network.InternalIP == "" {
		return ApplyResult{}, applyError("UPMCTL_TARGET_NOT_ELIGIBLE", "Apply requires one existing stopped ordinary Worker with stable VM and Node identities", "inspect the target and generate a new Plan after it is safely observable", 3)
	}

	// Close the observation race by re-reading all immutable/local bindings
	// immediately before constructing the Claim and intent.
	finalDeployment, finalErr := s.DiscoverContext(cwd, deployment.Workspace)
	if finalErr != nil || finalDeployment.Workspace != deployment.Workspace || finalDeployment.EnvironmentID != candidate.EnvironmentID {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Environment changed during Apply admission", "generate a new Plan after restoring stable state", 3)
	}
	finalPlan, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil || !reflect.DeepEqual(finalPlan, candidate) {
		return ApplyResult{}, applyError("UPMCTL_PLAN_INVALID", "Plan changed during Apply admission", "do not execute; inspect immutable Plan storage", 3)
	}
	finalApproval, readErr := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if readErr != nil || !reflect.DeepEqual(finalApproval, approved) {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", "Approval changed during Apply admission", "do not execute; inspect immutable Approval storage", 3)
	}
	if _, readErr := admission.NewStore(deployment.Workspace).Read(candidate.PlanID); !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		if readErr == nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "Approval was revoked or claimed during Apply admission", "inspect the Admission artifact", 3)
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
	intent, err := s.buildOperationIntent(deployment, candidate, approved, claim, observed, preTarget, request, lease, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not execute; inspect the closed executor configuration", 3)
	}
	if _, err := opStore.Save(intent); err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_STORE_FAILED", err.Error(), "inspect the private Operation store before retrying", 4)
	}

	return s.continueNewApply(ctx, cwd, deployment, validation.Config, candidate, approved, claim, intent, preTarget, request, requestedAt, lease, opStore, clock)
}

func (s *Service) continueNewApply(ctx context.Context, cwd string, deployment upmcontext.Deployment, config upmconfig.Config, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, intent operation.Operation, preTarget vm.Machine, request ApplyRequest, requestedAt time.Time, lease *envlock.Lease, store *operation.Store, clock func() time.Time) (ApplyResult, *Error) {
	admissionStore := admission.NewStore(deployment.Workspace)
	if _, err := admissionStore.Save(admission.ClaimArtifact(claim)); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "BLOCKED", "NOT_STARTED", "ADMISSION_CLAIM_FAILED", "Plan Claim could not be published; no external command was run", []string{"admission claim publication failed"}, clock)
	}
	artifact, err := admissionStore.Read(candidate.PlanID)
	if err != nil || artifact.Claim == nil || admission.ValidatePlanClaim(*artifact.Claim, approved, candidate) != nil || artifact.Claim.ClaimID != claim.ClaimID {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "FAILED", "NOT_STARTED", "ADMISSION_CLAIM_READBACK_FAILED", "Plan Claim did not pass strict readback; no external command was run", []string{"claim readback invalid"}, clock)
	}
	claim = *artifact.Claim
	if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.ClaimRecorded{Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt}); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}
	if err := lease.Validate(); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "ENVIRONMENT_LEASE_INVALID", "The environment lock identity changed before execution; no external command was run", []string{"environment lease validation failed"}, clock)
	}
	boundaryDeployment, boundaryErr := s.DiscoverContext(cwd, deployment.Workspace)
	if boundaryErr != nil || boundaryDeployment.Workspace != deployment.Workspace || boundaryDeployment.EnvironmentID != candidate.EnvironmentID || !boundaryDeployment.Managed || boundaryDeployment.Trust != upmcontext.TrustManagedValid {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "EXECUTION_BOUNDARY_DRIFT", "The managed workspace identity changed before execution; no external command was run", []string{"managed workspace revalidation failed"}, clock)
	}
	boundaryConfig := upmconfig.ParseFile(boundaryDeployment.ConfigFile)
	boundaryManagedDigest, boundaryManagedErr := managedStateDigest(boundaryDeployment.StateFile)
	if !boundaryConfig.Safe || !boundaryConfig.Valid || !boundaryConfig.Complete || boundaryConfig.Digest != candidate.Basis.ConfigDigest || boundaryManagedErr != nil || boundaryManagedDigest != candidate.Basis.ManagedStateDigest {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "EXECUTION_BOUNDARY_DRIFT", "Config or Managed State changed before execution; no external command was run", []string{"fresh local basis validation did not match the Plan"}, clock)
	}
	boundaryObserved, boundaryObserveErr := s.observe(ctx, boundaryDeployment, boundaryConfig.Config)
	boundaryObservedDigest, boundaryDigestErr := upmplan.ObservedDigest(boundaryObserved)
	boundaryTarget, boundaryTargetFound := findMachine(boundaryObserved, candidate.Target.Name)
	if boundaryObserveErr != nil || boundaryDigestErr != nil || boundaryObservedDigest != candidate.Basis.ObservedStateDigest || !boundaryTargetFound || !sameStoppedTargetIdentity(preTarget, boundaryTarget) || !observedStateSafe(boundaryObserved) {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "EXECUTION_BOUNDARY_DRIFT", "Plan basis or target identity changed before execution; no external command was run", []string{"fresh execution-boundary observation did not match the Plan"}, clock)
	}
	deployment, config, preTarget = boundaryDeployment, boundaryConfig.Config, boundaryTarget
	preDigest := boundaryObservedDigest
	preObservedAt := clock()
	if _, _, err := store.Append(intent.OperationID, 1, preObservedAt, observationPayload("PRE_EXECUTION", preTarget, preDigest, true, nil, nil, preObservedAt)); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}
	mutationEnv, mutationEnvErr := s.mutationEnv()
	if mutationEnvErr != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "MUTATION_ENVIRONMENT_INVALID", "The fixed mutation environment could not be established; no external command was run", []string{"mutation environment validation failed"}, clock)
	}
	stepStartedAt := clock()
	if _, _, err := store.Append(intent.OperationID, 1, stepStartedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: vmStartStepID, StepCode: operation.StepCodeVMStartNoProvision, StartedAt: stepStartedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}

	if err := lease.Validate(); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "ENVIRONMENT_LEASE_INVALID", "The environment lock identity changed at the command boundary; no external command was run", []string{"environment lease validation failed"}, clock)
	}
	commandResult, commandErr := s.vmStart.Execute(ctx, vmstart.Request{
		Action: vmstart.ActionVMStart, RiskLevel: vmstart.RiskR1, Provider: vmstart.Provider,
		Target: candidate.Target.Name, TargetRole: vmstart.RoleWorker, TargetExists: true,
		InitialState: vmstart.StateStopped, VagrantExecutable: s.vagrantExecutable,
		Workspace: deployment.Workspace, Environment: mutationEnv, Timeout: defaultExecuteTimeout,
	})
	if commandResult.Outcome != vmstart.OutcomeUnknown {
		stdoutDigest, _ := upmdigest.Sum(commandResult.Stdout)
		stderrDigest, _ := upmdigest.Sum(commandResult.Stderr)
		if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.CommandCompleted{
			Type: operation.PayloadCommandCompleted, StepID: vmStartStepID, Outcome: string(commandResult.Outcome), ExitCode: commandResult.ExitCode,
			StdoutDigest: stdoutDigest, StderrDigest: stderrDigest, StdoutBytes: len(commandResult.Stdout), StderrBytes: len(commandResult.Stderr),
			StdoutTruncated: commandResult.StdoutTruncated, StderrTruncated: commandResult.StderrTruncated,
			FinishedAt: clock().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
	}
	// UNKNOWN deliberately has no COMMAND_COMPLETED evidence. The operation
	// state machine therefore records an immediate conservative terminal and
	// leaves fresh observation to the explicit recovery attempt; publishing a
	// POST_EXECUTION event here would falsely imply a completed command.
	if commandResult.Outcome == vmstart.OutcomeUnknown {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "VM_START_OUTCOME_UNKNOWN", "The command outcome cannot be proven", []string{"explicit observation-only recovery required", "no command completion was recorded"}, clock)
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
	if s.postconditionTimeout > 0 {
		var cancelVerify context.CancelFunc
		verifyContext, cancelVerify = context.WithTimeout(ctx, s.postconditionTimeout)
		defer cancelVerify()
	}
	verifyDeadline := verifyNow().Add(s.postconditionTimeout)
	var postObserved vm.List
	var postTarget vm.Machine
	var postDigest string
	var health postconditionEvidence
	for {
		if err := lease.Validate(); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "The environment lock identity changed during postcondition verification", []string{"post-execution lease validation failed"}, clock)
		}
		postDeployment, postContextErr := s.DiscoverContext(cwd, deployment.Workspace)
		if postContextErr != nil || postDeployment.Workspace != deployment.Workspace || postDeployment.EnvironmentID != candidate.EnvironmentID || !postDeployment.Managed || postDeployment.Trust != upmcontext.TrustManagedValid {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_WORKSPACE_DRIFT", "The managed workspace identity changed after the external command", []string{"post-execution workspace revalidation failed"}, clock)
		}
		deployment = postDeployment
		postValidation := upmconfig.ParseFile(deployment.ConfigFile)
		if !postValidation.Safe || !postValidation.Valid || !postValidation.Complete || postValidation.Digest != candidate.Basis.ConfigDigest {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_CONFIG_DRIFT", "The locked configuration changed after the external command", []string{"post-execution configuration validation failed"}, clock)
		}
		config = postValidation.Config
		var observeErr error
		postObserved, observeErr = s.observe(verifyContext, deployment, config)
		if observeErr == nil {
			var digestErr error
			var found bool
			postDigest, digestErr = upmplan.ObservedDigest(postObserved)
			postTarget, found = findMachine(postObserved, candidate.Target.Name)
			if digestErr != nil || !found {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_OBSERVATION_INCOMPLETE", "The target final state could not be proven", []string{"target missing from post-execution observation"}, clock)
			}
			allowedDelta := allowedVMStartDelta(boundaryObserved, postObserved, candidate.Target.Name)
			if postconditionIdentityDrift(intent, preTarget, postTarget) || !allowedDelta {
				health = postconditionEvidence{Codes: []string{"UPMCTL_UNEXPECTED_ENVIRONMENT_DELTA"}}
				break
			}
			health = s.postcondition(verifyContext, deployment, config, postTarget)
			if !observedStateSafe(postObserved) {
				health.Complete = false
				health.Codes = append(health.Codes, "UPMCTL_POST_OBSERVATION_UNSAFE")
			}
			// Identity or environment drift is not a convergence condition. Stop
			// immediately so a later observation cannot hide a replaced VM/Node.
			if !commandResult.SuccessfulExit() || postconditionSatisfied(postTarget, health) {
				break
			}
		} else if !commandResult.SuccessfulExit() {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_OBSERVATION_FAILED", "The external command may have started, but final state could not be observed", []string{"post-execution observation unavailable"}, clock)
		}

		remaining := verifyDeadline.Sub(verifyNow())
		if s.postconditionTimeout <= 0 || remaining <= 0 {
			if observeErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POST_OBSERVATION_FAILED", "The target could not be observed before the bounded postcondition timeout", []string{"post-execution observation unavailable", "postcondition timeout reached"}, clock)
			}
			health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
			break
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			// The service-owned postcondition deadline is a bounded health
			// observation, not an interrupted mutation.  Preserve the
			// successful Vagrant receipt and classify the resulting Operation
			// as PARTIAL so callers can distinguish "still converging" from a
			// caller cancellation.  A parent-context cancellation/deadline
			// remains INTERRUPTED because the caller stopped the protocol.
			if s.postconditionTimeout > 0 && ctx.Err() == nil &&
				errors.Is(err, context.DeadlineExceeded) && verifyContext.Err() != nil {
				health.Codes = append(health.Codes, "UPMCTL_POSTCONDITION_TIMEOUT")
				break
			}
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "POSTCONDITION_WAIT_INTERRUPTED", "Postcondition verification was interrupted", []string{"bounded postcondition wait interrupted"}, clock)
		}
	}
	postObservedAt := clock()
	if _, _, err := store.Append(intent.OperationID, 1, postObservedAt, observationPayload("POST_EXECUTION", postTarget, postDigest, health.Complete, health.CNIHealthy, health.CriticalDaemonSetsHealthy, postObservedAt)); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}

	status, sideEffect, reason, message, evidence := classifyPostcondition(deployment, candidate, intent, preTarget, postTarget, health, commandResult, commandErr)
	return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, reason, message, evidence, clock)
}

// GetOperation performs strict offline reconstruction only. It never obtains
// an execution lock, re-observes infrastructure, or invokes a runner.
func (s *Service) GetOperation(cwd, workspace, operationID string, now time.Time) (operation.Inspection, *Error) {
	deployment, appErr := s.DiscoverContext(cwd, workspace)
	if appErr != nil {
		return operation.Inspection{}, appErr
	}
	if deployment.Workspace == "" {
		return operation.Inspection{}, workspaceNotFound(deployment)
	}
	inspection, err := operation.NewStore(deployment.Workspace).Inspect(operationID, now)
	if err != nil {
		code := "UPMCTL_OPERATION_INVALID"
		if errors.Is(err, operation.ErrOperationNotFound) {
			code = "UPMCTL_OPERATION_NOT_FOUND"
		}
		return operation.Inspection{}, applyError(code, err.Error(), "inspect the exact Operation ID and immutable store", 3)
	}
	if inspection.Operation.EnvironmentBinding.EnvironmentID != deployment.EnvironmentID {
		return operation.Inspection{}, applyError("UPMCTL_OPERATION_INVALID", "Operation is bound to a different Managed Environment", "query the Operation from its bound workspace", 3)
	}
	artifact, admissionErr := admission.NewStore(deployment.Workspace).Read(inspection.Operation.PlanBinding.PlanID)
	if admissionErr == nil && artifact.Claim != nil {
		inspection, err = operation.AttachClaim(inspection, *artifact.Claim)
		if err != nil {
			return operation.Inspection{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the immutable Operation and Claim bindings", 3)
		}
	} else if inspection.Journal.EntryCount != 0 && !(inspection.Terminal != nil && (inspection.Status == "BLOCKED" || inspection.Status == "FAILED" || inspection.Status == "CANCELLED") && inspection.SideEffectState == "NOT_STARTED" && inspection.Claim == nil) {
		return operation.Inspection{}, applyError("UPMCTL_OPERATION_INVALID", "Operation journal exists without its exact Plan Claim", "do not replay; inspect Admission and Operation storage", 3)
	} else if admissionErr != nil && !errors.Is(admissionErr, admission.ErrAdmissionNotFound) {
		return operation.Inspection{}, applyError("UPMCTL_OPERATION_INVALID", admissionErr.Error(), "repair immutable Admission storage", 3)
	}
	return inspection, nil
}

func validateApplyRequest(request ApplyRequest) *Error {
	if strings.TrimSpace(request.RequestID) == "" || len(request.RequestID) > 128 || strings.TrimSpace(request.CLIVersion) == "" || len(request.CLIVersion) > 128 {
		return applyError("UPMCTL_USAGE", "Apply requires bounded requestId and cliVersion audit fields", "invoke Apply through the supported CLI", 2)
	}
	return nil
}

func validateApplyCapability(candidate upmplan.Plan) *Error {
	if err := upmplan.Validate(candidate); err != nil {
		return applyError("UPMCTL_PLAN_INVALID", err.Error(), "inspect or regenerate the immutable Plan", 3)
	}
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return applyError("UPMCTL_PLAN_UNSUPPORTED", err.Error(), "generate a supported vm.start Plan", 3)
	}
	if candidate.Action != upmplan.ActionVMStart || candidate.Disposition != upmplan.DispositionActionRequired || candidate.RiskLevel != "R1" || !ordinaryWorkerPattern.MatchString(candidate.Target.Name) || candidate.ApprovalScope != "vm.start:"+candidate.Target.Name {
		return applyError("UPMCTL_CAPABILITY_UNAVAILABLE", "Phase 2b2b1 Apply supports only R1 vm.start for ordinary Workers k8s-3 through k8s-8", "use read-only planning for unsupported targets or actions", 3)
	}
	return nil
}

func (s *Service) buildOperationIntent(deployment upmcontext.Deployment, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, observed vm.List, target vm.Machine, request ApplyRequest, lease *envlock.Lease, createdAt time.Time) (operation.Operation, error) {
	if s.vmStart == nil || s.vagrantExecutable == "" {
		return operation.Operation{}, fmt.Errorf("absolute Vagrant executable is unavailable")
	}
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil {
		return operation.Operation{}, err
	}
	executableDigest, err := upmdigest.Sum(s.vagrantExecutable)
	if err != nil {
		return operation.Operation{}, err
	}
	workingDirectoryDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil {
		return operation.Operation{}, err
	}
	baseline, err := operation.NewBaselineSnapshot(observed, target.Name)
	if err != nil {
		return operation.Operation{}, err
	}
	nodeName, nodeUID := target.Identity.KubernetesNode, target.Identity.KubernetesNodeUID
	return operation.NewIntent(operation.Operation{
		OperationID: claim.OperationID, CreatedAt: createdAt.Format(time.RFC3339Nano), RequestID: request.RequestID, CLIVersion: request.CLIVersion,
		PlanBinding:        operation.PlanBinding{PlanID: candidate.PlanID, PlanDigest: candidate.PlanDigest},
		ApprovalBinding:    operation.ApprovalBinding{ApprovalID: approved.ApprovalID, ApprovalDigest: approved.ApprovalDigest},
		ClaimBinding:       operation.ClaimBinding{ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt},
		EnvironmentBinding: operation.EnvironmentBinding{EnvironmentID: deployment.EnvironmentID, WorkspaceDigest: workspaceDigest, ManagedEnvironmentDigest: candidate.Basis.ManagedStateDigest},
		Scope:              candidate.ApprovalScope, Target: operation.Target{Name: target.Name, VagrantMachine: target.Name, LibvirtUUID: strings.ToLower(target.Identity.LibvirtUUID), KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: target.Network.InternalIP}, Basis: candidate.Basis, Baseline: baseline,
		Fencing:  operation.Fencing{LockID: lease.LockID, Token: lease.Token},
		Executor: operation.Executor{ExecutablePathDigest: executableDigest, Arguments: []string{"up", target.Name, "--provider=libvirt", "--no-provision"}, WorkingDirectoryDigest: workingDirectoryDigest, ExecutionTimeoutSeconds: int(defaultExecuteTimeout.Seconds()), PostconditionTimeoutSeconds: int(defaultVerifyTimeout.Seconds())},
	})
}

func inspectExistingApply(opStore *operation.Store, admissionStore *admission.Store, candidate upmplan.Plan, approved approval.Approval, operationID string, checkedAt time.Time) (operation.Inspection, bool, *Error) {
	inspection, err := opStore.Inspect(operationID, checkedAt)
	if errors.Is(err, operation.ErrOperationNotFound) {
		return operation.Inspection{}, false, nil
	}
	if err != nil {
		return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay; inspect immutable Operation storage", 3)
	}
	if inspection.Operation.PlanBinding.PlanID != candidate.PlanID || inspection.Operation.PlanBinding.PlanDigest != candidate.PlanDigest || inspection.Operation.ApprovalBinding.ApprovalID != approved.ApprovalID || inspection.Operation.ApprovalBinding.ApprovalDigest != approved.ApprovalDigest {
		return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", "Existing Operation does not match the Plan and Approval", "do not replay or remove control state", 3)
	}
	artifact, admissionErr := admissionStore.Read(candidate.PlanID)
	if admissionErr == nil && artifact.Claim != nil {
		if admission.ValidatePlanClaim(*artifact.Claim, approved, candidate) != nil {
			return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", "Existing Claim is invalid", "do not replay; inspect Admission state", 3)
		}
		inspection, err = operation.AttachClaim(inspection, *artifact.Claim)
		if err != nil {
			return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay; inspect Operation and Claim bindings", 3)
		}
		return inspection, true, nil
	}
	if admissionErr == nil {
		return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", "Existing Operation conflicts with a Revocation", "do not replay; inspect Admission state", 3)
	}
	if !errors.Is(admissionErr, admission.ErrAdmissionNotFound) {
		return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", "Existing Operation has incomplete or inconsistent admission state", "do not replay; inspect the crash boundary", 3)
	}
	if inspection.Terminal != nil && (inspection.Status == "BLOCKED" || inspection.Status == "FAILED" || inspection.Status == "CANCELLED") && inspection.SideEffectState == "NOT_STARTED" {
		return inspection, true, nil
	}
	if inspection.Journal.EntryCount != 0 {
		return operation.Inspection{}, false, applyError("UPMCTL_OPERATION_INVALID", "Existing Operation has journal state without its exact Claim", "do not replay; inspect the crash boundary", 3)
	}
	// A durable intent without Claim is intentionally returned as in-progress.
	// It is never automatically replayed because its exact preconstructed Claim
	// cannot be inferred from mutable process state.
	return inspection, true, nil
}

func dispositionForExisting(inspection operation.Inspection) string {
	if inspection.Terminal != nil {
		return applyReusedTerminal
	}
	return applyInProgress
}

func newApplyResult(request ApplyRequest, requestedAt time.Time, disposition string, inspection operation.Inspection) ApplyResult {
	return ApplyResult{APIVersion: applyAPIVersion, Kind: applyKind, RequestID: request.RequestID, RequestedAt: requestedAt.Format(time.RFC3339Nano), Disposition: disposition, Replayed: false, Operation: inspection}
}

func (s *Service) terminalAfterIntent(request ApplyRequest, requestedAt time.Time, store *operation.Store, intent operation.Operation, claim *admission.PlanClaim, status, sideEffect, reason, message string, evidence []string, clock func() time.Time) (ApplyResult, *Error) {
	terminalAt := clock()
	attempt := 1
	if existing, inspectErr := store.Inspect(intent.OperationID, terminalAt); inspectErr == nil {
		attempt = currentAttempt(existing)
	}
	_, _, appendErr := store.Append(intent.OperationID, attempt, terminalAt, operation.OperationTerminal{Type: operation.PayloadOperationTerminal, Status: status, SideEffectState: sideEffect, ReasonCode: reason, Message: message, CompletedAt: terminalAt.UTC().Format(time.RFC3339Nano), Evidence: boundedEvidence(evidence)})
	inspection, inspectErr := store.Inspect(intent.OperationID, clock())
	if inspectErr != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", inspectErr.Error(), "do not replay; inspect the durable Operation store", 70)
	}
	if claim != nil {
		attached, attachErr := operation.AttachClaim(inspection, *claim)
		if attachErr != nil {
			return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", attachErr.Error(), "do not replay; inspect Operation and Claim bindings", 70)
		}
		inspection = attached
	}
	result := newApplyResult(request, requestedAt, applyCreated, inspection)
	if appendErr != nil {
		return result, &Error{Code: "UPMCTL_OPERATION_JOURNAL_FAILED", Message: appendErr.Error(), Details: map[string]any{"operationId": intent.OperationID}, Remediation: "do not replay Apply; inspect the existing Operation", ExitCode: 70}
	}
	return result, nil
}

func existingAfterJournalFailure(request ApplyRequest, requestedAt time.Time, store *operation.Store, claim admission.PlanClaim, checkedAt time.Time, journalErr error) (ApplyResult, *Error) {
	inspection, err := store.Inspect(claim.OperationID, checkedAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay; inspect the durable Operation store", 70)
	}
	inspection, err = operation.AttachClaim(inspection, claim)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not replay; inspect Operation and Claim bindings", 70)
	}
	return newApplyResult(request, requestedAt, applyCreated, inspection), &Error{Code: "UPMCTL_OPERATION_JOURNAL_FAILED", Message: journalErr.Error(), Details: map[string]any{"operationId": claim.OperationID}, Remediation: "do not replay Apply; inspect the existing Operation", ExitCode: 70}
}

// publicationPendingAfterIntent intentionally leaves the recovery Operation
// non-terminal. The external command receipt is already durable and the
// active publication manifest makes the only permitted retry a local
// roll-forward; terminalizing here would make that safe continuation
// unreachable and tempt an unsafe command replay.
func publicationPendingAfterIntent(request ApplyRequest, requestedAt time.Time, store *operation.Store, claim admission.PlanClaim, checkedAt time.Time, publicationErr error) (ApplyResult, *Error) {
	inspection, err := store.Inspect(claim.OperationID, checkedAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the durable recovery Operation and publication manifest", 70)
	}
	inspection, err = operation.AttachClaim(inspection, claim)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect exact Claim and recovery Operation bindings", 70)
	}
	result := newApplyResult(request, requestedAt, applyCreated, inspection)
	if inspection.Terminal != nil || inspection.Status != "RUNNING" {
		return result, applyError("UPMCTL_RECOVERY_PUBLICATION_INVALID", publicationErr.Error(), "do not replay any external command; inspect the publication manifest", 70)
	}
	return result, nil
}

func observationPayload(phase string, machine vm.Machine, observedDigest string, complete bool, cni, daemons *bool, observedAt time.Time) operation.ObservationRecorded {
	var uuid, nodeUID, internalIP, bootID *string
	if machine.Identity.LibvirtUUID != "" {
		value := strings.ToLower(machine.Identity.LibvirtUUID)
		uuid = &value
	}
	if machine.Identity.KubernetesNodeUID != "" {
		value := machine.Identity.KubernetesNodeUID
		nodeUID = &value
	}
	if machine.Network.InternalIP != "" {
		value := machine.Network.InternalIP
		internalIP = &value
	}
	if machine.Kubernetes.BootID != "" {
		value := machine.Kubernetes.BootID
		bootID = &value
	}
	nodeReady := machine.Kubernetes.Ready
	nodeUnschedulable := machine.Kubernetes.Unschedulable
	return operation.ObservationRecorded{Type: operation.PayloadObservation, Phase: phase, ObservedAt: observedAt.UTC().Format(time.RFC3339Nano), ObservedStateDigest: observedDigest, ObservationComplete: complete,
		Target: operation.TargetObservation{Name: machine.Name, Health: normalizedHealth(machine.Health), VagrantState: nonempty(machine.VagrantState, "unknown"), LibvirtState: nonempty(machine.LibvirtState, "unknown"), SSHState: normalizedSSH(machine.Network.SSHState), KubernetesState: normalizedKubernetes(machine), NodeReady: &nodeReady, CNIHealthy: cni, CriticalDaemonSetsHealthy: daemons, LibvirtUUID: uuid, KubernetesNodeUID: nodeUID, InternalIP: internalIP, NodeUnschedulable: &nodeUnschedulable, BootID: bootID}}
}

func classifyPostcondition(deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, before, after vm.Machine, health postconditionEvidence, command vmstart.Result, commandErr error) (string, string, string, string, []string) {
	evidence := append([]string{}, health.Codes...)
	managedDigest, managedErr := managedStateDigest(deployment.StateFile)
	config := upmconfig.ParseFile(deployment.ConfigFile)
	if managedErr != nil || !config.Safe || !config.Valid || config.Digest != candidate.Basis.ConfigDigest || managedDigest != candidate.Basis.ManagedStateDigest {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "POST_BASIS_DRIFT", "Environment basis changed after the external command", append(evidence, "config or managed-state basis changed")
	}
	if command.Outcome == vmstart.OutcomeUnknown || command.Outcome == vmstart.OutcomeTimedOut || command.Outcome == vmstart.OutcomeSignaled || errors.Is(commandErr, context.Canceled) || errors.Is(commandErr, context.DeadlineExceeded) {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "VM_START_OUTCOME_UNKNOWN", "The command outcome cannot be proven even if the target now appears healthy", append(evidence, "explicit recovery observation required")
	}
	if command.Outcome == vmstart.OutcomeStartError {
		if after.Health == "STOPPED" {
			return "FAILED", "NOT_STARTED", "VM_START_NOT_STARTED", "The Vagrant process did not start and the original VM remains stopped", append(evidence, "no target side effect observed")
		}
		return "PARTIAL", "MAY_HAVE_STARTED", "VM_STATE_CHANGED_EXTERNALLY", "The Vagrant process did not start, but the target state changed concurrently", append(evidence, "manual investigation required")
	}
	if command.Outcome != vmstart.OutcomeExited || command.ExitCode == nil {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "VM_START_OUTCOME_INVALID", "The command result is not a valid completed execution", append(evidence, "explicit recovery observation required")
	}
	if *command.ExitCode != 0 {
		if after.Health == "STOPPED" {
			return "FAILED", "NOT_STARTED", "VM_START_COMMAND_FAILED", "Vagrant exited nonzero and the original VM remains stopped", append(evidence, "nonzero vagrant exit")
		}
		return "PARTIAL", "MAY_HAVE_STARTED", "VM_START_COMMAND_PARTIAL", "Vagrant exited nonzero but the target no longer appears stopped", append(evidence, "nonzero vagrant exit with changed target state")
	}
	if !strings.EqualFold(after.Identity.LibvirtUUID, intent.Target.LibvirtUUID) || after.Identity.KubernetesNodeUID != *intent.Target.KubernetesNodeUID || after.Identity.KubernetesNode != *intent.Target.KubernetesNodeName {
		return "PARTIAL", "MAY_HAVE_STARTED", "TARGET_IDENTITY_DRIFT", "VM or Kubernetes Node identity changed after start", append(evidence, "target identity mismatch")
	}
	if after.Network.InternalIP == "" || after.Network.InternalIP != before.Network.InternalIP {
		return "PARTIAL", "MAY_HAVE_STARTED", "TARGET_NETWORK_IDENTITY_DRIFT", "Kubernetes Node InternalIP changed or became unavailable after start", append(evidence, "target InternalIP mismatch")
	}
	if after.Kubernetes.Unschedulable != before.Kubernetes.Unschedulable {
		return "PARTIAL", "STARTED", "CORDON_STATE_DRIFT", "Kubernetes Node schedulability changed unexpectedly", append(evidence, "cordon state changed")
	}
	if after.Health == "STOPPED" && strings.Contains(strings.ToLower(after.VagrantState), "poweroff") && strings.Contains(strings.ToLower(after.LibvirtState), "shut") {
		return "FAILED", "NOT_STARTED", "VM_START_DID_NOT_CONVERGE", "The original VM is still stopped after the successful Vagrant process exit", append(evidence, "target observed stopped")
	}
	cniHealthy := health.CNIHealthy != nil && *health.CNIHealthy
	daemonsHealthy := health.CriticalDaemonSetsHealthy != nil && *health.CriticalDaemonSetsHealthy
	fullyHealthy := after.Health == "RUNNING_HEALTHY" && after.VagrantState == "running" && after.LibvirtState == "running" && after.Network.SSHState == "reachable" && after.Kubernetes.Present && after.Kubernetes.Ready && cniHealthy && daemonsHealthy && health.Complete
	if fullyHealthy {
		return "SUCCEEDED", "STARTED", "VM_START_SUCCEEDED", "The original Worker VM and Node passed all start postconditions", append(evidence, "vm ssh node cni and daemonsets healthy")
	}
	return "PARTIAL", "STARTED", "VM_START_POSTCONDITION_FAILED", "The VM may be running, but one or more health postconditions are not satisfied", append(evidence, "no automatic stop restart provision or uncordon was attempted")
}

func postconditionIdentityDrift(intent operation.Operation, before, after vm.Machine) bool {
	return !strings.EqualFold(after.Identity.LibvirtUUID, intent.Target.LibvirtUUID) ||
		intent.Target.KubernetesNodeName == nil || after.Identity.KubernetesNode != *intent.Target.KubernetesNodeName ||
		intent.Target.KubernetesNodeUID == nil || after.Identity.KubernetesNodeUID != *intent.Target.KubernetesNodeUID ||
		after.Network.InternalIP == "" || after.Network.InternalIP != before.Network.InternalIP ||
		after.Kubernetes.Unschedulable != before.Kubernetes.Unschedulable
}

func postconditionSatisfied(after vm.Machine, health postconditionEvidence) bool {
	cniHealthy := health.CNIHealthy != nil && *health.CNIHealthy
	daemonsHealthy := health.CriticalDaemonSetsHealthy != nil && *health.CriticalDaemonSetsHealthy
	return after.Health == "RUNNING_HEALTHY" && after.VagrantState == "running" && after.LibvirtState == "running" &&
		after.Network.SSHState == "reachable" && after.Kubernetes.Present && after.Kubernetes.Ready &&
		cniHealthy && daemonsHealthy && health.Complete
}

func findMachine(list vm.List, name string) (vm.Machine, bool) {
	for _, machine := range list.Machines {
		if machine.Name == name {
			return machine, true
		}
	}
	return vm.Machine{}, false
}

func allowedVMStartDelta(before, after vm.List, target string) bool {
	if before.Workspace != after.Workspace || !reflect.DeepEqual(before.Sources, after.Sources) || len(before.Machines) != len(after.Machines) {
		return false
	}
	afterByName := make(map[string]vm.Machine, len(after.Machines))
	for _, machine := range after.Machines {
		afterByName[machine.Name] = machine
	}
	for _, original := range before.Machines {
		current, ok := afterByName[original.Name]
		if !ok {
			return false
		}
		if original.Name != target {
			if !reflect.DeepEqual(original, current) {
				return false
			}
			continue
		}
		if original.Name != current.Name || original.Index != current.Index || original.Expected != current.Expected || original.Managed != current.Managed || original.Role != current.Role || !reflect.DeepEqual(original.Identity, current.Identity) || original.Network.InternalIP != current.Network.InternalIP || !allowedSSHEndpointTransition(original.Network, current.Network) || !reflect.DeepEqual(original.Resources, current.Resources) || original.Kubernetes.UID != current.Kubernetes.UID || original.Kubernetes.InternalIP != current.Kubernetes.InternalIP || original.Kubernetes.Unschedulable != current.Kubernetes.Unschedulable {
			return false
		}
	}
	return true
}

// allowedSSHEndpointTransition permits a stopped VM whose SSH endpoint could
// not be observed to acquire the configured endpoint after Vagrant starts it.
// Once an endpoint was observed, changing it is an identity drift and remains
// forbidden. Incomplete endpoint pairs are never treated as a valid identity.
func allowedSSHEndpointTransition(before, after vm.Network) bool {
	beforeConfigured := before.SSHHost != "" && before.SSHPort > 0
	afterConfigured := after.SSHHost != "" && after.SSHPort > 0
	beforeEmpty := before.SSHHost == "" && before.SSHPort == 0
	afterEmpty := after.SSHHost == "" && after.SSHPort == 0
	if beforeEmpty {
		return afterEmpty || afterConfigured
	}
	return beforeConfigured && afterConfigured && before.SSHHost == after.SSHHost && before.SSHPort == after.SSHPort
}

func sameStoppedTargetIdentity(before, current vm.Machine) bool {
	return before.Name == current.Name && before.Index == current.Index && before.Expected == current.Expected && before.Managed == current.Managed && before.Role == current.Role && current.Role == "worker" && current.Health == "STOPPED" && reflect.DeepEqual(before.Identity, current.Identity) && before.Network.InternalIP == current.Network.InternalIP && before.Network.SSHHost == current.Network.SSHHost && before.Network.SSHPort == current.Network.SSHPort && reflect.DeepEqual(before.Resources, current.Resources) && before.Kubernetes.UID == current.Kubernetes.UID && before.Kubernetes.InternalIP == current.Kubernetes.InternalIP && before.Kubernetes.Unschedulable == current.Kubernetes.Unschedulable
}

func hostMutationEnvironment() (vmstart.Environment, error) {
	account, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil || account.HomeDir == "" || account.Username == "" {
		return nil, fmt.Errorf("resolve effective local account for mutation environment")
	}
	home, err := canonicalRealDirectory(account.HomeDir)
	if err != nil {
		return nil, fmt.Errorf("validate account home: %w", err)
	}
	vagrantHome, err := canonicalRealDirectory(filepath.Join(home, ".vagrant.d"))
	if err != nil {
		return nil, fmt.Errorf("validate fixed Vagrant home: %w", err)
	}
	temporary, err := canonicalRealDirectory("/tmp")
	if err != nil {
		return nil, fmt.Errorf("validate fixed temporary directory: %w", err)
	}
	return vmstart.Environment{
		"HOME=" + home,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"LIBVIRT_DEFAULT_URI=qemu:///system",
		"LOGNAME=" + account.Username,
		"PATH=" + runner.TrustedMutationPath,
		"TMPDIR=" + temporary,
		"USER=" + account.Username,
		"VAGRANT_HOME=" + vagrantHome,
	}, nil
}

func canonicalRealDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(absolute)
	info, err := os.Lstat(clean)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%q is not a real directory", clean)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || filepath.Clean(resolved) != clean {
		return "", fmt.Errorf("%q is not canonical", clean)
	}
	return clean, nil
}

func boundedEvidence(values []string) []string {
	if len(values) > 64 {
		values = values[:64]
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if len(value) > 512 {
			value = value[:512]
		}
		result = append(result, value)
	}
	return result
}

func normalizedHealth(value string) string {
	switch value {
	case "RUNNING_HEALTHY", "RUNNING_DEGRADED", "STOPPED", "MISSING", "INCONSISTENT":
		return value
	default:
		return "UNKNOWN"
	}
}
func normalizedSSH(value string) string {
	switch value {
	case "reachable", "unavailable", "not-applicable":
		return value
	default:
		return "unknown"
	}
}
func normalizedKubernetes(machine vm.Machine) string {
	if !machine.Kubernetes.Present {
		return "missing"
	}
	if machine.Kubernetes.Ready {
		return "ready"
	}
	switch machine.Kubernetes.State {
	case "unavailable":
		return "unavailable"
	case "unknown":
		return "unknown"
	default:
		return "not-ready"
	}
}
func nonempty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func applyError(code, message, remediation string, exitCode int) *Error {
	return &Error{Code: code, Message: message, Remediation: remediation, ExitCode: exitCode}
}
