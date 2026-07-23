package app

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

// applyClusterPlan performs the cluster admission protocol up to the
// executor-release boundary. It durably records the exact intent and Claim,
// then classifies the operation BLOCKED because cluster step execution and
// full postcondition verification are still deliberately unreleased.
func (s *Service) applyClusterPlan(ctx context.Context, cwd, workspace, planID string, request ApplyRequest, clock func() time.Time) (ApplyResult, *Error) {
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
		return ApplyResult{}, applyError("UPMCTL_WORKSPACE_UNTRUSTED", "Cluster Apply requires a digest-bound Managed Environment", "repair or re-adopt the Managed Environment before Apply", 3)
	}
	initialPlan, appErr := readStoredPlan(initial.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if err := validateClusterApplyCapability(initialPlan); err != nil {
		return ApplyResult{}, err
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
	if err := validateClusterApplyCapability(candidate); err != nil {
		return ApplyResult{}, err
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_MISSING", "A valid human Approval is required before cluster Apply", "grant human Approval for this exact cluster Plan from the local controlling terminal", 3)
	}
	if err := approval.Validate(approved, candidate); err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", err.Error(), "inspect and replace the invalid cluster Plan/Approval lifecycle", 3)
	}
	operationID, err := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPLY_INVALID", err.Error(), "generate a new valid cluster Plan and Approval", 3)
	}
	opStore := operation.NewStore(deployment.Workspace)
	admissionStore := admission.NewStore(deployment.Workspace)
	if existing, found, existingErr := inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock()); found || existingErr != nil {
		if existingErr != nil {
			return ApplyResult{}, existingErr
		}
		return newApplyResult(request, requestedAt, dispositionForExisting(existing), existing), nil
	}
	if artifact, readErr := admissionStore.Read(candidate.PlanID); readErr == nil {
		if artifact.Revocation != nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "The Approval for this cluster Plan has been revoked", "generate a new Plan and obtain fresh human Approval", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", "The cluster Plan admission slot is already occupied", "inspect Approval and Operation state; do not replay Apply", 3)
	} else if !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair the immutable Admission store before Apply", 3)
	}
	if err := upmplan.ValidateTiming(candidate, clock()); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh cluster Plan", 3)
	}
	if expired, expiryErr := approved.Expired(clock()); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "The cluster Approval is no longer current", "generate a new cluster Plan and Approval", 3)
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return ApplyResult{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete for cluster Apply", "repair config validation findings and generate a new cluster Plan", 3)
	}
	observed, observeErr := s.observe(ctx, deployment, validation.Config)
	if observeErr != nil {
		return ApplyResult{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore read-only observation before cluster Apply", 4)
	}
	observedDigest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair observation before cluster Apply", 3)
	}
	managedDigest, err := managedStateDigest(deployment.StateFile)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "repair Managed Environment state and generate a new cluster Plan", 3)
	}
	if validation.Digest != candidate.Basis.ConfigDigest || managedDigest != candidate.Basis.ManagedStateDigest || observedDigest != candidate.Basis.ObservedStateDigest {
		return ApplyResult{}, &Error{Code: "UPMCTL_PLAN_BASIS_DRIFT", Message: "Config, Managed State, or observed-state basis changed after cluster planning", Details: map[string]any{"planConfigDigest": candidate.Basis.ConfigDigest, "currentConfigDigest": validation.Digest, "planManagedStateDigest": candidate.Basis.ManagedStateDigest, "currentManagedStateDigest": managedDigest, "planObservedStateDigest": candidate.Basis.ObservedStateDigest, "currentObservedStateDigest": observedDigest}, Remediation: "inspect the drift and generate a new cluster Plan", ExitCode: 3}
	}
	if _, appErr := s.verifyClusterAdmission(deployment, validation.Config, candidate, observed); appErr != nil {
		return ApplyResult{}, appErr
	}

	// Close the read-only admission race before consuming the one-shot Claim.
	finalDeployment, finalErr := s.DiscoverContext(cwd, deployment.Workspace)
	if finalErr != nil || finalDeployment.Workspace != deployment.Workspace || finalDeployment.EnvironmentID != candidate.EnvironmentID || !finalDeployment.Managed || finalDeployment.Trust != upmcontext.TrustManagedValid {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed during cluster Apply admission", "generate a new Plan after restoring stable state", 3)
	}
	finalPlan, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil || !reflect.DeepEqual(finalPlan, candidate) {
		return ApplyResult{}, applyError("UPMCTL_PLAN_INVALID", "cluster Plan changed during Apply admission", "do not execute; inspect immutable Plan storage", 3)
	}
	finalApproval, readErr := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if readErr != nil || !reflect.DeepEqual(finalApproval, approved) {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", "cluster Approval changed during Apply admission", "do not execute; inspect immutable Approval storage", 3)
	}
	if _, readErr := admissionStore.Read(candidate.PlanID); !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		if readErr == nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "cluster Approval was revoked or claimed during Apply admission", "inspect the Admission artifact", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair Admission state before cluster Apply", 3)
	}
	claimAt := clock().UTC()
	if err := upmplan.ValidateTiming(candidate, claimAt); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh cluster Plan", 3)
	}
	if expired, expiryErr := approved.Expired(claimAt); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "cluster Approval expired before Claim publication", "generate a new cluster Plan and Approval", 3)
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
		return ApplyResult{}, applyError("UPMCTL_CLAIM_INVALID", err.Error(), "do not execute; inspect cluster Plan and Approval bindings", 3)
	}
	intent, err := s.buildClusterOperationIntent(deployment, candidate, approved, claim, observed, request, lease.LockID, lease.Token, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "do not execute; inspect the closed cluster executor configuration", 3)
	}
	if _, err := opStore.Save(intent); err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_STORE_FAILED", err.Error(), "inspect the private cluster Operation store before retrying", 4)
	}
	return s.continueClusterApply(request, requestedAt, deployment.Workspace, candidate, approved, claim, intent, opStore, admissionStore, lease, clock)
}

func validateClusterApplyCapability(candidate upmplan.Plan) *Error {
	if err := upmplan.Validate(candidate); err != nil {
		return applyError("UPMCTL_PLAN_INVALID", err.Error(), "inspect or regenerate the immutable cluster Plan", 3)
	}
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return applyError("UPMCTL_PLAN_UNSUPPORTED", err.Error(), "generate a supported fixed-topology cluster Plan", 3)
	}
	if !clusterApprovalCandidate(candidate) {
		return applyError("UPMCTL_PLAN_UNSUPPORTED", "cluster Plan is not an actionable fixed-topology R3 Plan", "generate a supported cluster lifecycle Plan", 3)
	}
	return nil
}

func (s *Service) continueClusterApply(request ApplyRequest, requestedAt time.Time, workspace string, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, intent operation.Operation, store *operation.Store, admissionStore *admission.Store, lease *envlock.Lease, clock func() time.Time) (ApplyResult, *Error) {
	if _, err := admissionStore.Save(admission.ClaimArtifact(claim)); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "BLOCKED", "NOT_STARTED", "ADMISSION_CLAIM_FAILED", "Cluster Plan Claim could not be published; no Vagrant command was run", []string{"admission claim publication failed"}, clock)
	}
	artifact, err := admissionStore.Read(candidate.PlanID)
	if err != nil || artifact.Claim == nil || admission.ValidatePlanClaim(*artifact.Claim, approved, candidate) != nil || artifact.Claim.ClaimID != claim.ClaimID {
		return s.terminalAfterIntent(request, requestedAt, store, intent, nil, "FAILED", "NOT_STARTED", "ADMISSION_CLAIM_READBACK_FAILED", "Cluster Plan Claim did not pass strict readback; no Vagrant command was run", []string{"claim readback invalid"}, clock)
	}
	claim = *artifact.Claim
	if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.ClaimRecorded{Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt}); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}
	if err := lease.Validate(); err != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "BLOCKED", "NOT_STARTED", "ENVIRONMENT_LEASE_INVALID", "The environment lock identity changed before the unreleased cluster executor boundary", []string{"no Vagrant command was run"}, clock)
	}
	return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "BLOCKED", "NOT_STARTED", "UPMCTL_CLUSTER_EXECUTOR_NOT_RELEASED", "Cluster Operation admission is durable, but step execution and full verification are not released", []string{"inspect the Operation and Claim", "no Vagrant or Kubernetes mutation was run"}, clock)
}
