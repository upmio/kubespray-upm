package app

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

// resumePendingUntrustedNodeRemovePublication is the only exception to the
// ManagedValid admission gate. A node.remove can be interrupted after its
// durable VM-destroy receipt and after one of the four local topology files
// has been replaced. The publication manifest is the authority for that
// precise before/after vector; this method does not create a Claim or invoke a
// Vagrant, Ansible, or kubectl mutation executor.
//
// Returning handled=false deliberately leaves all other untrusted workspaces
// on the normal UPMCTL_WORKSPACE_UNTRUSTED path.
func (s *Service) resumePendingUntrustedNodeRemovePublication(ctx context.Context, initial upmcontext.Deployment, planID string, request ApplyRequest, requestedAt time.Time, clock func() time.Time) (ApplyResult, bool, *Error) {
	if initial.Workspace == "" || initial.Trust != upmcontext.TrustInvalid {
		return ApplyResult{}, false, nil
	}

	candidate, planErr := readStoredPlan(initial.Workspace, planID)
	if planErr != nil || candidate.Action != upmplan.ActionNodeRemove {
		return ApplyResult{}, false, nil
	}
	if err := validateEnvironmentMutationCapability(candidate); err != nil {
		return ApplyResult{}, false, nil
	}

	approvalStore := approval.NewStore(initial.Workspace)
	approved, approvalErr := approvalStore.ReadByPlan(candidate.PlanID)
	if approvalErr != nil {
		return ApplyResult{}, false, nil
	}
	if approvalErr := approval.Validate(approved, candidate); approvalErr != nil {
		return ApplyResult{}, false, nil
	}
	operationID, deriveErr := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if deriveErr != nil {
		return ApplyResult{}, false, nil
	}
	transactionID, publicationOperationID, identityErr := nodeTopologyPublicationIdentity(candidate, operation.Operation{OperationID: operationID})
	if identityErr != nil {
		return ApplyResult{}, false, nil
	}
	publicationStore := noderecovery.NewPublicationStore(initial.Workspace)
	prepared, preparedErr := publicationStore.Prepared(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name)
	if preparedErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(preparedErr.Error())
	}
	if !prepared {
		// Do not issue a lock/fencing token merely to diagnose an unrelated
		// untrusted workspace. The ordinary Managed Environment trust gate is
		// responsible for every case without an exact publication manifest.
		return ApplyResult{}, false, nil
	}
	stateStore := managedenv.NewStore(initial.Workspace)
	state, err := stateStore.Read()
	if err != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("Managed State is not structurally valid for the exact active publication")
	}
	if candidate.EnvironmentID != state.EnvironmentID {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("Plan and structurally valid Managed State do not name the same Environment")
	}
	if err := validateNodeRemovePublicationStableBindings(initial.Workspace, state); err != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(err.Error())
	}

	opStore := operation.NewStore(initial.Workspace)
	admissionStore := admission.NewStore(initial.Workspace)
	existing, found, existingErr := inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock())
	if existingErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(existingErr.Message)
	}
	if !found || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || existing.Operation.Action != operation.ActionNodeRemove || existing.Operation.EnvironmentBinding.EnvironmentID != candidate.EnvironmentID || existing.Operation.Target.Name != candidate.Target.Name {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("no exact RUNNING node.remove Operation and Claim bind the active publication")
	}
	if progress, eligible := deriveNodeRemovePublicationProgress(existing); !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("the claimed node.remove Operation has no exact durable successful destroy boundary")
	}
	if _, found, inspectErr := publicationStore.InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: existing.Operation.Fencing.LockID, Token: existing.Operation.Fencing.Token}); inspectErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(inspectErr.Error())
	} else if !found {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("the exact node.remove publication disappeared during immutable binding validation")
	}

	lease, lockErr := envlock.Acquire(ctx, initial.Workspace, candidate.EnvironmentID)
	if lockErr != nil {
		code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
		if errors.Is(lockErr, envlock.ErrBusy) {
			code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
		}
		return ApplyResult{}, true, applyError(code, lockErr.Error(), "wait for the pending node.remove publication lock to become available", exitCode)
	}
	defer lease.Release()

	lockedState, stateErr := stateStore.Read()
	if stateErr != nil || lockedState.EnvironmentID != candidate.EnvironmentID || lockedState.Workspace != lease.Workspace {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed State identity changed while acquiring the pending node.remove publication lock", "do not replay; inspect the publication manifest and regenerate a Plan only after resolving drift", 3)
	}
	if err := validateNodeRemovePublicationStableBindings(lease.Workspace, lockedState); err != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(err.Error())
	}
	locked, contextErr := s.DiscoverContext("", lease.Workspace)
	if contextErr != nil || locked.Workspace != lease.Workspace {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "workspace identity changed while acquiring the pending node.remove publication lock", "do not replay; inspect the active publication manifest", 3)
	}
	lockedPlan, lockedPlanErr := readStoredPlan(lease.Workspace, planID)
	if lockedPlanErr != nil || !reflect.DeepEqual(lockedPlan, candidate) {
		return ApplyResult{}, true, applyError("UPMCTL_PLAN_INVALID", "node.remove Plan changed while acquiring the pending publication lock", "do not replay; inspect immutable Plan storage", 3)
	}
	lockedApproval, lockedApprovalErr := approvalStore.ReadByPlan(candidate.PlanID)
	if lockedApprovalErr != nil || !reflect.DeepEqual(lockedApproval, approved) {
		return ApplyResult{}, true, applyError("UPMCTL_APPROVAL_INVALID", "node.remove Approval changed while acquiring the pending publication lock", "do not replay; inspect immutable Approval storage", 3)
	}

	opStore = operation.NewStore(lease.Workspace)
	admissionStore = admission.NewStore(lease.Workspace)
	existing, found, existingErr = inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock())
	if existingErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(existingErr.Message)
	}
	if !found || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || existing.Operation.Action != operation.ActionNodeRemove || existing.Operation.EnvironmentBinding.EnvironmentID != candidate.EnvironmentID || existing.Operation.Target.Name != candidate.Target.Name {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("no exact RUNNING node.remove Operation and Claim bind the pending publication")
	}
	_, found, inspectErr := noderecovery.NewPublicationStore(lease.Workspace).InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: existing.Operation.Fencing.LockID, Token: existing.Operation.Fencing.Token})
	if inspectErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(inspectErr.Error())
	}
	if !found {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("the exact node.remove publication disappeared while acquiring the Environment lock")
	}
	// Context trust is intentionally coarser than the four-file publication
	// vector: inventory-only ACTIVE remains MANAGED_VALID, while config.rb or
	// state.json transitions can make it INVALID until all artifacts converge.
	// InspectNodeRemove has already proven that every canonical file is exactly
	// a manifest before/after image, and stateStore.Read has proven the state
	// identity. Therefore accept only those two expected trust projections and
	// reject every unrelated/legacy context before any local roll-forward.
	if !exactNodeRemovePublicationContext(locked, candidate.EnvironmentID) {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "the exact node.remove publication does not explain the current Managed Environment context", "do not replay; inspect the four-file publication and Managed State binding", 3)
	}
	if err := lease.Validate(); err != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; inspect the pending publication lock and manifest", 6)
	}

	// This is intentionally the ordinary node.remove continuation, not the
	// broader recovery dispatcher.  The untrusted entry is permitted to repair
	// only this exact four-file publication and journal suffix.
	result, handled, resumeErr := s.resumeOrdinaryNodeRemovePublication(ctx, candidate, existing, lease, request, requestedAt, clock)
	if !handled {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError("no exact active node.remove publication manifest binds the RUNNING Operation")
	}
	return result, true, resumeErr
}

// resumeCommittedManagedNodeRemovePublication is the ManagedValid half of the
// same narrow continuation. A completed four-file vector makes config.rb and
// the typed config intentionally differ from the immutable pre-remove Plan,
// so this probe must run before the ordinary typed-config digest check. It is
// intentionally limited to an exact claimed RUNNING node.remove Operation and
// never opens generic environment or operation resume behavior.
func (s *Service) resumeCommittedManagedNodeRemovePublication(ctx context.Context, initial upmcontext.Deployment, candidate upmplan.Plan, request ApplyRequest, requestedAt time.Time, clock func() time.Time) (ApplyResult, bool, *Error) {
	return s.resumeCommittedManagedNodeRemovePublicationWithLease(ctx, initial, candidate, nil, request, requestedAt, clock)
}

// probeCommittedManagedNodeRemovePublication is a read-only admission probe
// used while a ProbeLease already serializes the Environment. It does not
// acquire or promote a lock and does not write a fencing token. A true result
// means the caller may promote and enter the fully revalidated continuation;
// every binding is checked again there before local publication changes.
func (s *Service) probeCommittedManagedNodeRemovePublication(workspace string, candidate upmplan.Plan, clock func() time.Time) (bool, *Error) {
	if workspace == "" || candidate.Action != upmplan.ActionNodeRemove {
		return false, nil
	}
	approved, approvalErr := approval.NewStore(workspace).ReadByPlan(candidate.PlanID)
	if approvalErr != nil || approval.Validate(approved, candidate) != nil {
		return false, nil
	}
	operationID, deriveErr := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if deriveErr != nil {
		return false, nil
	}
	existing, found, existingErr := inspectExistingApply(operation.NewStore(workspace), admission.NewStore(workspace), candidate, approved, operationID, clock())
	if existingErr != nil {
		return false, existingErr
	}
	if !found || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || existing.Operation.Action != operation.ActionNodeRemove || existing.Operation.EnvironmentBinding.EnvironmentID != candidate.EnvironmentID || existing.Operation.Target.Name != candidate.Target.Name {
		return false, nil
	}
	if progress, eligible := deriveNodeRemovePublicationProgress(existing); !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) {
		return true, pendingNodeRemovePublicationError("the claimed node.remove Operation has no exact durable successful destroy boundary")
	}
	transactionID, publicationOperationID, identityErr := nodeTopologyPublicationIdentity(candidate, existing.Operation)
	if identityErr != nil {
		return true, pendingNodeRemovePublicationError(identityErr.Error())
	}
	_, publicationFound, inspectErr := noderecovery.NewPublicationStore(workspace).InspectNodeRemove(
		transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name,
		noderecovery.Fencing{LockID: existing.Operation.Fencing.LockID, Token: existing.Operation.Fencing.Token},
	)
	if inspectErr != nil {
		return true, pendingNodeRemovePublicationError(inspectErr.Error())
	}
	if publicationFound {
		state, stateErr := managedenv.NewStore(workspace).Read()
		if stateErr != nil {
			return true, pendingNodeRemovePublicationError("Managed State is not exact for the claimed node.remove publication")
		}
		if err := validateNodeRemovePublicationStableBindings(workspace, state); err != nil {
			return true, pendingNodeRemovePublicationError(err.Error())
		}
	}
	return publicationFound, nil
}

// resumeCommittedManagedNodeRemovePublicationWithLease is the lock-aware
// half of the narrow continuation.  When heldLease is nil it first performs a
// read-only exact-manifest probe so an unrelated Managed Environment does not
// consume a fencing token.  When the normal Apply flow already owns the lock,
// it re-runs the same proof under that lock.  The latter closes the race where
// a four-file publication appears after the lock-free probe but before the
// ordinary typed-config digest gate.
//
// A transition between TrustInvalid and TrustManagedValid while waiting for
// the lock is expected at the state.json crash boundary.  It is accepted only
// after the exact Plan, Approval, Claim, Operation, original fencing, and
// publication vector have all been re-proven below.
func (s *Service) resumeCommittedManagedNodeRemovePublicationWithLease(ctx context.Context, initial upmcontext.Deployment, candidate upmplan.Plan, heldLease *envlock.Lease, request ApplyRequest, requestedAt time.Time, clock func() time.Time) (ApplyResult, bool, *Error) {
	if initial.Workspace == "" || candidate.Action != upmplan.ActionNodeRemove {
		return ApplyResult{}, false, nil
	}
	if heldLease == nil && (initial.Trust != upmcontext.TrustManagedValid || initial.EnvironmentID == "") {
		return ApplyResult{}, false, nil
	}
	if heldLease != nil && (heldLease.Workspace != initial.Workspace || heldLease.EnvironmentID != candidate.EnvironmentID) {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "the held Environment lock does not bind the claimed node.remove Plan", "do not replay; inspect the Environment lock and immutable Plan bindings", 3)
	}
	approvalStore := approval.NewStore(initial.Workspace)
	approved, approvalErr := approvalStore.ReadByPlan(candidate.PlanID)
	if approvalErr != nil || approval.Validate(approved, candidate) != nil {
		return ApplyResult{}, false, nil
	}
	operationID, deriveErr := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if deriveErr != nil {
		return ApplyResult{}, false, nil
	}
	opStore := operation.NewStore(initial.Workspace)
	admissionStore := admission.NewStore(initial.Workspace)
	existing, found, existingErr := inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock())
	if existingErr != nil {
		return ApplyResult{}, false, nil
	}
	if !found || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || existing.Operation.Action != operation.ActionNodeRemove || existing.Operation.EnvironmentBinding.EnvironmentID != candidate.EnvironmentID || existing.Operation.Target.Name != candidate.Target.Name {
		return ApplyResult{}, false, nil
	}
	if progress, eligible := deriveNodeRemovePublicationProgress(existing); !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("the claimed node.remove Operation has no exact durable successful destroy boundary")
	}
	transactionID, publicationOperationID, identityErr := nodeTopologyPublicationIdentity(candidate, existing.Operation)
	if identityErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(identityErr.Error())
	}
	publicationStore := noderecovery.NewPublicationStore(initial.Workspace)
	_, publicationFound, inspectErr := publicationStore.InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: existing.Operation.Fencing.LockID, Token: existing.Operation.Fencing.Token})
	if inspectErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(inspectErr.Error())
	}
	if !publicationFound {
		return ApplyResult{}, false, nil
	}
	stateStore := managedenv.NewStore(initial.Workspace)
	state, stateErr := stateStore.Read()
	if stateErr != nil || state.EnvironmentID != candidate.EnvironmentID || state.Workspace != initial.Workspace {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("Managed State is not exact for the claimed node.remove publication")
	}
	if err := validateNodeRemovePublicationStableBindings(initial.Workspace, state); err != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(err.Error())
	}
	lease := heldLease
	if lease == nil {
		lockErr := error(nil)
		lease, lockErr = envlock.Acquire(ctx, initial.Workspace, candidate.EnvironmentID)
		if lockErr != nil {
			code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
			if errors.Is(lockErr, envlock.ErrBusy) {
				code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
			}
			return ApplyResult{}, true, applyError(code, lockErr.Error(), "wait for the pending node.remove publication lock to become available", exitCode)
		}
		defer lease.Release()
	}
	locked, contextErr := s.DiscoverContext("", lease.Workspace)
	if contextErr != nil || locked.Workspace != lease.Workspace || (locked.Trust != upmcontext.TrustManagedValid && locked.Trust != upmcontext.TrustInvalid) {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "workspace trust or identity changed while acquiring the node.remove publication lock", "do not replay; inspect the exact publication manifest", 3)
	}
	lockedState, lockedStateErr := stateStore.Read()
	if lockedStateErr != nil || lockedState.EnvironmentID != candidate.EnvironmentID || lockedState.Workspace != lease.Workspace {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed State changed while acquiring the node.remove publication lock", "do not replay; inspect the exact publication manifest", 3)
	}
	if err := validateNodeRemovePublicationStableBindings(lease.Workspace, lockedState); err != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(err.Error())
	}
	lockedPlan, planErr := readStoredPlan(lease.Workspace, candidate.PlanID)
	if planErr != nil || !reflect.DeepEqual(lockedPlan, candidate) {
		return ApplyResult{}, true, applyError("UPMCTL_PLAN_INVALID", "node.remove Plan changed while acquiring the publication lock", "do not replay; inspect immutable Plan storage", 3)
	}
	lockedApproval, lockedApprovalErr := approvalStore.ReadByPlan(candidate.PlanID)
	if lockedApprovalErr != nil || !reflect.DeepEqual(lockedApproval, approved) {
		return ApplyResult{}, true, applyError("UPMCTL_APPROVAL_INVALID", "node.remove Approval changed while acquiring the publication lock", "do not replay; inspect immutable Approval storage", 3)
	}
	existing, found, existingErr = inspectExistingApply(operation.NewStore(lease.Workspace), admission.NewStore(lease.Workspace), candidate, approved, operationID, clock())
	if existingErr != nil || !found || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || existing.Operation.Action != operation.ActionNodeRemove || existing.Operation.EnvironmentBinding.EnvironmentID != candidate.EnvironmentID || existing.Operation.Target.Name != candidate.Target.Name {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("no exact RUNNING node.remove Operation and Claim bind the publication after locking")
	}
	_, publicationFound, inspectErr = noderecovery.NewPublicationStore(lease.Workspace).InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: existing.Operation.Fencing.LockID, Token: existing.Operation.Fencing.Token})
	if inspectErr != nil {
		return ApplyResult{}, true, pendingNodeRemovePublicationError(inspectErr.Error())
	}
	if !publicationFound {
		return ApplyResult{}, true, pendingNodeRemovePublicationError("the exact node.remove publication disappeared while acquiring the Environment lock")
	}
	// Trust is a projection of only part of the publication vector. The exact
	// manifest digest checks above, rather than a guessed artifact-to-trust
	// mapping, authorize the narrow local continuation.
	if !exactNodeRemovePublicationContext(locked, candidate.EnvironmentID) {
		return ApplyResult{}, true, applyError("UPMCTL_ENVIRONMENT_DRIFT", "the exact node.remove publication does not explain the locked Managed Environment context", "do not replay; inspect the four-file publication and Managed State binding", 3)
	}
	if err := lease.Validate(); err != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; inspect the publication lock and manifest", 6)
	}
	result, handled, resumeErr := s.resumeOrdinaryNodeRemovePublication(ctx, candidate, existing, lease, request, requestedAt, clock)
	if !handled {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError("no exact node.remove publication manifest binds the RUNNING Operation")
	}
	return result, true, resumeErr
}

func pendingNodeRemovePublicationError(message string) *Error {
	return applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", message, "only the exact active manifest for the claimed node.remove Operation may roll local topology files forward; no external command was run", 3)
}

func exactNodeRemovePublicationContext(deployment upmcontext.Deployment, environmentID string) bool {
	switch deployment.Trust {
	case upmcontext.TrustManagedValid:
		return deployment.Managed && deployment.EnvironmentID == environmentID
	case upmcontext.TrustInvalid:
		return !deployment.Managed
	default:
		return false
	}
}

func validateNodeRemovePublicationStableBindings(workspace string, state managedenv.State) error {
	paths := make([]string, 0, len(state.Files))
	for path := range state.Files {
		// vagrant/config.rb is one of the four manifest-bound publication
		// artifacts. Every other Managed State file is outside that vector and
		// must retain its exact pre-publication digest.
		if path != "vagrant/config.rb" {
			paths = append(paths, path)
		}
	}
	return managedenv.ValidateFileBindings(workspace, state, paths)
}

func validateNodeRemovePublicationStableWorkspace(workspace, environmentID string) error {
	state, err := managedenv.NewStore(workspace).Read()
	if err != nil {
		return err
	}
	if state.Workspace != workspace || state.EnvironmentID != environmentID {
		return errors.New("Managed State identity does not match the node.remove publication")
	}
	return validateNodeRemovePublicationStableBindings(workspace, state)
}
