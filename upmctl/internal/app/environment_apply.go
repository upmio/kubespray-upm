package app

// This file is the application boundary for the four declarative environment
// mutations.  It deliberately does not expose a generic command runner: the
// immutable Plan selects one of the fixed workflows and the executor package
// supplies the only permitted argv for each external tool.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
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
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	getenvironment "github.com/upmio/kubespray-upm/upmctl/internal/executor/environment"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/kubectlmaintenance"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

const (
	environmentProvisionTimeout = getenvironment.ProvisionTimeout
	environmentCommandTimeout   = getenvironment.CommandTimeout
	environmentPostTimeout      = 10 * time.Minute
)

var environmentGeneratedFilePaths = []string{
	"inventory/sample/artifacts/admin.conf",
	"artifacts/admin.conf",
}

var (
	instanceAssignment  = regexp.MustCompile(`(?m)^[ \t]*\$num_instances[ \t]*=[ \t]*[0-9]+[ \t]*(?:#[^\r\n]*)?(?:\r?\n|$)`)
	residualLibvirtUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	pyenvVersionName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

type environmentRuntime struct {
	Deployment  upmcontext.Deployment
	Config      upmconfig.Config
	Declarative environmentconfig.EnvironmentConfig
	Observed    vm.List
	Digest      string
	Inventory   inventory.Result
	Topology    topology.Binding
}

type nodeRecoveryPublicationPendingError struct{ cause error }

func (e *nodeRecoveryPublicationPendingError) Error() string { return e.cause.Error() }
func (e *nodeRecoveryPublicationPendingError) Unwrap() error { return e.cause }

// environmentMutationCandidate is intentionally stricter than the Plan
// schema.  A schema-valid Plan with a changed step list must never acquire an
// executor merely because its action string is known.
func environmentMutationCandidate(candidate upmplan.Plan) bool {
	if candidate.Disposition != upmplan.DispositionActionRequired {
		return false
	}
	switch candidate.Action {
	case upmplan.ActionClusterDeploy, upmplan.ActionClusterDestroy, upmplan.ActionNodeAdd, upmplan.ActionNodeRemove, upmplan.ActionNodeAddRecovery, upmplan.ActionNodeRemoveRecovery:
		return upmplan.ValidateActionContract(candidate) == nil
	default:
		return false
	}
}

func validateEnvironmentMutationCapability(candidate upmplan.Plan) *Error {
	if err := upmplan.Validate(candidate); err != nil {
		return applyError("UPMCTL_PLAN_INVALID", err.Error(), "inspect or regenerate the immutable environment Plan", 3)
	}
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return applyError("UPMCTL_PLAN_UNSUPPORTED", err.Error(), "generate a supported fixed environment Plan", 3)
	}
	if !environmentMutationCandidate(candidate) {
		return applyError("UPMCTL_CAPABILITY_UNAVAILABLE", "the environment mutation Plan is not an actionable fixed workflow", "use read-only planning for unsupported actions or dispositions", 3)
	}
	return nil
}

func recoveryManagedDeployment(raw upmcontext.Deployment, state managedenv.State) upmcontext.Deployment {
	raw.Managed = true
	raw.Trust = upmcontext.TrustManagedValid
	raw.EnvironmentID = state.EnvironmentID
	raw.Status = state.Status
	raw.MachineIDs = state.Machines
	return raw
}

// applyNodeRemoveRecoveryPlan is a narrow control-state repair workflow. It
// is reachable only from an immutable node.remove.recover Plan and never
// invokes Vagrant, Ansible, kubectl, or a generic command runner.
func (s *Service) applyNodeRemoveRecoveryPlan(ctx context.Context, cwd, workspace, planID string, request ApplyRequest, clock func() time.Time) (ApplyResult, *Error) {
	if clock == nil {
		clock = time.Now
	}
	requestedAt := clock().UTC()
	if err := validateApplyRequest(request); err != nil {
		return ApplyResult{}, err
	}
	raw, err := upmcontext.Discover(cwd, workspace)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_CONTEXT_NOT_FOUND", err.Error(), "pass the exact recovery workspace", 3)
	}
	if raw.Workspace == "" {
		return ApplyResult{}, workspaceNotFound(raw)
	}
	stateStore := managedenv.NewStore(raw.Workspace)
	state, err := stateStore.Read()
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_MANAGED_STATE_INVALID", err.Error(), "restore a valid Managed State snapshot before recovery", 3)
	}
	candidate, appErr := readStoredPlan(raw.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if candidate.Action != upmplan.ActionNodeRemoveRecovery {
		return ApplyResult{}, applyError("UPMCTL_PLAN_UNSUPPORTED", "Apply is not a node.remove topology recovery Plan", "use the exact recovery Plan ID", 3)
	}
	if err := validateEnvironmentMutationCapability(candidate); err != nil {
		return ApplyResult{}, err
	}
	if state.EnvironmentID != candidate.EnvironmentID || state.Workspace != raw.Workspace {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "recovery Plan environment identity does not match Managed State", "generate a new recovery Plan for this exact workspace", 3)
	}
	lease, err := envlock.Acquire(ctx, raw.Workspace, state.EnvironmentID)
	if err != nil {
		code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
		if errors.Is(err, envlock.ErrBusy) {
			code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
		}
		return ApplyResult{}, applyError(code, err.Error(), "wait for the current environment operation to finish", exitCode)
	}
	defer lease.Release()
	raw, err = upmcontext.Discover("", lease.Workspace)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_CONTEXT_NOT_FOUND", err.Error(), "inspect the recovery workspace", 3)
	}
	state, err = stateStore.Read()
	if err != nil || state.EnvironmentID != lease.EnvironmentID {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed State identity changed while acquiring the recovery lock", "generate a new recovery Plan after restoring stable state", 3)
	}
	deployment := recoveryManagedDeployment(raw, state)
	if appErr := validatePlanEnvironmentConfig(deployment, candidate); appErr != nil {
		return ApplyResult{}, appErr
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_MISSING", "a valid Approval is required before topology recovery", "grant Approval for this exact recovery Plan", 3)
	}
	if err := approval.Validate(approved, candidate); err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", err.Error(), "inspect and replace the invalid recovery Approval", 3)
	}
	operationID, err := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPLY_INVALID", err.Error(), "generate a new recovery Plan and Approval", 3)
	}
	opStore := operation.NewStore(deployment.Workspace)
	admissionStore := admission.NewStore(deployment.Workspace)
	if existing, found, existingErr := inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock()); found || existingErr != nil {
		if existingErr != nil {
			return ApplyResult{}, existingErr
		}
		if resumed, handled, resumeErr := s.resumeNodeRecoveryPublication(ctx, candidate, existing, lease, request, requestedAt, clock); handled {
			return resumed, resumeErr
		}
		return newApplyResult(request, requestedAt, dispositionForExisting(existing), existing), nil
	}
	if artifact, readErr := admissionStore.Read(candidate.PlanID); readErr == nil {
		if artifact.Revocation != nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "the recovery Approval has been revoked", "generate a new recovery Plan and Approval", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", "the recovery Plan admission slot is already occupied", "inspect the existing recovery Operation", 3)
	} else if !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair immutable Admission state before recovery", 4)
	}
	if err := upmplan.ValidateTiming(candidate, clock()); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate a fresh recovery Plan", 3)
	}
	if expired, expiryErr := approved.Expired(clock()); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "the recovery Approval is no longer current", "generate a new recovery Plan and Approval", 3)
	}
	runtime, runtimeErr := s.environmentRuntimeObservation(ctx, deployment, candidate, true)
	if runtimeErr != nil {
		return ApplyResult{}, runtimeErr
	}
	if err := s.verifyEnvironmentAdmission(ctx, runtime, candidate); err != nil {
		return ApplyResult{}, err
	}
	if proofErr := verifyNodeRemoveRecoveryDestroyProof(deployment.Workspace, candidate.EnvironmentID, candidate.Target.Name, candidate.RecoveryOfOperationID, runtime.Observed, runtime.Digest, clock().UTC()); proofErr != nil {
		return ApplyResult{}, proofErr
	}
	finalRuntime, runtimeErr := s.environmentRuntimeObservation(ctx, deployment, candidate, true)
	if runtimeErr != nil || finalRuntime.Digest != candidate.Basis.ObservedStateDigest {
		message := "recovery environment observation changed during admission"
		if runtimeErr != nil {
			message = runtimeErr.Message
		}
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", message, "generate a new recovery Plan after restoring stable state", 3)
	}
	if proofErr := verifyNodeRemoveRecoveryDestroyProof(deployment.Workspace, candidate.EnvironmentID, candidate.Target.Name, candidate.RecoveryOfOperationID, finalRuntime.Observed, finalRuntime.Digest, clock().UTC()); proofErr != nil {
		return ApplyResult{}, proofErr
	}
	actor, actorErr := observeLocalActor()
	if actorErr != nil {
		return ApplyResult{}, actorErr
	}
	claimAt := clock().UTC()
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{Subject: actor.Subject, UID: actor.UID, Username: actor.Username, Hostname: actor.Hostname, Source: "application-service", AuthMethod: "internal-admission"}, admission.AdmissionBasis{PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved, EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch, CheckedAt: claimAt.Format(time.RFC3339Nano)}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_CLAIM_INVALID", err.Error(), "inspect the immutable recovery Plan and Approval", 3)
	}
	intent, err := s.buildEnvironmentOperationIntent(deployment, candidate, approved, claim, finalRuntime, request, lease, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the fixed topology recovery executor", 3)
	}
	if _, err := opStore.Save(intent); err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_STORE_FAILED", err.Error(), "inspect the private recovery Operation store", 4)
	}
	return s.continueEnvironmentApply(ctx, cwd, candidate, approved, claim, intent, finalRuntime, request, requestedAt, lease, opStore, admissionStore, clock)
}

// applyEnvironmentMutationPlan owns admission, Claim publication, journal
// creation, execution, and the postcondition/state publication protocol for
// cluster deploy/destroy and one-tail-worker add/remove.
func (s *Service) applyEnvironmentMutationPlan(ctx context.Context, cwd, workspace, planID string, request ApplyRequest, clock func() time.Time) (ApplyResult, *Error) {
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
		return ApplyResult{}, applyError("UPMCTL_WORKSPACE_UNTRUSTED", "environment Apply requires a digest-bound Managed Environment", "repair or re-adopt the Managed Environment before Apply", 3)
	}
	initialPlan, appErr := readStoredPlan(initial.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if err := validateEnvironmentMutationCapability(initialPlan); err != nil {
		return ApplyResult{}, err
	}
	var lease *envlock.Lease
	nodeRemovePublicationFound := false
	if initialPlan.Action == upmplan.ActionNodeRemove {
		// Ordinary node.remove is the only Apply whose existing claimed Operation
		// may legitimately publish a manifest between the first Context read and
		// typed-config validation. Hold an exclusive, zero-token probe across the
		// exact publication check and ordinary admission validation. Only promote
		// after one of those two paths is proven, so drift remains zero-write while
		// publication continuation cannot fall through a lock-free race window.
		locker, lockErr := envlock.New(initial.Workspace, initial.EnvironmentID)
		if lockErr != nil {
			return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_LOCK_FAILED", lockErr.Error(), "inspect the Environment lock identity before retrying", 4)
		}
		probe, lockErr := locker.AcquireProbe(ctx)
		if lockErr != nil {
			code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
			if errors.Is(lockErr, envlock.ErrBusy) {
				code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
			}
			return ApplyResult{}, applyError(code, lockErr.Error(), "wait for the current environment operation to finish and inspect its Operation", exitCode)
		}
		defer probe.Release()

		probeDeployment, discoverErr := s.DiscoverContext(cwd, probe.Workspace)
		if discoverErr != nil {
			return ApplyResult{}, discoverErr
		}
		if probeDeployment.Workspace != probe.Workspace {
			return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "workspace identity changed while acquiring the node.remove admission probe", "inspect the canonical workspace before retrying", 3)
		}
		probeCandidate, readErr := readStoredPlan(probe.Workspace, planID)
		if readErr != nil {
			return ApplyResult{}, readErr
		}
		if err := validateEnvironmentMutationCapability(probeCandidate); err != nil {
			return ApplyResult{}, err
		}
		nodeRemovePublicationFound, appErr = s.probeCommittedManagedNodeRemovePublication(probe.Workspace, probeCandidate, clock)
		if appErr != nil {
			return ApplyResult{}, appErr
		}
		if !nodeRemovePublicationFound {
			if !probeDeployment.Managed || probeDeployment.Trust != upmcontext.TrustManagedValid || probeDeployment.EnvironmentID != probe.EnvironmentID {
				return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed before node.remove admission", "inspect the workspace identity and generate a new Plan", 3)
			}
			if configErr := validatePlanEnvironmentConfig(probeDeployment, probeCandidate); configErr != nil {
				return ApplyResult{}, configErr
			}
		}
		lease, lockErr = probe.Promote()
		if lockErr != nil {
			return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_LOCK_FAILED", lockErr.Error(), "inspect the Environment probe and fencing store before retrying", 4)
		}
	} else {
		if configErr := validatePlanEnvironmentConfig(initial, initialPlan); configErr != nil {
			return ApplyResult{}, configErr
		}
		var lockErr error
		lease, lockErr = envlock.Acquire(ctx, initial.Workspace, initial.EnvironmentID)
		if lockErr != nil {
			code, exitCode := "UPMCTL_ENVIRONMENT_LOCK_FAILED", 4
			if errors.Is(lockErr, envlock.ErrBusy) {
				code, exitCode = "UPMCTL_ENVIRONMENT_BUSY", 3
			}
			return ApplyResult{}, applyError(code, lockErr.Error(), "wait for the current environment operation to finish and inspect its Operation", exitCode)
		}
	}
	defer lease.Release()

	deployment, appErr := s.DiscoverContext(cwd, lease.Workspace)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if deployment.Workspace != lease.Workspace {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed while acquiring the lock", "inspect the workspace identity and generate a new Plan", 3)
	}
	candidate, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if err := validateEnvironmentMutationCapability(candidate); err != nil {
		return ApplyResult{}, err
	}
	// Re-prove the same narrow continuation while the normal Apply flow owns
	// the Environment lock.  A crashing original Apply can publish its four
	// local artifacts after the lock-free probe above but before this request
	// reaches the ordinary typed-config digest gate.  Only an exact existing
	// node.remove publication is handled here; every other action continues to
	// the established ManagedValid and digest checks below.
	if candidate.Action == upmplan.ActionNodeRemove {
		if result, handled, resumeErr := s.resumeCommittedManagedNodeRemovePublicationWithLease(ctx, deployment, candidate, lease, request, requestedAt, clock); handled {
			return result, resumeErr
		}
		if nodeRemovePublicationFound {
			return ApplyResult{}, pendingNodeRemovePublicationError("the exact node.remove publication disappeared after its serialized admission probe")
		}
	}
	if !deployment.Managed || deployment.EnvironmentID != lease.EnvironmentID || deployment.Trust != upmcontext.TrustManagedValid {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed while acquiring the lock", "inspect the workspace identity and generate a new Plan", 3)
	}
	if appErr := validatePlanEnvironmentConfig(deployment, candidate); appErr != nil {
		return ApplyResult{}, appErr
	}
	approved, err := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_MISSING", "a valid human Approval is required before environment Apply", "grant human Approval for this exact Plan from the local controlling terminal", 3)
	}
	if err := approval.Validate(approved, candidate); err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", err.Error(), "inspect and replace the invalid Plan/Approval lifecycle", 3)
	}
	operationID, err := admission.DeriveOperationID(candidate.PlanID, approved.ApprovalID, candidate.EnvironmentID, candidate.Action, candidate.ApprovalScope)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_APPLY_INVALID", err.Error(), "generate a new valid environment Plan and Approval", 3)
	}
	opStore := operation.NewStore(deployment.Workspace)
	admissionStore := admission.NewStore(deployment.Workspace)
	if existing, found, existingErr := inspectExistingApply(opStore, admissionStore, candidate, approved, operationID, clock()); found || existingErr != nil {
		if existingErr != nil {
			return ApplyResult{}, existingErr
		}
		if resumed, handled, resumeErr := s.resumeNodeRecoveryPublication(ctx, candidate, existing, lease, request, requestedAt, clock); handled {
			return resumed, resumeErr
		}
		return newApplyResult(request, requestedAt, dispositionForExisting(existing), existing), nil
	}
	if artifact, readErr := admissionStore.Read(candidate.PlanID); readErr == nil {
		if artifact.Revocation != nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "the Approval for this Plan has been revoked", "generate a new Plan and obtain fresh human Approval", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", "the Plan admission slot is already occupied", "inspect Approval and Operation state; do not replay Apply", 3)
	} else if !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair the immutable Admission store before Apply", 4)
	}
	if err := upmplan.ValidateTiming(candidate, clock()); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh environment Plan", 3)
	}
	if expired, expiryErr := approved.Expired(clock()); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "the environment Approval is no longer current", "generate a new Plan and Approval", 3)
	}

	runtime, appErr := s.environmentRuntimeObservation(ctx, deployment, candidate, true)
	if appErr != nil {
		return ApplyResult{}, appErr
	}
	if err := s.verifyEnvironmentAdmission(ctx, runtime, candidate); err != nil {
		return ApplyResult{}, err
	}

	// Close the observation race immediately before Claim publication.
	finalDeployment, finalErr := s.DiscoverContext(cwd, deployment.Workspace)
	if finalErr != nil || finalDeployment.Workspace != deployment.Workspace || finalDeployment.EnvironmentID != candidate.EnvironmentID || !finalDeployment.Managed || finalDeployment.Trust != upmcontext.TrustManagedValid {
		return ApplyResult{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed during environment Apply admission", "generate a new Plan after restoring stable state", 3)
	}
	finalPlan, appErr := readStoredPlan(deployment.Workspace, planID)
	if appErr != nil || !reflect.DeepEqual(finalPlan, candidate) {
		return ApplyResult{}, applyError("UPMCTL_PLAN_INVALID", "environment Plan changed during Apply admission", "do not execute; inspect immutable Plan storage", 3)
	}
	finalApproval, readErr := approval.NewStore(deployment.Workspace).ReadByPlan(candidate.PlanID)
	if readErr != nil || !reflect.DeepEqual(finalApproval, approved) {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_INVALID", "environment Approval changed during Apply admission", "do not execute; inspect immutable Approval storage", 3)
	}
	if _, readErr := admissionStore.Read(candidate.PlanID); !errors.Is(readErr, admission.ErrAdmissionNotFound) {
		if readErr == nil {
			return ApplyResult{}, applyError("UPMCTL_APPROVAL_REVOKED", "Approval was revoked or claimed during environment Apply admission", "inspect the Admission artifact", 3)
		}
		return ApplyResult{}, applyError("UPMCTL_ADMISSION_INVALID", readErr.Error(), "repair Admission state before Apply", 3)
	}
	claimAt := clock().UTC()
	if err := upmplan.ValidateTiming(candidate, claimAt); err != nil {
		return ApplyResult{}, applyError("UPMCTL_PLAN_EXPIRED", err.Error(), "generate and approve a fresh environment Plan", 3)
	}
	if expired, expiryErr := approved.Expired(claimAt); expiryErr != nil || expired {
		return ApplyResult{}, applyError("UPMCTL_APPROVAL_EXPIRED", "environment Approval expired before Claim publication", "generate a new Plan and Approval", 3)
	}
	actor, actorErr := observeLocalActor()
	if actorErr != nil {
		return ApplyResult{}, actorErr
	}
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{Subject: actor.Subject, UID: actor.UID, Username: actor.Username, Hostname: actor.Hostname, Source: "application-service", AuthMethod: "internal-admission"}, admission.AdmissionBasis{PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved, EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch, CheckedAt: claimAt.Format(time.RFC3339Nano)}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_CLAIM_INVALID", err.Error(), "do not execute; inspect Plan and Approval bindings", 3)
	}
	intent, err := s.buildEnvironmentOperationIntent(deployment, candidate, approved, claim, runtime, request, lease, claimAt)
	if err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_INVALID", err.Error(), "inspect the fixed environment executor configuration", 3)
	}
	if _, err := opStore.Save(intent); err != nil {
		return ApplyResult{}, applyError("UPMCTL_OPERATION_STORE_FAILED", err.Error(), "inspect the private environment Operation store before retrying", 4)
	}
	return s.continueEnvironmentApply(ctx, cwd, candidate, approved, claim, intent, runtime, request, requestedAt, lease, opStore, admissionStore, clock)
}

func (s *Service) verifyEnvironmentAdmission(ctx context.Context, runtime environmentRuntime, candidate upmplan.Plan) *Error {
	if runtime.Inventory.SemanticDigest != candidate.Basis.InventoryDigest {
		return applyError("UPMCTL_INVENTORY_DRIFT", "fresh Kubespray inventory does not match the immutable Plan", "generate a new environment Plan after reviewing topology changes", 3)
	}
	observationSafe := environmentSourcesUsable(runtime.Observed, candidate.Action)
	residualDestroySafe := candidate.Action == upmplan.ActionClusterDestroy && failedDeployResidualDestroySafe(runtime)
	if residualDestroySafe {
		// A failed deploy can create the complete fixed Vagrant/libvirt topology
		// before its postcondition is healthy enough to publish Managed State
		// UUIDs. This is the one narrowly bounded state where Kubernetes health
		// is neither available nor needed to safely remove the exact workspace
		// VMs. The helper proves both live identity witnesses for every expected
		// node; it is not a general reconciliation or arbitrary VM-delete path.
		observationSafe = true
	}
	if candidate.Action == upmplan.ActionNodeRemoveRecovery {
		observationSafe = nodeRemoveRecoveryObservationSafe(runtime, candidate)
	}
	if !observationSafe {
		return applyError("UPMCTL_ENVIRONMENT_OBSERVATION_UNSAFE", "fresh environment observation is incomplete or contains unsafe identity findings", "restore complete Vagrant/libvirt/Kubernetes observation before retrying", 3)
	}
	managed := managedMachines(runtime.Observed)
	switch candidate.Action {
	case upmplan.ActionClusterDeploy:
		if len(managed) != 0 || candidate.Target.Name != "cluster" {
			return applyError("UPMCTL_CLUSTER_ALREADY_EXISTS", "cluster.deploy requires an empty managed VM baseline", "destroy the existing managed cluster or generate a different Plan", 3)
		}
	case upmplan.ActionClusterDestroy:
		if len(managed) == 0 {
			return applyError("UPMCTL_CLUSTER_ABSENT", "cluster.destroy requires an active managed cluster", "inspect status and generate a new Plan only for an existing cluster", 3)
		}
		if runtime.Deployment.Status == "DESTROYED" && !residualDestroySafe {
			return applyError("UPMCTL_CLUSTER_DESTROY_RECOVERY_UNSAFE", "cluster.destroy found a destroyed Managed State with an incomplete or unbound residual topology", "do not use lower-level tools; restore the exact fixed Vagrant/libvirt observation or investigate the failed deploy Operation", 3)
		}
	case upmplan.ActionNodeAdd:
		if runtime.Deployment.Status == "DESTROYED" || len(managed) != runtime.Config.NodeCount {
			return applyError("UPMCTL_NODE_SCALE_BASELINE_INVALID", "node.add requires every current configured VM to be observed", "restore the active cluster baseline before scaling", 3)
		}
		if target, found := findMachine(runtime.Observed, candidate.Target.Name); found && (target.Identity.LibvirtUUID != "" || target.VagrantState != "not_created") {
			return applyError("UPMCTL_NODE_ALREADY_EXISTS", "the next tail Worker already has an observed identity", "generate a fresh Plan after reconciling the topology", 3)
		}
	case upmplan.ActionNodeRemove:
		if runtime.Deployment.Status == "DESTROYED" {
			return applyError("UPMCTL_WORKSPACE_DESTROYED", "node.remove cannot operate on a destroyed environment", "deploy the cluster again before scaling it", 3)
		}
		target, found := findMachine(runtime.Observed, candidate.Target.Name)
		if !found || !target.Managed || target.Role != "worker" || target.Identity.LibvirtUUID == "" || target.Health != "RUNNING_HEALTHY" || !target.Kubernetes.Present || !target.Kubernetes.Ready {
			return applyError("UPMCTL_NODE_REMOVE_NOT_ELIGIBLE", "node.remove requires a healthy highest-numbered ordinary Worker", "restore the target VM and Kubernetes Node to a healthy state", 3)
		}
	case upmplan.ActionNodeAddRecovery:
		if err := s.verifyNodeAddRecoveryAdmission(runtime.Deployment, candidate, runtime); err != nil {
			return err
		}
		if nodeAddRecoveryPlanNeedsKubespray(candidate) {
			if err := s.verifyNodeAddRecoveryDisruptionDigest(ctx, runtime, candidate.Target.Name, candidate.Basis.DisruptionDigest); err != nil {
				return err
			}
		}
	case upmplan.ActionNodeRemoveRecovery:
		if err := validateNodeRemoveRecoveryBoundary(runtime, candidate); err != nil {
			return applyError("UPMCTL_RECOVERY_PRECONDITION_FAILED", err.Error(), "restore the removed tail boundary and generate a fresh recovery Plan", 3)
		}
	}
	return nil
}

func environmentSourcesUsable(observed vm.List, action string) bool {
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" {
		// An empty deploy baseline is allowed to have no Kubernetes API and no
		// managed VM, but Vagrant/libvirt observation is still required.
		return action == upmplan.ActionClusterDeploy && len(managedMachines(observed)) == 0 && observed.Sources.Vagrant == "observed" && observed.Sources.Libvirt == "observed"
	}
	for _, finding := range observed.Findings {
		if strings.Contains(finding.Code, "UNEXPECTED") || strings.Contains(finding.Code, "DUPLICATE") || strings.Contains(finding.Code, "INVALID") {
			return false
		}
	}
	for _, machine := range observed.Machines {
		if machine.Health == "ORPHANED" || machine.Health == "INCONSISTENT" {
			return false
		}
	}
	if action != upmplan.ActionClusterDeploy && observed.Sources.KubernetesAPI != "reachable" {
		return false
	}
	return true
}

// failedDeployResidualDestroySafe recognizes only the cleanup boundary left
// by a failed cluster.deploy: Managed State is already DESTROYED with no UUID
// bindings, while every configured VM is still independently bound by the
// current Vagrant workspace and libvirt inventory. It intentionally permits
// no partial topology, unknown power state, missing metadata, duplicate UUID,
// unexpected resource, or Kubernetes-source ambiguity. Kubernetes may either
// be unavailable or provide a complete Ready third identity witness. The fixed
// cluster.destroy executor is the only caller that may consume this proof.
func failedDeployResidualDestroySafe(runtime environmentRuntime) bool {
	if runtime.Deployment.Status != "DESTROYED" || len(runtime.Deployment.MachineIDs) != 0 {
		return false
	}
	observed := runtime.Observed
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" ||
		(observed.Sources.KubernetesAPI != "unavailable" && observed.Sources.KubernetesAPI != "reachable") {
		return false
	}
	expected := runtime.Config.ExpectedNodes()
	if len(expected) < 3 || len(expected) > 8 || len(observed.Machines) != len(expected) {
		return false
	}
	expectedNames := make(map[string]struct{}, len(expected))
	for _, node := range expected {
		expectedNames[node.Name] = struct{}{}
	}
	for _, finding := range observed.Findings {
		if observed.Sources.KubernetesAPI == "unavailable" {
			if !finding.IndicatesKubernetesAPIUnavailable() {
				return false
			}
			continue
		}
		// Per-machine identity findings are deliberately not duplicated at
		// List level by vm.Service. A reachable Kubernetes observation must
		// therefore have no independent list-level warning at all; the exact
		// two permitted identity findings are proved on each machine below.
		return false
	}
	seenNames := make(map[string]struct{}, len(observed.Machines))
	seenUUIDs := make(map[string]struct{}, len(observed.Machines))
	for _, machine := range observed.Machines {
		if _, expected := expectedNames[machine.Name]; !expected {
			return false
		}
		if _, duplicate := seenNames[machine.Name]; duplicate {
			return false
		}
		seenNames[machine.Name] = struct{}{}
		if !machine.Expected || !machine.Managed || machine.Health != "INCONSISTENT" || machine.Identity.VagrantMachine != machine.Name ||
			!residualLibvirtUUID.MatchString(machine.Identity.LibvirtUUID) || machine.Identity.VagrantLibvirtUUID != machine.Identity.LibvirtUUID ||
			machine.Identity.InventoryLibvirtUUID != machine.Identity.LibvirtUUID || machine.Sources["vagrant"] != "observed" ||
			machine.Sources["libvirtInventory"] != "observed" || machine.Sources["libvirt"] != "observed" {
			return false
		}
		if _, duplicate := seenUUIDs[machine.Identity.LibvirtUUID]; duplicate {
			return false
		}
		seenUUIDs[machine.Identity.LibvirtUUID] = struct{}{}
		switch machine.VagrantState {
		case "running":
			if machine.LibvirtState != "running" || machine.Network.SSHState != "reachable" {
				return false
			}
		case "poweroff":
			if machine.LibvirtState != "shut off" || machine.Network.SSHState != "unavailable" {
				return false
			}
		default:
			return false
		}
		machineFindingCounts := map[string]int{}
		for _, finding := range machine.Findings {
			if finding.Code != "MANAGED_UUID_MISSING" && finding.Code != "VM_IDENTITY_INCONSISTENT" {
				return false
			}
			machineFindingCounts[finding.Code]++
		}
		if len(machine.Findings) != 2 || machineFindingCounts["MANAGED_UUID_MISSING"] != 1 || machineFindingCounts["VM_IDENTITY_INCONSISTENT"] != 1 {
			return false
		}
		if observed.Sources.KubernetesAPI == "reachable" &&
			(!machine.Kubernetes.Present || !machine.Kubernetes.Ready || machine.Kubernetes.State != "ready" ||
				machine.Identity.KubernetesNode != machine.Name || machine.Identity.KubernetesNodeUID == "" ||
				machine.Identity.KubernetesNodeUID != machine.Kubernetes.UID || machine.Network.InternalIP == "" ||
				machine.Network.InternalIP != machine.Kubernetes.InternalIP) {
			return false
		}
	}
	return len(seenNames) == len(expectedNames) && len(seenUUIDs) == len(expectedNames)
}

func managedMachines(observed vm.List) []vm.Machine {
	result := make([]vm.Machine, 0, len(observed.Machines))
	for _, machine := range observed.Machines {
		if machine.Managed && machine.Identity.LibvirtUUID != "" {
			result = append(result, machine)
		}
	}
	return result
}

func (s *Service) verifyNodeAddRecoveryAdmission(deployment upmcontext.Deployment, candidate upmplan.Plan, runtime environmentRuntime) *Error {
	if candidate.RecoveryOfOperationID == "" {
		return applyError("UPMCTL_RECOVERY_BASIS_INVALID", "node.add recovery is not bound to a prior Operation", "generate a recovery Plan from the interrupted node.add Operation", 3)
	}
	needsKubespray, recoveryErr := s.nodeAddRecoveryNeedsKubespray(deployment, candidate.RecoveryOfOperationID, candidate.Target.Name, runtime.Observed, runtime.Inventory, time.Now().UTC())
	if recoveryErr != nil {
		return recoveryErr
	}
	actualNeedsKubespray := false
	for _, step := range candidate.Steps {
		if step.Code == "KUBESPRAY_REMOVE_NODE" {
			actualNeedsKubespray = true
		}
	}
	if actualNeedsKubespray != needsKubespray {
		return applyError("UPMCTL_RECOVERY_PLAN_INVALID", "recovery Plan steps do not match the observed node.add boundary", "generate a fresh recovery Plan from the current Operation and observation", 3)
	}
	wantTail := fmt.Sprintf("%s-%d", runtime.Config.Prefix, runtime.Config.NodeCount)
	if candidate.Target.Name != wantTail {
		return applyError("UPMCTL_RECOVERY_TARGET_INVALID", "recovery target is not the current tail Worker", "restore the expected topology and generate a fresh recovery Plan", 3)
	}
	return nil
}

func oneOfOperationStatus(value string, values ...string) bool {
	for _, candidate := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

// resolveClusterDeployAnsibleExecutable converts a pyenv shim discovered from
// the operator's login PATH into the exact virtualenv executable selected by
// the workspace. Vagrant receives that canonical path directly, so its clean
// mutation environment does not depend on shell initialization or re-evaluate
// .python-version after the Operation binds the executable path digest.
func resolveClusterDeployAnsibleExecutable(workspace, discovered string) (string, error) {
	discovered, err := canonicalExecutable(discovered)
	if err != nil {
		return "", err
	}
	shimDirectory := filepath.Dir(discovered)
	if filepath.Base(shimDirectory) != "shims" {
		return discovered, nil
	}
	pyenvRoot := filepath.Dir(shimDirectory)
	if _, err := os.Lstat(filepath.Join(pyenvRoot, "versions")); err != nil {
		return "", fmt.Errorf("pyenv versions directory is unavailable")
	}
	versionFile := filepath.Join(workspace, ".python-version")
	info, err := os.Lstat(versionFile)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 128 {
		return "", fmt.Errorf("pyenv Ansible requires a safe workspace .python-version")
	}
	contents, err := os.ReadFile(versionFile)
	if err != nil {
		return "", fmt.Errorf("read workspace .python-version: %w", err)
	}
	version := strings.TrimSpace(string(contents))
	if !pyenvVersionName.MatchString(version) {
		return "", fmt.Errorf("workspace .python-version is invalid")
	}
	candidate := filepath.Join(pyenvRoot, "versions", version, "bin", "ansible-playbook")
	return canonicalExecutable(candidate)
}

func canonicalExecutable(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", fmt.Errorf("executable path is not absolute and clean")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve executable %q: %w", path, err)
	}
	info, err := os.Lstat(canonical)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("executable %q is not a regular executable file", canonical)
	}
	return filepath.Clean(canonical), nil
}

func (s *Service) buildEnvironmentOperationIntent(deployment upmcontext.Deployment, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, runtime environmentRuntime, request ApplyRequest, lease *envlock.Lease, createdAt time.Time) (operation.Operation, error) {
	if s.environmentExecutor == nil || s.vagrantExecutable == "" {
		return operation.Operation{}, fmt.Errorf("closed environment executor or canonical Vagrant executable is unavailable")
	}
	workspaceDigest, err := upmdigest.Sum(deployment.Workspace)
	if err != nil {
		return operation.Operation{}, err
	}
	repository := deployment.RepositoryRoot
	if repository == "" {
		repository = deployment.Workspace
	}
	repository, err = filepath.EvalSymlinks(filepath.Clean(repository))
	if err != nil {
		return operation.Operation{}, fmt.Errorf("resolve Kubespray repository: %w", err)
	}
	repositoryDigest, err := upmdigest.Sum(repository)
	if err != nil {
		return operation.Operation{}, err
	}
	vagrantDigest, err := upmdigest.Sum(s.vagrantExecutable)
	if err != nil {
		return operation.Operation{}, err
	}
	binding := &operation.EnvironmentExecutionBinding{VagrantExecutablePathDigest: vagrantDigest, WorkspaceDigest: workspaceDigest, RepositoryDigest: repositoryDigest, EnvironmentPolicy: "CLEAN_ALLOWLIST_ENVIRONMENT_V1", ProvisionExecutionTimeoutSec: int(environmentProvisionTimeout.Seconds()), CommandExecutionTimeoutSec: int(environmentCommandTimeout.Seconds()), PostconditionTimeoutSec: int(environmentPostTimeout.Seconds())}
	if runtime.Inventory.Path != "" {
		binding.InventoryPathDigest, err = upmdigest.Sum(filepath.Clean(runtime.Inventory.Path))
		if err != nil {
			return operation.Operation{}, err
		}
	}
	needsAnsible := candidate.Action == upmplan.ActionClusterDeploy || candidate.Action == upmplan.ActionNodeAdd || candidate.Action == upmplan.ActionNodeRemove
	if candidate.Action == upmplan.ActionNodeAddRecovery {
		for _, step := range candidate.Steps {
			if step.Code == "KUBESPRAY_REMOVE_NODE" {
				needsAnsible = true
				break
			}
		}
	}
	if needsAnsible {
		ansibleExecutable := s.ansibleExecutable
		if candidate.Action == upmplan.ActionClusterDeploy {
			ansibleExecutable, err = resolveClusterDeployAnsibleExecutable(deployment.Workspace, ansibleExecutable)
		}
		if err != nil {
			return operation.Operation{}, fmt.Errorf("resolve canonical ansible-playbook executable: %w", err)
		}
		if ansibleExecutable == "" {
			return operation.Operation{}, fmt.Errorf("canonical ansible-playbook executable is unavailable")
		}
		binding.AnsibleExecutablePathDigest, err = upmdigest.Sum(ansibleExecutable)
		if err != nil {
			return operation.Operation{}, err
		}
	}
	if candidate.Action == upmplan.ActionNodeRemove {
		if s.kubectlExecutable == "" || deployment.Kubeconfig == "" {
			return operation.Operation{}, fmt.Errorf("node.remove requires canonical kubectl and bound kubeconfig")
		}
		binding.KubectlExecutablePathDigest, err = upmdigest.Sum(s.kubectlExecutable)
		if err != nil {
			return operation.Operation{}, err
		}
		binding.KubeconfigPathDigest, err = upmdigest.Sum(filepath.Clean(deployment.Kubeconfig))
		if err != nil {
			return operation.Operation{}, err
		}
	}
	baseline, err := operation.NewEnvironmentBaselineSnapshot(runtime.Observed)
	if err != nil {
		return operation.Operation{}, err
	}
	workflow, err := environmentOperationWorkflow(candidate)
	if err != nil {
		return operation.Operation{}, err
	}
	target := operation.Target{Kind: candidate.Target.Kind, Name: candidate.Target.Name, Role: "worker", VagrantMachine: candidate.Target.Name}
	if candidate.Target.Kind == "Cluster" {
		target = operation.Target{Kind: "Cluster", Name: "cluster", Role: "cluster"}
	}
	intent := operation.Operation{OperationID: claim.OperationID, CreatedAt: createdAt.UTC().Format(time.RFC3339Nano), RequestID: request.RequestID, CLIVersion: request.CLIVersion, PlanBinding: operation.PlanBinding{PlanID: candidate.PlanID, PlanDigest: candidate.PlanDigest}, ApprovalBinding: operation.ApprovalBinding{ApprovalID: approved.ApprovalID, ApprovalDigest: approved.ApprovalDigest}, ClaimBinding: operation.ClaimBinding{ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt}, EnvironmentBinding: operation.EnvironmentBinding{EnvironmentID: deployment.EnvironmentID, WorkspaceDigest: workspaceDigest, ManagedEnvironmentDigest: candidate.Basis.ManagedStateDigest}, Action: candidate.Action, RiskLevel: candidate.RiskLevel, Scope: candidate.ApprovalScope, Target: target, Basis: candidate.Basis, Baseline: baseline, Fencing: operation.Fencing{LockID: lease.LockID, Token: lease.Token}, Executor: operation.Executor{EnvironmentBinding: binding}, Workflow: workflow}
	return operation.NewIntent(intent)
}

func environmentOperationWorkflow(candidate upmplan.Plan) ([]operation.WorkflowStep, error) {
	if err := upmplan.ValidateActionContract(candidate); err != nil {
		return nil, err
	}
	result := make([]operation.WorkflowStep, 0, len(candidate.Steps))
	for _, step := range candidate.Steps {
		code, command := "", ""
		switch step.Code {
		case "VAGRANT_UP_PROVISION":
			code, command = operation.StepCodeClusterProvision, operation.CommandVagrantProvision
		case "VAGRANT_DESTROY_CLUSTER":
			code, command = operation.StepCodeClusterDestroy, operation.CommandVagrantDestroy
		case "VAGRANT_UP_NO_PROVISION":
			code, command = operation.StepCodeNodeAddVM, operation.CommandVagrantStart
		case "VAGRANT_GUEST_BASELINE":
			code, command = operation.StepCodeNodeAddGuestBaseline, operation.CommandVagrantGuestBaseline
		case "KUBESPRAY_FACTS":
			code, command = operation.StepCodeNodeAddFacts, operation.CommandKubesprayFacts
		case "KUBESPRAY_SCALE":
			code, command = operation.StepCodeNodeAddScale, operation.CommandKubesprayScale
		case "KUBECTL_DRAIN_NODE":
			code, command = operation.StepCodeNodeDrain, operation.CommandKubectlDrain
		case "KUBESPRAY_REMOVE_NODE":
			code, command = operation.StepCodeNodeRemoveKubespray, operation.CommandKubesprayRemoveNode
		case "VAGRANT_DESTROY_NODE":
			code, command = operation.StepCodeNodeRemoveVM, operation.CommandVagrantDestroy
		case "VAGRANT_DESTROY_NODE_RECOVERY":
			code, command = operation.StepCodeNodeAddRecoveryVM, operation.CommandVagrantDestroy
		case "RECONCILE_NODE_REMOVE_TOPOLOGY":
			code, command = operation.StepCodeNodeRemoveRecoveryTopology, operation.CommandStateTopologyReconcile
		case "VERIFY_CLUSTER":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		case "VERIFY_CLUSTER_ABSENT":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		case "VERIFY_NODE_ADD":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		case "VERIFY_NODE_REMOVE":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		case "VERIFY_NODE_ADD_RECOVERY":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		case "VERIFY_NODE_REMOVE_RECOVERY":
			code, command = operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify
		default:
			return nil, fmt.Errorf("environment Plan contains unsupported operation step %q", step.Code)
		}
		result = append(result, operation.WorkflowStep{StepID: fmt.Sprintf("environment-%02d", len(result)+1), StepCode: code, CommandKind: command, Resource: step.Resource, RequiredReceipt: operation.ReceiptCommand})
	}
	return result, nil
}

func (s *Service) continueEnvironmentApply(ctx context.Context, cwd string, candidate upmplan.Plan, approved approval.Approval, claim admission.PlanClaim, intent operation.Operation, runtime environmentRuntime, request ApplyRequest, requestedAt time.Time, lease *envlock.Lease, store *operation.Store, admissionStore *admission.Store, clock func() time.Time) (ApplyResult, *Error) {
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
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "BLOCKED", "NOT_STARTED", "ENVIRONMENT_LEASE_INVALID", "the environment lease changed before execution", []string{"no external command was run"}, clock)
	}
	// Reobserve once after Claim publication. This is the final no-side-effect
	// boundary and prevents a stale admission observation from reaching Vagrant.
	fresh, appErr := s.environmentRuntimeObservation(ctx, runtime.Deployment, candidate, true)
	if appErr != nil || fresh.Digest != candidate.Basis.ObservedStateDigest {
		message := "fresh environment observation changed before execution"
		if appErr != nil {
			message = appErr.Message
		}
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "EXECUTION_BOUNDARY_DRIFT", message, []string{"no external command was run"}, clock)
	}
	runtime = fresh
	if candidate.Action == upmplan.ActionNodeRemoveRecovery {
		if proofErr := verifyNodeRemoveRecoveryDestroyProof(runtime.Deployment.Workspace, candidate.EnvironmentID, candidate.Target.Name, candidate.RecoveryOfOperationID, runtime.Observed, runtime.Digest, clock().UTC()); proofErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", proofErr.Code, proofErr.Message, []string{"old node.remove destroy proof failed at the final execution boundary"}, clock)
		}
	}
	if candidate.Action == upmplan.ActionNodeAddRecovery && nodeAddRecoveryPlanNeedsKubespray(candidate) {
		if disruptionErr := s.verifyNodeAddRecoveryDisruptionDigest(ctx, runtime, candidate.Target.Name, candidate.Basis.DisruptionDigest); disruptionErr != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", disruptionErr.Code, disruptionErr.Message, []string{"no recovery command was run"}, clock)
		}
	}
	pre := environmentObservationPayload("PRE_EXECUTION", runtime, intent.Target.Name, true, clock())
	if _, _, err := store.Append(intent.OperationID, 1, clock(), pre); err != nil {
		return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
	}
	env, envErr := s.mutationEnv()
	if envErr != nil {
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "MUTATION_ENVIRONMENT_INVALID", "the fixed mutation environment could not be established", []string{"no external command was run"}, clock)
	}
	completed := 0
	for _, step := range intent.Workflow {
		if err := lease.Validate(); err != nil {
			status := environmentSideEffectTerminalStatus(step.StepCode, "INTERRUPTED")
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed at a command boundary", []string{"do not replay the environment workflow"}, clock)
		}
		current, observationErr := s.environmentRuntimeObservation(ctx, runtime.Deployment, candidate, false)
		if observationErr != nil {
			status := environmentSideEffectTerminalStatus(step.StepCode, "INTERRUPTED")
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, "MAY_HAVE_STARTED", "ENVIRONMENT_OBSERVATION_FAILED", observationErr.Message, []string{"inspect the durable Operation and environment state"}, clock)
		}
		runtime = current
		if err := s.environmentStepPrecondition(candidate, intent, step, runtime, completed); err != nil {
			status, sideEffect := "FAILED", "NOT_STARTED"
			if completed > 0 {
				status, sideEffect = "PARTIAL", "MAY_HAVE_STARTED"
			}
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, "ENVIRONMENT_STEP_PRECONDITION_FAILED", err.Message, []string{"the next fixed command was not run"}, clock)
		}

		startedAt := clock()
		if _, _, err := store.Append(intent.OperationID, 1, startedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: startedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if err := lease.Validate(); err != nil {
			status := environmentSideEffectTerminalStatus(step.StepCode, "INTERRUPTED")
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed immediately before an environment command", []string{"do not replay the step"}, clock)
		}
		if step.StepCode == operation.StepCodeNodeAddGuestBaseline {
			expectation, expectationErr := environmentGuestBaselineExpectation(runtime)
			if expectationErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_STORAGE_PRECONDITION_FAILED", expectationErr.Error(), []string{"the Guest Baseline command was not run"}, clock)
			}
			if expectation.RequireVolumeGroup {
				storage, storageErr := s.observeEnvironmentStoragePrecondition(ctx, runtime, step.Resource, expectation, getenvironment.Environment(env))
				storagePayload := environmentObservationPayload("STORAGE_PRECONDITION", runtime, step.Resource, storage.Complete, clock())
				storagePayload.Target.StoragePrecondition = storage
				storageDigest, digestErr := upmdigest.Sum(struct {
					RuntimeDigest       string                                   `json:"runtimeDigest"`
					StoragePrecondition operation.StoragePreconditionObservation `json:"storagePrecondition"`
				}{RuntimeDigest: runtime.Digest, StoragePrecondition: *storage})
				if digestErr != nil {
					return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_STORAGE_PRECONDITION_FAILED", "storage precondition evidence could not be integrity-bound", []string{"the Guest Baseline command was not run"}, clock)
				}
				storagePayload.ObservedStateDigest = storageDigest
				if _, _, err := store.Append(intent.OperationID, 1, clock(), storagePayload); err != nil {
					return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
				}
				if storageErr != nil || !storage.Complete {
					message := "storage precondition observation did not prove the exact declared blank data disks"
					if len(storage.Findings) > 0 {
						message = strings.Join(storage.Findings, "; ")
					}
					return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_STORAGE_PRECONDITION_FAILED", message, []string{"structured read-only evidence is durable; the Guest Baseline command, facts and scale were not run"}, clock)
				}
			}
		}
		// Vagrant must see the newly declared node. The config change is still
		// atomic and digest-checked against the Plan; it is part of node.add's
		// admitted workflow, never a caller-supplied edit.
		if step.StepCode == operation.StepCodeNodeAddVM {
			if _, err := s.updateEnvironmentNodeCount(runtime.Deployment, candidate, runtime.Config.NodeCount+1); err != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "CONFIG_UPDATE_FAILED", err.Error(), []string{"no Vagrant command was run"}, clock)
			}
			typedDigest, err := syncEnvironmentConfigNodeCount(runtime.Deployment, candidate, runtime.Config.NodeCount+1)
			if err != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "FAILED", "NOT_STARTED", "ENVIRONMENT_CONFIG_UPDATE_FAILED", err.Error(), []string{"config.rb was not executed; repair the typed topology before retrying"}, clock)
			}
			// The immutable Operation and Plan retain the pre-mutation basis.
			// This local candidate copy is only the expected post-publication
			// digest used by subsequent observation boundaries in this one
			// admitted workflow.
			candidate.Basis.EnvironmentConfigDigest = typedDigest
		}
		command, commandErr := s.executeEnvironmentStep(ctx, step, runtime, intent, env)
		receipt, receiptErr := appendLifecycleCommandReceipt(store, intent.OperationID, step.StepID, command, clock)
		if receiptErr != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), receiptErr)
		}
		var topologyPublicationDigest string
		if err := lease.Validate(); err != nil {
			status := environmentSideEffectTerminalStatus(step.StepCode, "INTERRUPTED")
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, "MAY_HAVE_STARTED", "ENVIRONMENT_LEASE_LOST", "the environment lease changed after a command receipt", []string{"inspect the command receipt; do not replay"}, clock)
		}
		// Kubespray may intentionally regenerate the bound admin.conf while
		// provisioning or destroying the cluster. The command receipt is already
		// durable at this point, so refresh only these explicit generated-file
		// bindings before the next strict Managed Environment observation. Config,
		// topology, and all other identity files remain digest-bound and are never
		// refreshed here.
		if command.Started && environmentGeneratedFilesMayChange(candidate.Action, step.StepCode) {
			if err := s.refreshEnvironmentGeneratedFiles(runtime.Deployment); err != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "INTERRUPTED", "MAY_HAVE_STARTED", "MANAGED_STATE_UPDATE_FAILED", err.Error(), []string{"the command receipt is durable; inspect generated-file state before retrying"}, clock)
			}
		}

		// A successful add VM creates a new identity before Kubespray scale. Bind
		// it immediately so all subsequent observations are managed and strict.
		if step.StepCode == operation.StepCodeNodeAddVM && command.successfulExit() {
			addedMachine, err := s.bindAddedMachine(ctx, runtime.Deployment, candidate, runtime.Config.NodeCount+1)
			if err != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "MANAGED_STATE_UPDATE_FAILED", err.Error(), []string{"the new VM may exist; do not replay the Vagrant step"}, clock)
			}
			if err := s.bindAddedInventory(runtime.Deployment, candidate, runtime.Config, addedMachine, env); err != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "INVENTORY_UPDATE_FAILED", err.Error(), []string{"the new VM identity is bound; repair the inventory through a new recovery Plan before retrying"}, clock)
			}
		}
		if step.StepCode == operation.StepCodeNodeRemoveRecoveryTopology && command.successfulExit() {
			var err error
			topologyPublicationDigest, err = reconcileNodeTopologyPublication(runtime, candidate, intent, lease)
			if err != nil {
				var pending *nodeRecoveryPublicationPendingError
				if errors.As(err, &pending) {
					return publicationPendingAfterIntent(request, requestedAt, store, claim, clock(), err)
				}
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "TOPOLOGY_UPDATE_FAILED", err.Error(), []string{"the recovery command receipt is durable; no external command may be replayed"}, clock)
			}
		}
		post, postErr := s.environmentRuntimeObservation(ctx, runtime.Deployment, candidate, false)
		if postErr != nil {
			status := environmentSideEffectTerminalStatus(step.StepCode, "INTERRUPTED")
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, "MAY_HAVE_STARTED", "ENVIRONMENT_POSTCONDITION_UNKNOWN", postErr.Message, []string{"the command receipt is durable but final state is unknown"}, clock)
		}
		runtime = post
		postconditionComplete, postMessage := s.environmentStepPostcondition(candidate, intent, step, runtime)
		var guestBaseline *operation.GuestBaselineObservation
		if step.StepCode == operation.StepCodeNodeAddGuestBaseline && command.successfulExit() {
			guestBaseline, err = s.waitForEnvironmentGuestBaseline(ctx, runtime, step.Resource, getenvironment.Environment(env))
			if err != nil {
				postconditionComplete = false
				postMessage = "Guest Baseline observation failed"
			} else if guestBaseline == nil || !guestBaseline.Complete {
				postconditionComplete = false
				postMessage = "Guest Baseline did not satisfy the fixed configuration"
				if guestBaseline != nil && len(guestBaseline.Findings) > 0 {
					postMessage = strings.Join(guestBaseline.Findings, "; ")
				}
			}
		}
		var verificationHealth postconditionEvidence
		if step.StepCode == operation.StepCodeEnvironmentVerify {
			verificationHealth = s.environmentVerificationEvidence(ctx, candidate, intent, step, runtime)
			postconditionComplete = verificationHealth.Complete
			postMessage = environmentVerificationFailureMessage(verificationHealth)
		}
		// Vagrant/Ansible may return only after the guest-side service has been
		// started, while the Kubernetes API and CNI DaemonSet still need a short
		// convergence window.  Once a command has exited successfully, wait for
		// the fixed postcondition instead of converting that normal asynchronous
		// transition into a false PARTIAL result.  We never rerun the command and
		// a non-zero/unknown command outcome remains a failure regardless of a
		// later healthy observation.
		if command.successfulExit() && !postconditionComplete && step.StepCode != operation.StepCodeEnvironmentVerify && step.StepCode != operation.StepCodeNodeAddGuestBaseline {
			var waited environmentRuntime
			waited, postconditionComplete, postMessage = s.waitForEnvironmentStepPostcondition(ctx, runtime.Deployment, candidate, intent, step, runtime)
			if waited.Deployment.Workspace != "" {
				runtime = waited
			}
		}
		if command.successfulExit() && !postconditionComplete && step.StepCode == operation.StepCodeEnvironmentVerify {
			var waited environmentRuntime
			waited, postconditionComplete, postMessage = s.waitForEnvironmentVerification(ctx, runtime.Deployment, candidate, intent, step, runtime)
			if waited.Deployment.Workspace != "" {
				runtime = waited
			}
			verificationHealth = s.environmentVerificationEvidence(ctx, candidate, intent, step, runtime)
			postconditionComplete = verificationHealth.Complete
			postMessage = environmentVerificationFailureMessage(verificationHealth)
		}
		// A healthy-looking observation cannot turn a failed or indeterminate
		// process boundary into a successful step.  The command receipt and the
		// fresh postcondition are a single proof: both must hold before a durable
		// STEP_COMPLETED event is allowed.  This is especially important for
		// Vagrant/Ansible, where a process may report an error after making a
		// partial external change.
		complete := command.successfulExit() && postconditionComplete
		// Vagrant destroy is the last external boundary of node.remove. Only
		// after its receipt and absence proof do we publish the lower configured
		// topology; the old config remains in force for Kubespray remove-node.
		if step.StepCode == operation.StepCodeNodeRemoveVM && complete && command.successfulExit() {
			var err error
			topologyPublicationDigest, err = reconcileNodeTopologyPublication(runtime, candidate, intent, lease)
			if err != nil {
				var pending *nodeRecoveryPublicationPendingError
				if errors.As(err, &pending) {
					return publicationPendingAfterIntent(request, requestedAt, store, claim, clock(), err)
				}
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "TOPOLOGY_UPDATE_FAILED", err.Error(), []string{"the VM destroy receipt is durable; no external command may be replayed"}, clock)
			}
			if typedBinding, typedErr := loadEnvironmentConfigBinding(runtime.Deployment); typedErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_CONFIG_UPDATE_FAILED", typedErr.Message, []string{"the VM destroy receipt is durable; repair the typed topology through a new audited recovery"}, clock)
			} else {
				candidate.Basis.EnvironmentConfigDigest = typedBinding.Digest
			}
			updated, updateErr := s.environmentRuntimeObservation(ctx, runtime.Deployment, candidate, false)
			if updateErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_POSTCONDITION_UNKNOWN", updateErr.Message, []string{"the node was destroyed but the reduced topology could not be observed"}, clock)
			}
			runtime = updated
		}
		if step.StepCode == operation.StepCodeNodeAddRecoveryVM && complete && command.successfulExit() {
			var err error
			topologyPublicationDigest, err = reconcileNodeTopologyPublication(runtime, candidate, intent, lease)
			if err != nil {
				var pending *nodeRecoveryPublicationPendingError
				if errors.As(err, &pending) {
					return publicationPendingAfterIntent(request, requestedAt, store, claim, clock(), err)
				}
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "RECOVERY_STATE_RESTORE_FAILED", err.Error(), []string{"the VM destroy receipt is durable; no external command may be replayed"}, clock)
			}
			if typedBinding, typedErr := loadEnvironmentConfigBinding(runtime.Deployment); typedErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_CONFIG_UPDATE_FAILED", typedErr.Message, []string{"the recovery publication is committed; inspect the typed topology before retrying"}, clock)
			} else {
				candidate.Basis.EnvironmentConfigDigest = typedBinding.Digest
			}
			updated, updateErr := s.environmentRuntimeObservation(ctx, runtime.Deployment, candidate, false)
			if updateErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_POSTCONDITION_UNKNOWN", updateErr.Message, []string{"the partial VM was destroyed but restored topology could not be observed"}, clock)
			}
			runtime = updated
		}
		postPayload := environmentObservationPayloadWithHealth("POST_EXECUTION", runtime, step.Resource, complete, verificationHealth.CNIHealthy, verificationHealth.CriticalDaemonSetsHealthy, clock())
		postPayload = normalizeClusterDeployObservation(postPayload, candidate, step, complete)
		if guestBaseline != nil {
			postPayload.Target.GuestBaseline = guestBaseline
			baselineDigest, digestErr := upmdigest.Sum(struct {
				RuntimeDigest string                             `json:"runtimeDigest"`
				GuestBaseline operation.GuestBaselineObservation `json:"guestBaseline"`
			}{RuntimeDigest: runtime.Digest, GuestBaseline: *guestBaseline})
			if digestErr != nil {
				return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_POSTCONDITION_UNKNOWN", "Guest Baseline evidence could not be bound to the Operation", []string{"the provision receipt is durable; do not replay it"}, clock)
			}
			postPayload.ObservedStateDigest = baselineDigest
		}
		if topologyPublicationDigest != "" {
			postPayload.TopologyPublicationDigest = &topologyPublicationDigest
			if candidate.Action == upmplan.ActionNodeRemove && step.StepCode == operation.StepCodeNodeRemoveVM {
				// The initial publication uses the immutable Claim/Operation fence.
				// A later crash-only continuation may record a strictly newer token,
				// but it can never create another Claim or replay this VM destroy.
				postPayload.PublicationFencing = &operation.Fencing{LockID: lease.LockID, Token: lease.Token}
			}
		}
		if step.StepCode == operation.StepCodeNodeRemoveKubespray || step.StepCode == operation.StepCodeNodeRemoveVM {
			// The target may legitimately disappear only after the destroy step;
			// the synthetic observation keeps the journal target binding stable.
			postPayload.Target.Name = step.Resource
		}
		postPayload = normalizeNodeRemoveAbsentObservation(postPayload, candidate, step, complete)
		if _, _, err := store.Append(intent.OperationID, 1, clock(), postPayload); err != nil {
			return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
		}
		if complete {
			if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: postPayload.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
				return existingAfterJournalFailure(request, requestedAt, store, claim, clock(), err)
			}
			completed++
			continue
		}
		status, sideEffect, reason, message := environmentStepFailure(command, commandErr, completed, postMessage)
		// NODE_ADD_VM has already completed before this boundary. Every Guest
		// Baseline failure therefore leaves a possibly modified guest, including
		// timeout, signal and unknown process outcomes. The dedicated R3 contract
		// must classify all of them as PARTIAL; INTERRUPTED is not precise enough
		// because recovery must treat the baseline mutation as potentially started.
		if step.StepCode == operation.StepCodeNodeAddGuestBaseline {
			status, sideEffect, reason = environmentSideEffectTerminalStatus(step.StepCode, status), "MAY_HAVE_STARTED", "ENVIRONMENT_GUEST_BASELINE_FAILED"
			if command.successfulExit() {
				message = postMessage
			}
		}
		return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, status, sideEffect, reason, message, []string{"no automatic rollback or replay was attempted"}, clock)
	}

	// node.remove's four-file publication already made state.json the final
	// canonical artifact. Replacing it again here would add an unaudited crash
	// boundary after the committed manifest, so only the other workflows retain
	// the historical finalization path.
	if candidate.Action != upmplan.ActionNodeRemove {
		if err := s.finalizeEnvironmentState(runtime, candidate); err != nil {
			return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "PARTIAL", "MAY_HAVE_STARTED", "MANAGED_STATE_UPDATE_FAILED", err.Error(), []string{"external changes may have completed; repair the bound state before retrying"}, clock)
		}
	}
	return s.terminalAfterIntent(request, requestedAt, store, intent, &claim, "SUCCEEDED", "STARTED", "ENVIRONMENT_WORKFLOW_SUCCEEDED", "every fixed environment command and postcondition completed", []string{"managed state and topology bindings were updated atomically"}, clock)
}

func validateNodeRemoveRecoveryBoundary(runtime environmentRuntime, candidate upmplan.Plan) error {
	if candidate.Action != upmplan.ActionNodeRemoveRecovery {
		return fmt.Errorf("recovery Plan action is not node.remove.recover")
	}
	if runtime.Config.NodeCount < 3 || candidate.Target.Name != fmt.Sprintf("%s-%d", runtime.Config.Prefix, runtime.Config.NodeCount+1) {
		return fmt.Errorf("recovery target is not the removed tail after the current config")
	}
	if !inventoryContainsNode(runtime.Inventory, candidate.Target.Name) {
		return fmt.Errorf("generated inventory does not contain the removed tail declaration")
	}
	if target, found := findMachine(runtime.Observed, candidate.Target.Name); found {
		// The stale Managed State binding is expected at this recovery boundary;
		// only a live Vagrant/libvirt power state or a present Kubernetes Node is
		// unsafe. The identity is removed by the recovery publication itself.
		if target.LibvirtState == "running" || target.VagrantState == "running" || target.Kubernetes.Present {
			return fmt.Errorf("removed tail still has a live VM or Kubernetes Node identity")
		}
	}
	return nil
}

// waitForEnvironmentStepPostcondition observes a fixed environment workflow
// step until its already-started external command's postcondition is proven or
// the bounded postcondition window expires.  It is deliberately observation
// only: no Vagrant, Ansible, kubectl, or replay path is reachable here.
func (s *Service) waitForEnvironmentStepPostcondition(ctx context.Context, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, initial environmentRuntime) (environmentRuntime, bool, string) {
	current := initial
	if complete, message := s.environmentStepPostcondition(candidate, intent, step, current); complete {
		return current, true, ""
	} else if message != "" {
		// Keep the latest useful reason while polling.  It is replaced by a
		// fresher observation below when the condition remains unmet.
		_ = message
	}
	deadline := time.Now().Add(environmentPostTimeout)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return current, false, "postcondition observation was cancelled"
		case <-ticker.C:
			if time.Now().After(deadline) {
				return current, false, "environment postcondition did not converge before the bounded wait expired"
			}
			observed, appErr := s.environmentRuntimeObservation(ctx, deployment, candidate, false)
			if appErr != nil {
				return current, false, appErr.Message
			}
			current = observed
			complete, message := s.environmentStepPostcondition(candidate, intent, step, current)
			if complete {
				return current, true, ""
			}
			if message != "" {
				// The caller only needs the final stable reason on timeout.
				_ = message
			}
		}
	}
}

// waitForEnvironmentVerification gives Kubernetes CNI and critical
// DaemonSets a bounded convergence window after the last mutating step.  It
// re-observes the workspace and reruns only the fixed health checker; it never
// replays Vagrant, Kubespray, or kubectl mutation commands.
func (s *Service) waitForEnvironmentVerification(ctx context.Context, deployment upmcontext.Deployment, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, initial environmentRuntime) (environmentRuntime, bool, string) {
	current := initial
	evidence := s.environmentVerificationEvidence(ctx, candidate, intent, step, current)
	if evidence.Complete {
		return current, true, ""
	}
	deadline := time.Now().Add(environmentPostTimeout)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return current, false, "environment verification observation was cancelled"
		case <-ticker.C:
			if time.Now().After(deadline) {
				return current, false, environmentVerificationFailureMessage(evidence)
			}
			observed, appErr := s.environmentRuntimeObservation(ctx, deployment, candidate, false)
			if appErr != nil {
				return current, false, appErr.Message
			}
			current = observed
			evidence = s.environmentVerificationEvidence(ctx, candidate, intent, step, current)
			if evidence.Complete {
				return current, true, ""
			}
		}
	}
}

func environmentGeneratedFilesMayChange(action, stepCode string) bool {
	switch action {
	case upmplan.ActionClusterDeploy:
		return stepCode == operation.StepCodeClusterProvision
	case upmplan.ActionClusterDestroy:
		return stepCode == operation.StepCodeClusterDestroy
	default:
		return false
	}
}

func (s *Service) refreshEnvironmentGeneratedFiles(deployment upmcontext.Deployment) error {
	store := managedenv.NewStore(deployment.Workspace)
	expected, err := store.Read()
	if err != nil {
		return err
	}
	next, err := managedenv.RefreshGeneratedFileDigests(deployment.Workspace, expected, environmentGeneratedFilePaths)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(expected, next) {
		return nil
	}
	_, err = store.Replace(expected, next)
	return err
}

func (s *Service) environmentStepPrecondition(candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, runtime environmentRuntime, completed int) *Error {
	switch step.StepCode {
	case operation.StepCodeClusterProvision:
		if candidate.Action != upmplan.ActionClusterDeploy {
			return applyError("UPMCTL_OPERATION_INVALID", "cluster provision step is not valid for this action", "inspect immutable Operation integrity", 3)
		}
	case operation.StepCodeClusterDestroy:
		if candidate.Action != upmplan.ActionClusterDestroy || len(managedMachines(runtime.Observed)) == 0 {
			return applyError("UPMCTL_CLUSTER_DESTROY_PRECONDITION_FAILED", "cluster destroy requires an observed active managed cluster", "inspect current cluster state before retrying", 3)
		}
		if runtime.Deployment.Status == "DESTROYED" && !failedDeployResidualDestroySafe(runtime) {
			return applyError("UPMCTL_CLUSTER_DESTROY_RECOVERY_UNSAFE", "cluster destroy residual topology is no longer exactly bound to the failed deploy recovery boundary", "do not replay or use lower-level tools; generate a new Plan after restoring complete observation", 3)
		}
	case operation.StepCodeNodeAddVM:
		if candidate.Action != upmplan.ActionNodeAdd || completed != 0 {
			return applyError("UPMCTL_OPERATION_INVALID", "node add VM step is out of order", "inspect immutable Operation integrity", 3)
		}
	case operation.StepCodeNodeAddGuestBaseline:
		if candidate.Action != upmplan.ActionNodeAdd || completed != 1 {
			return applyError("UPMCTL_NODE_ADD_PRECONDITION_FAILED", "node add Guest Baseline step requires the new VM receipt", "inspect the Operation instead of replaying Vagrant", 3)
		}
		target, found := findMachine(runtime.Observed, step.Resource)
		if !found || target.Identity.LibvirtUUID == "" || target.VagrantState != "running" || target.Network.SSHState != "reachable" {
			return applyError("UPMCTL_NODE_ADD_PRECONDITION_FAILED", "node add Guest Baseline requires the new VM identity and SSH reachability", "recover the partial node.add instead of bypassing Guest Baseline", 3)
		}
	case operation.StepCodeNodeAddRecoveryVM:
		// The recovery VM destroy is immediately before the final synthetic
		// verification step.  A recovery Plan may optionally prepend
		// KUBESPRAY_REMOVE_NODE, so the number of completed steps at this
		// boundary is workflow length minus the destroy and verify steps, not
		// workflow length minus one.
		if candidate.Action != upmplan.ActionNodeAddRecovery || completed != len(intent.Workflow)-2 {
			return applyError("UPMCTL_RECOVERY_OPERATION_INVALID", "node add recovery VM step is out of order", "inspect immutable recovery Operation integrity", 3)
		}
		target, found := findMachine(runtime.Observed, step.Resource)
		if !found || target.Identity.LibvirtUUID == "" || (target.VagrantState != "running" && target.LibvirtState != "running" && target.VagrantState != "poweroff" && target.LibvirtState != "shut off") {
			return applyError("UPMCTL_RECOVERY_TARGET_INVALID", "the partial tail VM changed before recovery execution", "generate a fresh recovery Plan after re-observing the target", 3)
		}
	case operation.StepCodeNodeAddFacts:
		if candidate.Action != upmplan.ActionNodeAdd || completed != 2 {
			return applyError("UPMCTL_NODE_ADD_PRECONDITION_FAILED", "node add facts requires the durable Guest Baseline receipt", "inspect the Operation instead of bypassing Guest Baseline", 3)
		}
	case operation.StepCodeNodeAddScale:
		if candidate.Action != upmplan.ActionNodeAdd || completed != 3 {
			return applyError("UPMCTL_NODE_ADD_PRECONDITION_FAILED", "node add scale requires the durable facts receipt", "inspect the Operation instead of replaying Kubespray", 3)
		}
	case operation.StepCodeNodeDrain:
		if candidate.Action != upmplan.ActionNodeRemove || completed != 0 {
			return applyError("UPMCTL_NODE_REMOVE_PRECONDITION_FAILED", "node remove drain step is out of order", "inspect immutable Operation integrity", 3)
		}
	case operation.StepCodeNodeRemoveKubespray:
		if candidate.Action == upmplan.ActionNodeRemove {
			if completed < 1 {
				return applyError("UPMCTL_NODE_REMOVE_PRECONDITION_FAILED", "Kubespray remove-node requires the durable drain receipt", "inspect the Operation instead of replaying drain", 3)
			}
		} else if candidate.Action == upmplan.ActionNodeAddRecovery {
			if completed != 0 {
				return applyError("UPMCTL_RECOVERY_OPERATION_INVALID", "recovery remove-node step is out of order", "inspect the immutable recovery Operation", 3)
			}
		} else {
			return applyError("UPMCTL_OPERATION_INVALID", "Kubespray remove-node is not valid for this action", "inspect immutable Operation integrity", 3)
		}
	case operation.StepCodeNodeRemoveVM:
		if candidate.Action != upmplan.ActionNodeRemove || completed < 2 {
			return applyError("UPMCTL_NODE_REMOVE_PRECONDITION_FAILED", "Vagrant destroy requires the durable Kubespray remove receipt", "inspect the Operation instead of replaying remove-node", 3)
		}
		// remove_node.yml is not a VM-removal proof.  Before the destructive
		// Vagrant boundary, require a reachable Kubernetes API and an explicit
		// absence witness for both the target Node name and UID.  If the API is
		// unavailable or the Node still exists, fail closed and never destroy the
		// guest.
		if runtime.Observed.Sources.KubernetesAPI != "reachable" {
			return applyError("UPMCTL_NODE_REMOVE_KUBERNETES_API_UNAVAILABLE", "Kubernetes API reachability is required before destroying the removed node VM", "restore read-only Kubernetes API observation and generate a new Plan if the basis changed", 3)
		}
		target, found := findMachine(runtime.Observed, step.Resource)
		if !found || target.Kubernetes.Present || target.Identity.KubernetesNode != "" || target.Identity.KubernetesNodeUID != "" {
			return applyError("UPMCTL_NODE_REMOVE_NODE_STILL_PRESENT", fmt.Sprintf("Kubernetes Node %q and its UID have not both been proven absent", step.Resource), "do not destroy the VM; wait for remove_node.yml convergence and re-observe the API", 3)
		}
	case operation.StepCodeNodeRemoveRecoveryTopology:
		if candidate.Action != upmplan.ActionNodeRemoveRecovery || completed != 0 {
			return applyError("UPMCTL_RECOVERY_OPERATION_INVALID", "node.remove topology recovery is out of order", "inspect the immutable recovery Operation", 3)
		}
		if err := validateNodeRemoveRecoveryBoundary(runtime, candidate); err != nil {
			return applyError("UPMCTL_RECOVERY_PRECONDITION_FAILED", err.Error(), "re-observe the removed tail and generate a fresh recovery Plan", 3)
		}
	case operation.StepCodeEnvironmentVerify:
		if completed != len(intent.Workflow)-1 {
			return applyError("UPMCTL_ENVIRONMENT_VERIFY_OUT_OF_ORDER", "environment verification must be the final fixed workflow step", "inspect immutable Operation integrity", 3)
		}
	default:
		return applyError("UPMCTL_OPERATION_INVALID", "environment Operation contains an unsupported workflow step", "inspect immutable Operation integrity", 3)
	}
	_ = intent
	return nil
}

func (s *Service) executeEnvironmentStep(ctx context.Context, step operation.WorkflowStep, runtime environmentRuntime, intent operation.Operation, env vmstart.Environment) (lifecycleCommandEvidence, error) {
	if s.environmentExecutor == nil {
		return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, getenvironment.ErrRunnerRequired
	}
	requestEnv := getenvironment.Environment(env)
	var result getenvironment.Result
	var err error
	switch step.StepCode {
	case operation.StepCodeEnvironmentVerify:
		// Verification is intentionally represented as a durable command
		// boundary, but it never invokes Vagrant, Ansible, kubectl, or a shell.
		// The fresh runtime observation plus the action-specific cluster health
		// proof is the command's input/output.  A non-zero synthetic
		// receipt keeps a failed verification auditable without pretending that
		// an external command ran.
		evidence := s.environmentVerificationEvidence(ctx, upmplan.Plan{Action: intent.Action}, intent, step, runtime)
		if !evidence.Complete {
			message := environmentVerificationFailureMessage(evidence)
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeExited), ExitCode: intPointer(1), Started: true, Stderr: message}, fmt.Errorf("environment verification failed: %s", message)
		}
		zero := 0
		return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeExited), ExitCode: &zero, Started: true}, nil
	case operation.StepCodeNodeRemoveRecoveryTopology:
		zero := 0
		return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeExited), ExitCode: &zero, Started: true}, nil
	case operation.StepCodeClusterProvision:
		ansibleExecutable, resolveErr := resolveClusterDeployAnsibleExecutable(runtime.Deployment.Workspace, s.ansibleExecutable)
		if resolveErr != nil {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, resolveErr
		}
		ansibleDigest, digestErr := upmdigest.Sum(ansibleExecutable)
		if digestErr != nil || intent.Executor.EnvironmentBinding == nil || ansibleDigest != intent.Executor.EnvironmentBinding.AnsibleExecutablePathDigest {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("cluster.deploy Ansible executable binding changed before execution")
		}
		result, err = s.environmentExecutor.Provision(ctx, s.vagrantExecutable, ansibleExecutable, runtime.Deployment.Workspace, requestEnv)
	case operation.StepCodeClusterDestroy:
		result, err = s.environmentExecutor.Destroy(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, requestEnv)
	case operation.StepCodeNodeAddVM:
		result, err = s.environmentExecutor.AddVM(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, step.Resource, requestEnv)
	case operation.StepCodeNodeAddGuestBaseline:
		expectation, expectationErr := environmentGuestBaselineExpectation(runtime)
		if expectationErr != nil {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, expectationErr
		}
		result, err = s.environmentExecutor.GuestBaseline(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, step.Resource, expectation, requestEnv)
	case operation.StepCodeNodeAddFacts:
		result, err = s.environmentExecutor.Facts(ctx, s.ansibleExecutable, runtime.Deployment.Workspace, runtime.Inventory.Path, runtime.Deployment.RepositoryRoot, requestEnv)
	case operation.StepCodeNodeAddScale:
		if runtime.Declarative.Spec.Kubernetes.CNI.Name == "cilium" {
			cilium := runtime.Declarative.Spec.Kubernetes.CNI.Cilium
			if cilium == nil {
				return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("typed Cilium configuration is missing")
			}
			poolName, start, stop := "", "", ""
			if cilium.LoadBalancer.PoolName != nil {
				poolName = *cilium.LoadBalancer.PoolName
			}
			if cilium.LoadBalancer.Start != nil {
				start = *cilium.LoadBalancer.Start
			}
			if cilium.LoadBalancer.Stop != nil {
				stop = *cilium.LoadBalancer.Stop
			}
			result, err = s.environmentExecutor.ScaleCilium(ctx, s.ansibleExecutable, runtime.Deployment.Workspace, runtime.Inventory.Path, runtime.Deployment.RepositoryRoot, getenvironment.CiliumScaleOptions{
				KubeProxyReplacement: cilium.KubeProxyReplacement,
				LoadBalancerEnabled:  cilium.LoadBalancer.Enabled,
				PoolName:             poolName,
				Start:                start,
				Stop:                 stop,
			}, requestEnv)
		} else {
			result, err = s.environmentExecutor.Scale(ctx, s.ansibleExecutable, runtime.Deployment.Workspace, runtime.Inventory.Path, runtime.Deployment.RepositoryRoot, requestEnv)
		}
	case operation.StepCodeNodeRemoveKubespray:
		if intent.Action == operation.ActionNodeAddRecovery {
			if appErr := s.verifyNodeAddRecoveryDisruptionDigest(ctx, runtime, step.Resource, intent.Basis.DisruptionDigest); appErr != nil {
				return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("%s: %s", appErr.Code, appErr.Message)
			}
		}
		result, err = s.environmentExecutor.RemoveNode(ctx, s.ansibleExecutable, runtime.Deployment.Workspace, runtime.Inventory.Path, runtime.Deployment.RepositoryRoot, step.Resource, requestEnv)
	case operation.StepCodeNodeRemoveVM:
		result, err = s.environmentExecutor.RemoveVM(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, step.Resource, requestEnv)
	case operation.StepCodeNodeAddRecoveryVM:
		result, err = s.environmentExecutor.RemoveVM(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, step.Resource, requestEnv)
	case operation.StepCodeNodeDrain:
		if s.kubectlMaintenance == nil || s.kubectlExecutable == "" || runtime.Deployment.Kubeconfig == "" {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("node remove drain executor is unavailable")
		}
		disruption, disruptionErr := s.freshEnvironmentDisruption(ctx, runtime, step.Resource)
		if disruptionErr != nil {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, disruptionErr
		}
		machine, found := findMachine(runtime.Observed, step.Resource)
		if !found {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("node remove target %q is not observed", step.Resource)
		}
		nodeIdentity := kubectlmaintenance.NodeIdentity{BaselineName: step.Resource, BaselineUID: machine.Identity.KubernetesNodeUID, BaselineInternalIP: machine.Network.InternalIP, ObservedName: machine.Identity.KubernetesNode, ObservedUID: machine.Identity.KubernetesNodeUID, ObservedInternalIP: machine.Network.InternalIP}
		kubectlEnv, envErr := lifecycleKubectlEnvironment(env)
		if envErr != nil {
			return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, envErr
		}
		request := kubectlmaintenance.Request{Target: step.Resource, RiskLevel: intent.RiskLevel, Topology: runtime.Topology, NodeIdentity: nodeIdentity, KubectlExecutable: s.kubectlExecutable, Kubeconfig: runtime.Deployment.Kubeconfig, Workspace: runtime.Deployment.Workspace, Environment: kubectlEnv}
		value, runErr := s.kubectlMaintenance.DrainForRemoval(ctx, kubectlmaintenance.NodeRemovalDrainRequest{Request: request, VMHealth: machine.Health, NodeReady: machine.Kubernetes.Ready, NodeSchedulable: !machine.Kubernetes.Unschedulable, DisruptionSafe: disruption.Safe, DisruptionDigest: disruption.Digest})
		return lifecycleEvidenceFromKubectl(value), runErr
	default:
		return lifecycleCommandEvidence{Outcome: string(getenvironment.OutcomeStartError)}, fmt.Errorf("unsupported environment step %q", step.StepCode)
	}
	return lifecycleCommandEvidence{Outcome: string(result.Outcome), ExitCode: result.ExitCode, Started: result.Started, Stdout: result.Stdout, Stderr: result.Stderr, StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}, err
}

func intPointer(value int) *int { return &value }

// environmentVerificationEvidence is the final closed, read-only predicate
// for an environment workflow.  VM and Kubernetes Node identity are proven by
// environmentStepPostcondition; deploy/add/remove additionally require the
// cluster-wide CNI and critical-DaemonSet checker.  Destroy and topology
// recovery deliberately do not query an absent Kubernetes API.
func (s *Service) environmentVerificationEvidence(ctx context.Context, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, runtime environmentRuntime) postconditionEvidence {
	complete, message := s.environmentStepPostcondition(candidate, intent, step, runtime)
	evidence := postconditionEvidence{Complete: complete}
	if !complete {
		evidence.Codes = []string{"UPMCTL_ENVIRONMENT_VERIFY_POSTCONDITION_FAILED"}
		if message != "" {
			evidence.Codes = append(evidence.Codes, message)
		}
		return evidence
	}
	switch candidate.Action {
	case upmplan.ActionClusterDeploy, upmplan.ActionNodeAdd, upmplan.ActionNodeRemove:
		if s.environmentVerify == nil {
			return postconditionEvidence{Complete: false, Codes: []string{"UPMCTL_ENVIRONMENT_HEALTH_OBSERVATION_UNAVAILABLE"}}
		}
		health := s.environmentVerify(ctx, runtime.Deployment, runtime.Config, runtime.Observed)
		if health.CNIHealthy == nil || !*health.CNIHealthy {
			health.Codes = append(health.Codes, "UPMCTL_ENVIRONMENT_CNI_UNHEALTHY")
		}
		if health.CriticalDaemonSetsHealthy == nil || !*health.CriticalDaemonSetsHealthy {
			health.Codes = append(health.Codes, "UPMCTL_ENVIRONMENT_DAEMONSET_UNHEALTHY")
		}
		health.Complete = health.Complete && health.CNIHealthy != nil && *health.CNIHealthy && health.CriticalDaemonSetsHealthy != nil && *health.CriticalDaemonSetsHealthy
		return health
	default:
		return evidence
	}
}

func environmentVerificationFailureMessage(evidence postconditionEvidence) string {
	if len(evidence.Codes) > 0 {
		return strings.Join(evidence.Codes, "; ")
	}
	if !evidence.Complete {
		return "environment verification did not satisfy its fixed read-only postconditions"
	}
	return ""
}

func (s *Service) observeEnvironmentGuestBaseline(ctx context.Context, runtime environmentRuntime, node string, env getenvironment.Environment) (*operation.GuestBaselineObservation, error) {
	if s.environmentGuestBaseline == nil {
		return nil, fmt.Errorf("Guest Baseline observer is unavailable")
	}
	expectation, err := environmentGuestBaselineExpectation(runtime)
	if err != nil {
		return nil, err
	}
	state, err := s.environmentGuestBaseline(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, node, expectation, env)
	if err != nil {
		return nil, err
	}
	var expectedVolumeGroup *string
	if expectation.RequireVolumeGroup {
		value := expectation.VolumeGroup
		expectedVolumeGroup = &value
	}
	return &operation.GuestBaselineObservation{
		Complete: state.Complete, ExpectedTimeZone: expectation.TimeZone, TimeZone: state.TimeZone, LocalRTC: state.LocalRTC,
		NTP: state.NTP, NTPSynchronized: state.NTPSynchronized, ChronydActive: state.ChronydActive, ChronydEnabled: state.ChronydEnabled,
		SwapDisabled: state.SwapDisabled, FirewalldInactive: state.FirewalldInactive,
		VolumeGroupRequired: expectation.RequireVolumeGroup, ExpectedVolumeGroup: expectedVolumeGroup, VolumeGroupReady: state.VolumeGroupReady,
		ObservedVolumeGroups: append([]string(nil), state.ObservedVolumeGroups...), Findings: append([]string(nil), state.Findings...),
	}, nil
}

func environmentGuestBaselineExpectation(runtime environmentRuntime) (getenvironment.GuestBaselineExpectation, error) {
	disks := runtime.Declarative.Spec.Virtualization.DataDisks
	expectation := getenvironment.GuestBaselineExpectation{TimeZone: runtime.Declarative.Spec.Virtualization.TimeZone}
	if disks.Enabled && disks.CreateVolumeGroup {
		if disks.VolumeGroup == nil || strings.TrimSpace(*disks.VolumeGroup) == "" || disks.SizeGiB == nil || disks.CountPerWorker < 1 {
			return getenvironment.GuestBaselineExpectation{}, fmt.Errorf("typed Guest Baseline storage expectation is unavailable")
		}
		expectation.RequireVolumeGroup = true
		expectation.VolumeGroup = *disks.VolumeGroup
		expectation.DataDiskCount = disks.CountPerWorker
		expectation.DataDiskSizeGiB = *disks.SizeGiB
	}
	return expectation, nil
}

func (s *Service) observeEnvironmentStoragePrecondition(ctx context.Context, runtime environmentRuntime, node string, expectation getenvironment.GuestBaselineExpectation, env getenvironment.Environment) (*operation.StoragePreconditionObservation, error) {
	expectedBytes := int64(expectation.DataDiskSizeGiB) * 1024 * 1024 * 1024
	failure := func() *operation.StoragePreconditionObservation {
		return &operation.StoragePreconditionObservation{ExpectedCount: expectation.DataDiskCount, ExpectedSizeBytes: expectedBytes, ExpectedVolumeGroup: expectation.VolumeGroup, Findings: []string{"STORAGE_PRECONDITION_OBSERVATION_FAILED"}}
	}
	if s.environmentStoragePrecondition == nil {
		return failure(), fmt.Errorf("storage precondition observer is unavailable")
	}
	state, err := s.environmentStoragePrecondition(ctx, s.vagrantExecutable, runtime.Deployment.Workspace, node, expectation, env)
	if err != nil {
		return failure(), err
	}
	devices := make([]operation.StorageDeviceObservation, 0, len(state.Devices))
	for _, device := range state.Devices {
		devices = append(devices, operation.StorageDeviceObservation{StableID: device.StableID, Device: device.Device, SizeBytes: device.SizeBytes, RootDevice: device.RootDevice, Mounted: device.Mounted, HasSignature: device.HasSignature, ExistingPV: device.ExistingPV, ExistingVG: device.ExistingVG})
	}
	return &operation.StoragePreconditionObservation{Complete: state.Complete, ExpectedCount: state.ExpectedCount, ExpectedSizeBytes: state.ExpectedSizeBytes, ExpectedVolumeGroup: state.ExpectedVolumeGroup, MatchedStableIDCount: state.MatchedStableIDCount, TargetVolumeGroupExists: state.TargetVolumeGroupExists, Devices: devices, Findings: append([]string(nil), state.Findings...)}, nil
}

// waitForEnvironmentGuestBaseline repeats only the fixed read-only Vagrant SSH
// probe. It never replays the shell provisioner, so transient chronyd/NTP
// convergence cannot create a second guest mutation boundary.
func (s *Service) waitForEnvironmentGuestBaseline(ctx context.Context, runtime environmentRuntime, node string, env getenvironment.Environment) (*operation.GuestBaselineObservation, error) {
	timeout, interval := s.postconditionTimeout, s.postconditionInterval
	probeContext := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		probeContext, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	current, lastErr := s.observeEnvironmentGuestBaseline(probeContext, runtime, node, env)
	if lastErr == nil && current != nil && current.Complete {
		return current, nil
	}
	if timeout <= 0 || interval <= 0 || s.postconditionNow == nil || s.postconditionWait == nil {
		return current, lastErr
	}
	deadline := s.postconditionNow().Add(timeout)
	for s.postconditionNow().Before(deadline) {
		if err := s.postconditionWait(probeContext, interval); err != nil {
			return current, err
		}
		observed, err := s.observeEnvironmentGuestBaseline(probeContext, runtime, node, env)
		if observed != nil {
			current = observed
		}
		lastErr = err
		if err == nil && current != nil && current.Complete {
			return current, nil
		}
	}
	return current, lastErr
}

func (s *Service) freshEnvironmentDisruption(ctx context.Context, runtime environmentRuntime, node string) (upmdisruption.Result, error) {
	if s.disruptionChecker == nil || s.kubectlExecutable == "" || runtime.Deployment.Kubeconfig == "" {
		return upmdisruption.Result{}, fmt.Errorf("fresh node disruption observer is unavailable")
	}
	result, err := s.disruptionChecker.Check(ctx, upmdisruption.Request{KubectlExecutable: s.kubectlExecutable, Kubeconfig: runtime.Deployment.Kubeconfig, Node: node, Timeout: 30 * time.Second})
	if err != nil {
		return result, err
	}
	if !result.Safe || !result.Snapshot.Complete {
		return result, fmt.Errorf("node removal disruption precondition is not safe")
	}
	return result, nil
}

func (s *Service) observeNodeAddRecoveryDisruption(ctx context.Context, runtime environmentRuntime, target string) (upmdisruption.Result, *Error) {
	if s.disruptionChecker == nil || s.kubectlExecutable == "" || runtime.Deployment.Kubeconfig == "" {
		return upmdisruption.Result{}, applyError("UPMCTL_RECOVERY_DISRUPTION_UNAVAILABLE", "recover-add requires the canonical Kubernetes disruption observer", "restore kubectl and the bound kubeconfig before planning or executing recovery", 4)
	}
	result, err := s.disruptionChecker.Check(ctx, upmdisruption.Request{KubectlExecutable: s.kubectlExecutable, Kubeconfig: runtime.Deployment.Kubeconfig, Node: target, Timeout: 30 * time.Second})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return result, applyError("UPMCTL_INTERRUPTED", err.Error(), "rerun recovery with a longer outer timeout", 6)
		}
		return result, applyError("UPMCTL_RECOVERY_DISRUPTION_UNAVAILABLE", err.Error(), "restore complete Kubernetes workload and storage observation before retrying", 4)
	}
	if !result.Safe || !result.Snapshot.Complete {
		return result, &Error{Code: "UPMCTL_RECOVERY_DISRUPTION_UNSAFE", Message: "recover-add cannot remove a Kubernetes Node while workload or storage disruption is unsafe", Details: map[string]any{"findings": result.Findings, "disruptionDigest": result.Digest}, Remediation: "resolve the reported workload, PDB, storage, attachment, or capacity blocker and generate a fresh recovery Plan", ExitCode: 3}
	}
	machine, found := findMachine(runtime.Observed, target)
	node := result.Snapshot.TargetNode
	if !found || !machine.Kubernetes.Present || machine.Identity.KubernetesNode != target || machine.Identity.KubernetesNodeUID == "" || node.Name != target || node.UID != machine.Identity.KubernetesNodeUID || !node.Ready || node.ControlPlane {
		return result, applyError("UPMCTL_RECOVERY_TARGET_IDENTITY_DRIFT", "fresh disruption evidence does not match the recovery target Node identity", "investigate Node replacement or identity drift and generate a fresh recovery Plan", 3)
	}
	return result, nil
}

func (s *Service) verifyNodeAddRecoveryDisruption(ctx context.Context, runtime environmentRuntime, target string) *Error {
	_, appErr := s.observeNodeAddRecoveryDisruption(ctx, runtime, target)
	return appErr
}

func (s *Service) verifyNodeAddRecoveryDisruptionDigest(ctx context.Context, runtime environmentRuntime, target, expectedDigest string) *Error {
	result, appErr := s.observeNodeAddRecoveryDisruption(ctx, runtime, target)
	if appErr != nil {
		return appErr
	}
	if expectedDigest == "" || result.Digest != expectedDigest {
		return &Error{Code: "UPMCTL_RECOVERY_DISRUPTION_DRIFT", Message: "fresh recover-add workload and storage evidence does not match the immutable Plan", Details: map[string]any{"expectedDisruptionDigest": expectedDigest, "currentDisruptionDigest": result.Digest}, Remediation: "review the changed workload or storage state and generate a fresh recovery Plan", ExitCode: 3}
	}
	return nil
}

func (s *Service) environmentStepPostcondition(candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, runtime environmentRuntime) (bool, string) {
	if candidate.Action == upmplan.ActionClusterDeploy {
		if step.StepCode != operation.StepCodeClusterProvision && step.StepCode != operation.StepCodeEnvironmentVerify {
			return false, "cluster deploy contains an unexpected step"
		}
		// A deploy from an empty/DESTROYED Managed State intentionally has no
		// bound UUIDs until the first successful provision. The observation layer
		// therefore marks newly created identities as incomplete rather than
		// managed. Prove the fixed expected topology directly here; finalize will
		// atomically bind these identities after the postcondition succeeds.
		return allExpectedHealthy(runtime.Observed, runtime.Config), "cluster VMs or Kubernetes Nodes are not healthy"
	}
	if candidate.Action == upmplan.ActionClusterDestroy {
		if step.StepCode != operation.StepCodeClusterDestroy && step.StepCode != operation.StepCodeEnvironmentVerify {
			return false, "cluster destroy contains an unexpected step"
		}
		if !allExpectedAbsent(runtime.Observed, runtime.Config) {
			return false, "one or more managed cluster VMs are not proven absent"
		}
		return true, ""
	}
	target, found := findMachine(runtime.Observed, step.Resource)
	switch step.StepCode {
	case operation.StepCodeNodeAddVM:
		return found && target.Identity.LibvirtUUID != "" && target.VagrantState == "running" && target.Network.SSHState == "reachable", "the added VM identity or SSH state is not proven"
	case operation.StepCodeNodeAddGuestBaseline:
		return found && target.Identity.LibvirtUUID != "" && target.VagrantState == "running" && target.Network.SSHState == "reachable", "the Guest Baseline target VM is not running and reachable"
	case operation.StepCodeNodeAddRecoveryVM:
		return !found || (target.VagrantState != "running" && target.LibvirtState != "running"), "the partially added VM still appears running"
	case operation.StepCodeNodeAddFacts:
		return found && target.Identity.LibvirtUUID != "" && target.VagrantState == "running", "the added VM is not still running"
	case operation.StepCodeNodeAddScale:
		return found && target.Identity.LibvirtUUID != "" && target.Kubernetes.Present && target.Kubernetes.Ready && target.Network.InternalIP != "" && target.Network.SSHState == "reachable", "the added Kubernetes Node is not Ready"
	case operation.StepCodeNodeDrain:
		return found && target.Identity.LibvirtUUID != "" && target.Kubernetes.Present && target.Kubernetes.Unschedulable, "the node was not observed cordoned after drain"
	case operation.StepCodeNodeRemoveKubespray:
		if runtime.Observed.Sources.KubernetesAPI != "reachable" {
			return false, "Kubernetes API reachability is required to prove the removed Node is absent"
		}
		if !found || target.Identity.LibvirtUUID == "" || target.VagrantState != "running" {
			return false, "the VM disappeared before Kubespray remove-node completed"
		}
		if target.Kubernetes.Present || target.Identity.KubernetesNode != "" || target.Identity.KubernetesNodeUID != "" {
			return false, fmt.Sprintf("Kubernetes Node %q or its UID is still present", step.Resource)
		}
		return true, ""
	case operation.StepCodeNodeRemoveVM:
		if found && (target.Kubernetes.Present || target.Identity.KubernetesNode != "" || target.Identity.KubernetesNodeUID != "") {
			return false, fmt.Sprintf("Kubernetes Node %q or its UID is still present after VM removal", step.Resource)
		}
		return !found || (target.VagrantState != "running" && target.LibvirtState != "running"), "the removed VM still appears running"
	case operation.StepCodeNodeRemoveRecoveryTopology:
		return !found && !inventoryContainsNode(runtime.Inventory, step.Resource), "removed target and generated inventory declaration are absent"
	case operation.StepCodeEnvironmentVerify:
		switch candidate.Action {
		case upmplan.ActionClusterDeploy:
			return allExpectedHealthy(runtime.Observed, runtime.Config), "cluster verification did not prove every expected VM and Kubernetes Node healthy"
		case upmplan.ActionClusterDestroy:
			return allExpectedAbsent(runtime.Observed, runtime.Config), "cluster verification did not prove every expected VM absent"
		case upmplan.ActionNodeAdd:
			return found && target.Identity.LibvirtUUID != "" && target.VagrantState == "running" && target.LibvirtState == "running" && target.Network.SSHState == "reachable" && target.Kubernetes.Present && target.Kubernetes.Ready, "node.add verification did not prove the added Node healthy"
		case upmplan.ActionNodeRemove:
			return runtime.Observed.Sources.KubernetesAPI == "reachable" && (!found || (!target.Kubernetes.Present && target.Identity.KubernetesNode == "" && target.Identity.KubernetesNodeUID == "" && target.VagrantState != "running" && target.LibvirtState != "running")), "node.remove verification did not prove Kubernetes Node and VM absence"
		case upmplan.ActionNodeAddRecovery:
			return !found || (target.VagrantState != "running" && target.LibvirtState != "running" && !target.Kubernetes.Present), "node.add recovery verification did not prove the partial VM absent"
		case upmplan.ActionNodeRemoveRecovery:
			return !found && !inventoryContainsNode(runtime.Inventory, step.Resource), "node.remove recovery verification did not prove topology absence"
		}
		return false, "unsupported environment verification action"
	default:
		return false, "unsupported environment step"
	}
}

func allManagedHealthy(observed vm.List) bool {
	managed := managedMachines(observed)
	if len(managed) == 0 {
		return false
	}
	for _, machine := range managed {
		if machine.Health != "RUNNING_HEALTHY" || machine.VagrantState != "running" || machine.LibvirtState != "running" || machine.Network.SSHState != "reachable" || !machine.Kubernetes.Present || !machine.Kubernetes.Ready {
			return false
		}
	}
	return true
}

func allExpectedHealthy(observed vm.List, config upmconfig.Config) bool {
	expected := config.ExpectedNodes()
	if len(expected) == 0 || len(observed.Machines) != len(expected) {
		return false
	}
	byName := make(map[string]vm.Machine, len(observed.Machines))
	for _, machine := range observed.Machines {
		if !machine.Expected || machine.Name == "" {
			return false
		}
		if _, duplicate := byName[machine.Name]; duplicate {
			return false
		}
		if machine.Identity.VagrantMachine != machine.Name || machine.Identity.LibvirtUUID == "" || machine.VagrantState != "running" || machine.LibvirtState != "running" || machine.Network.SSHState != "reachable" || !machine.Kubernetes.Present || !machine.Kubernetes.Ready {
			return false
		}
		byName[machine.Name] = machine
	}
	for _, node := range expected {
		if _, found := byName[node.Name]; !found {
			return false
		}
	}
	return true
}

func environmentStepFailure(command lifecycleCommandEvidence, commandErr error, completed int, postMessage string) (string, string, string, string) {
	if command.Outcome == "UNKNOWN" || command.Outcome == "TIMED_OUT" || command.Outcome == "SIGNALED" || errors.Is(commandErr, context.Canceled) || errors.Is(commandErr, context.DeadlineExceeded) {
		return "INTERRUPTED", "MAY_HAVE_STARTED", "ENVIRONMENT_COMMAND_OUTCOME_UNKNOWN", "the environment command outcome cannot be proven"
	}
	if command.Outcome == "START_ERROR" && completed == 0 {
		return "FAILED", "NOT_STARTED", "ENVIRONMENT_COMMAND_START_FAILED", "the first environment command could not start"
	}
	if completed > 0 {
		return "PARTIAL", "MAY_HAVE_STARTED", "ENVIRONMENT_COMMAND_FAILED", postMessage
	}
	return "FAILED", "MAY_HAVE_STARTED", "ENVIRONMENT_COMMAND_FAILED", postMessage
}

// environmentSideEffectTerminalStatus centralizes the R3 Guest Baseline rule
// across every exit after NODE_ADD_VM completed. The new VM is already a
// durable side effect, so lease, observation and command uncertainty while
// entering or executing Guest Baseline requires PARTIAL/MAY_HAVE_STARTED.
func environmentSideEffectTerminalStatus(stepCode, fallback string) string {
	if stepCode == operation.StepCodeNodeAddGuestBaseline {
		return "PARTIAL"
	}
	return fallback
}

func environmentObservationPayload(phase string, runtime environmentRuntime, targetName string, complete bool, at time.Time) operation.ObservationRecorded {
	return environmentObservationPayloadWithHealth(phase, runtime, targetName, complete, nil, nil, at)
}

func environmentObservationPayloadWithHealth(phase string, runtime environmentRuntime, targetName string, complete bool, cni, daemons *bool, at time.Time) operation.ObservationRecorded {
	var target vm.Machine
	if targetName != "cluster" {
		var found bool
		target, found = findMachine(runtime.Observed, targetName)
		if !found {
			// node.add intentionally has no target identity before its first
			// Vagrant boundary. Keep the immutable Observation contract valid by
			// recording an explicit absent placeholder rather than a zero-value
			// machine with an empty target name/state.
			target = vm.Machine{
				Name:            targetName,
				Health:          "MISSING",
				VagrantState:    "not_created",
				LibvirtState:    "not_created",
				KubernetesState: "missing",
				Network:         vm.Network{SSHState: "not-applicable"},
				Kubernetes:      vm.Kubernetes{State: "missing"},
			}
		}
	} else {
		// A cluster is not a VM and has no single identity to copy into the
		// journal.  Its observation must nevertheless describe the state that
		// was actually seen at the command boundary.  In particular, deploy
		// begins with an empty topology and destroy ends with one; recording a
		// hard-coded healthy running target here would fabricate audit evidence.
		target = environmentClusterObservation(runtime.Observed)
	}
	payload := observationPayload(phase, target, runtime.Digest, complete, cni, daemons, at)
	if targetName == "cluster" {
		// normalizedKubernetes is intentionally VM-oriented and reports a
		// non-present VM as missing. Preserve the aggregate state selected
		// above so a mixed topology remains unknown rather than falsely
		// asserting that the whole cluster is missing.
		payload.Target.Name = "cluster"
		payload.Target.KubernetesState = target.KubernetesState
	}
	return payload
}

// normalizeNodeRemoveAbsentObservation projects the richer application-layer
// three-source absence proof into the Operation journal's intentionally small
// target schema. A reduced config can make Vagrant represent the destroyed
// tail as an omitted entry with unknown display state; once the caller has
// already proven the step complete, the durable equivalent is the canonical
// MISSING/not_created observation used throughout the journal contract.
func normalizeNodeRemoveAbsentObservation(payload operation.ObservationRecorded, candidate upmplan.Plan, step operation.WorkflowStep, complete bool) operation.ObservationRecorded {
	if !complete || candidate.Action != upmplan.ActionNodeRemove || (step.StepCode != operation.StepCodeNodeRemoveVM && step.StepCode != operation.StepCodeEnvironmentVerify) {
		return payload
	}
	cni := payload.Target.CNIHealthy
	daemons := payload.Target.CriticalDaemonSetsHealthy
	payload.Target = operation.TargetObservation{
		Name: step.Resource, Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created",
		SSHState: "not-applicable", KubernetesState: "missing", CNIHealthy: cni, CriticalDaemonSetsHealthy: daemons,
	}
	return payload
}

// normalizeClusterDeployObservation projects the already-proven expected
// topology into the cluster-shaped journal target. During a deploy from an
// empty or DESTROYED Managed State, each new VM is deliberately marked
// inconsistent until finalizeEnvironmentState binds its UUID. That VM-level
// identity status must not contradict the independent allExpectedHealthy
// proof used to complete CLUSTER_PROVISION and ENVIRONMENT_VERIFY.
func normalizeClusterDeployObservation(payload operation.ObservationRecorded, candidate upmplan.Plan, step operation.WorkflowStep, complete bool) operation.ObservationRecorded {
	if !complete || candidate.Action != upmplan.ActionClusterDeploy ||
		(step.StepCode != operation.StepCodeClusterProvision && step.StepCode != operation.StepCodeEnvironmentVerify) {
		return payload
	}
	cni := payload.Target.CNIHealthy
	daemons := payload.Target.CriticalDaemonSetsHealthy
	payload.Target = operation.TargetObservation{
		Name: "cluster", Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running",
		SSHState: "reachable", KubernetesState: "ready", CNIHealthy: cni, CriticalDaemonSetsHealthy: daemons,
	}
	return payload
}

// environmentClusterObservation creates a conservative aggregate suitable for
// the cluster-shaped target in an environment workflow journal. It is derived
// only from the current VM observation; it never supplies a healthy state just
// because the immutable Plan addresses the cluster as a whole.
func environmentClusterObservation(observed vm.List) vm.Machine {
	missing := func() vm.Machine {
		return vm.Machine{
			Name:            "cluster",
			Health:          "MISSING",
			VagrantState:    "not_created",
			LibvirtState:    "not_created",
			KubernetesState: "missing",
			Network:         vm.Network{SSHState: "not-applicable"},
			Kubernetes:      vm.Kubernetes{State: "missing"},
		}
	}
	unknown := func() vm.Machine {
		return vm.Machine{
			Name:            "cluster",
			Health:          "UNKNOWN",
			VagrantState:    "unknown",
			LibvirtState:    "unknown",
			KubernetesState: "unknown",
			Network:         vm.Network{SSHState: "unknown"},
			Kubernetes:      vm.Kubernetes{State: "unknown"},
		}
	}
	if len(observed.Machines) == 0 {
		return missing()
	}

	count := 0
	allHealthyRunning := true
	allStopped := true
	allAbsent := true
	for _, machine := range observed.Machines {
		if !machine.Expected && !machine.Managed {
			// An out-of-topology observation must not be omitted from the
			// aggregate: it makes the cluster view inconsistent below.
			return vm.Machine{
				Name:            "cluster",
				Health:          "INCONSISTENT",
				VagrantState:    "mixed",
				LibvirtState:    "mixed",
				KubernetesState: "unknown",
				Network:         vm.Network{SSHState: "unknown"},
				Kubernetes:      vm.Kubernetes{State: "unknown"},
			}
		}
		count++
		allHealthyRunning = allHealthyRunning && machine.Health == "RUNNING_HEALTHY" && machine.VagrantState == "running" && machine.LibvirtState == "running" && machine.Network.SSHState == "reachable" && machine.Kubernetes.Present && machine.Kubernetes.Ready
		allStopped = allStopped && machine.Health == "STOPPED" && machine.VagrantState == "poweroff" && machine.LibvirtState == "shut off" && machine.Network.SSHState == "unavailable"
		allAbsent = allAbsent && environmentMachineAbsent(machine)
	}
	if count == 0 || allAbsent {
		return missing()
	}
	if allHealthyRunning {
		return vm.Machine{
			Name:            "cluster",
			Health:          "RUNNING_HEALTHY",
			VagrantState:    "running",
			LibvirtState:    "running",
			KubernetesState: "ready",
			Network:         vm.Network{SSHState: "reachable"},
			Kubernetes:      vm.Kubernetes{Present: true, Ready: true, State: "ready"},
		}
	}
	if allStopped {
		return vm.Machine{
			Name:            "cluster",
			Health:          "STOPPED",
			VagrantState:    "poweroff",
			LibvirtState:    "shut off",
			KubernetesState: "unavailable",
			Network:         vm.Network{SSHState: "unavailable"},
			Kubernetes:      vm.Kubernetes{State: "unavailable"},
		}
	}
	value := unknown()
	value.Health = "INCONSISTENT"
	value.VagrantState = "mixed"
	value.LibvirtState = "mixed"
	return value
}

// environmentMachineAbsent proves that a destroyed VM no longer has a
// Vagrant machine or a libvirt domain.  During cluster.destroy the Managed
// State still contains the old UUID until the postcondition has succeeded and
// finalizeEnvironmentState can atomically publish DESTROYED.  That historical
// binding is not live-domain evidence, so the authoritative signal is the
// freshly observed libvirt inventory rather than Identity.LibvirtUUID.
func environmentMachineAbsent(machine vm.Machine) bool {
	if machine.VagrantState != "not_created" && machine.VagrantState != "not created" {
		return false
	}
	if machine.LibvirtState == "running" || machine.Kubernetes.Present || machine.KubernetesState == "ready" {
		return false
	}
	switch machine.Sources["libvirtInventory"] {
	case "absent":
		return true
	case "":
		// Empty source metadata occurs only in in-memory observation fixtures.
		// Real observations always report observed, absent, or unavailable.
		return machine.Identity.LibvirtUUID == "" && machine.LibvirtID == ""
	default:
		return false
	}
}

func allExpectedAbsent(observed vm.List, config upmconfig.Config) bool {
	expected := config.ExpectedNodes()
	if len(expected) == 0 || len(observed.Machines) != len(expected) {
		return false
	}
	byName := make(map[string]vm.Machine, len(observed.Machines))
	for _, machine := range observed.Machines {
		if !machine.Expected || machine.Name == "" || !environmentMachineAbsent(machine) {
			return false
		}
		if _, duplicate := byName[machine.Name]; duplicate {
			return false
		}
		byName[machine.Name] = machine
	}
	for _, node := range expected {
		if _, found := byName[node.Name]; !found {
			return false
		}
	}
	return true
}

func (s *Service) environmentRuntimeObservation(ctx context.Context, deployment upmcontext.Deployment, candidate upmplan.Plan, requirePlanBasis bool) (environmentRuntime, *Error) {
	if candidate.Action == upmplan.ActionNodeRemoveRecovery {
		return s.nodeRemoveRecoveryRuntimeObservation(ctx, deployment, candidate, requirePlanBasis)
	}
	fresh, appErr := s.DiscoverContext("", deployment.Workspace)
	if appErr != nil {
		return environmentRuntime{}, appErr
	}
	if fresh.Workspace != deployment.Workspace || fresh.EnvironmentID != candidate.EnvironmentID || !fresh.Managed || fresh.Trust != upmcontext.TrustManagedValid {
		return environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed Environment identity changed during environment execution", "inspect the bound workspace and generate a new Plan", 3)
	}
	validation := upmconfig.ParseFile(fresh.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return environmentRuntime{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete during environment execution", "repair config.rb before continuing", 3)
	}
	typedBinding, typedErr := loadEnvironmentConfigBinding(fresh)
	if typedErr != nil {
		return environmentRuntime{}, typedErr
	}
	if candidate.Basis.EnvironmentConfigDigest == "" || typedBinding.Digest != candidate.Basis.EnvironmentConfigDigest {
		return environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_CONFIG_DRIFT", "typed EnvironmentConfig changed before environment execution", "generate a new Plan after reviewing the typed configuration", 3)
	}
	if requirePlanBasis && validation.Digest != candidate.Basis.ConfigDigest {
		return environmentRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "config.rb changed before environment execution", "generate a new Plan after reviewing the configuration", 3)
	}
	managedDigest, managedErr := managedStateDigest(fresh.StateFile)
	if managedErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_MANAGED_STATE_INVALID", managedErr.Error(), "repair Managed Environment state before continuing", 3)
	}
	if requirePlanBasis && managedDigest != candidate.Basis.ManagedStateDigest {
		return environmentRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "Managed State changed before environment execution", "generate a new Plan after reviewing the environment identity", 3)
	}
	observed, observeErr := s.observe(ctx, fresh, validation.Config)
	if observeErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore read-only Vagrant, libvirt and Kubernetes observation", 4)
	}
	digest, err := upmplan.ObservedDigest(observed)
	if err != nil {
		return environmentRuntime{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", err.Error(), "repair read-only observation before continuing", 3)
	}
	if requirePlanBasis && digest != candidate.Basis.ObservedStateDigest {
		return environmentRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "observed environment state changed before execution", "generate a new Plan after reviewing the changed environment", 3)
	}
	expected := lifecycleExpectedNodeNames(validation.Config)
	var inventoryResult inventory.Result
	if candidate.Action == upmplan.ActionNodeAddRecovery {
		inventoryResult, err = loadNodeAddRecoveryInventoryForPlan(fresh.Workspace, expected, candidate.Target.Name, nodeAddRecoveryPlanNeedsKubespray(candidate))
	} else {
		inventoryResult, err = inventory.Load(fresh.Workspace, expected)
	}
	if err != nil {
		return environmentRuntime{}, lifecycleInventoryError(err)
	}
	binding, err := topology.Bind(inventoryResult)
	if err != nil {
		return environmentRuntime{}, applyError("UPMCTL_CLUSTER_TOPOLOGY_INVALID", err.Error(), "restore the fixed Kubespray inventory before continuing", 3)
	}
	if fresh.RepositoryRoot == "" {
		fresh.RepositoryRoot = fresh.Workspace
	}
	return environmentRuntime{Deployment: fresh, Config: validation.Config, Declarative: typedBinding.Config, Observed: observed, Digest: digest, Inventory: inventoryResult, Topology: binding}, nil
}

// nodeRemoveRecoveryRuntimeObservation is the one observation path allowed to
// read a state file whose required config digest is stale: the stale digest is
// precisely the recoverable post-destroy boundary. It still validates the
// complete ManagedEnvironment snapshot, binds the exact environment ID, and
// fails closed on every other identity or source problem.
func (s *Service) nodeRemoveRecoveryRuntimeObservation(ctx context.Context, deployment upmcontext.Deployment, candidate upmplan.Plan, requirePlanBasis bool) (environmentRuntime, *Error) {
	raw, err := upmcontext.Discover("", deployment.Workspace)
	if err != nil {
		return environmentRuntime{}, applyError("UPMCTL_CONTEXT_NOT_FOUND", err.Error(), "inspect the recovery workspace and pass its explicit path", 3)
	}
	state, stateErr := managedenv.NewStore(raw.Workspace).Read()
	if stateErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_MANAGED_STATE_INVALID", stateErr.Error(), "restore a valid Managed State snapshot before recovery", 3)
	}
	if state.EnvironmentID != candidate.EnvironmentID || state.Workspace != raw.Workspace {
		return environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "recovery Managed Environment identity does not match the Plan", "generate a new recovery Plan for the exact workspace", 3)
	}
	validation := upmconfig.ParseFile(raw.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return environmentRuntime{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete during node.remove recovery", "repair config.rb before continuing", 3)
	}
	managedDigest, digestErr := managedStateDigest(raw.StateFile)
	if digestErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_MANAGED_STATE_INVALID", digestErr.Error(), "restore the bound Managed State file before recovery", 3)
	}
	if requirePlanBasis && (validation.Digest != candidate.Basis.ConfigDigest || managedDigest != candidate.Basis.ManagedStateDigest) {
		return environmentRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "config.rb or Managed State changed before recovery execution", "generate a new recovery Plan after reviewing the topology", 3)
	}
	fresh := raw
	fresh.Managed = true
	fresh.Trust = upmcontext.TrustManagedValid
	fresh.EnvironmentID = state.EnvironmentID
	fresh.Status = state.Status
	fresh.MachineIDs = state.Machines
	typedBinding, typedErr := loadEnvironmentConfigBinding(fresh)
	if typedErr != nil {
		return environmentRuntime{}, typedErr
	}
	if candidate.Basis.EnvironmentConfigDigest == "" || typedBinding.Digest != candidate.Basis.EnvironmentConfigDigest {
		return environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_CONFIG_DRIFT", "typed EnvironmentConfig changed before node.remove recovery", "generate a new recovery Plan after reviewing the typed configuration", 3)
	}
	observed, observeErr := s.observe(ctx, fresh, validation.Config)
	if observeErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore read-only Vagrant, libvirt and Kubernetes observation", 4)
	}
	digest, digestErr := upmplan.ObservedDigest(observed)
	if digestErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", digestErr.Error(), "repair read-only observation before recovery", 3)
	}
	if requirePlanBasis && digest != candidate.Basis.ObservedStateDigest {
		return environmentRuntime{}, applyError("UPMCTL_PLAN_BASIS_DRIFT", "observed environment state changed before recovery execution", "generate a new recovery Plan after reviewing the changed environment", 3)
	}
	expected := lifecycleExpectedNodeNames(validation.Config)
	// Before publication the generated inventory still contains the removed
	// tail. After publication it contains exactly the current config topology.
	var inventoryResult inventory.Result
	if inventoryResult, err = inventory.Load(fresh.Workspace, expected); err != nil {
		recoveryExpected := append([]string(nil), expected...)
		recoveryExpected = append(recoveryExpected, candidate.Target.Name)
		inventoryResult, err = inventory.Load(fresh.Workspace, recoveryExpected)
	}
	if err != nil {
		return environmentRuntime{}, lifecycleInventoryError(err)
	}
	if requirePlanBasis && inventoryResult.SemanticDigest != candidate.Basis.InventoryDigest {
		return environmentRuntime{}, applyError("UPMCTL_INVENTORY_DRIFT", "recovery inventory does not match the immutable Plan", "generate a new recovery Plan after reviewing topology changes", 3)
	}
	binding, bindErr := topology.Bind(inventoryResult)
	if bindErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_CLUSTER_TOPOLOGY_INVALID", bindErr.Error(), "restore the fixed Kubespray inventory before continuing", 3)
	}
	return environmentRuntime{Deployment: fresh, Config: validation.Config, Declarative: typedBinding.Config, Observed: observed, Digest: digest, Inventory: inventoryResult, Topology: binding}, nil
}

func loadNodeAddRecoveryInventory(workspace string, fullExpected []string, target string) (inventory.Result, error) {
	return loadNodeAddRecoveryInventoryForPlan(workspace, fullExpected, target, false)
}

func loadNodeRemoveRecoveryInventory(workspace string, currentExpected []string, target string) (inventory.Result, error) {
	fullExpected := append([]string(nil), currentExpected...)
	fullExpected = append(fullExpected, target)
	if result, err := inventory.Load(workspace, currentExpected); err == nil {
		return result, nil
	}
	return inventory.Load(workspace, fullExpected)
}

func loadNodeAddRecoveryInventoryForPlan(workspace string, fullExpected []string, target string, requireTarget bool) (inventory.Result, error) {
	withoutTarget := make([]string, 0, len(fullExpected)-1)
	for _, name := range fullExpected {
		if name != target {
			withoutTarget = append(withoutTarget, name)
		}
	}
	if !requireTarget && len(withoutTarget) >= 3 {
		if result, err := inventory.Load(workspace, withoutTarget); err == nil {
			return result, nil
		}
	}
	return inventory.Load(workspace, fullExpected)
}

func nodeAddRecoveryPlanNeedsKubespray(candidate upmplan.Plan) bool {
	for _, step := range candidate.Steps {
		if step.Code == "KUBESPRAY_REMOVE_NODE" {
			return true
		}
	}
	return false
}

// updateEnvironmentNodeCount atomically changes exactly the allowlisted
// num_instances assignment and verifies the old content digest first.
type preparedEnvironmentNodeCount struct {
	Path          string
	Mode          os.FileMode
	Before        []byte
	After         []byte
	UpdatedDigest string
}

func prepareEnvironmentNodeCount(deployment upmcontext.Deployment, candidate upmplan.Plan, nextCount int) (preparedEnvironmentNodeCount, error) {
	if nextCount < 3 || nextCount > 8 {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("node count %d is outside the supported range", nextCount)
	}
	path := filepath.Clean(deployment.ConfigFile)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("config.rb is not a safe regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("read config.rb: %w", err)
	}
	currentDigest := sha256.Sum256(contents)
	digest := "sha256:" + hex.EncodeToString(currentDigest[:])
	if digest != candidate.Basis.ConfigDigest {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("config.rb changed since Plan admission")
	}
	validation := upmconfig.ParseFile(path)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("config.rb is not a safe complete topology")
	}
	if validation.Config.NodeCount == nextCount {
		return preparedEnvironmentNodeCount{Path: path, Mode: info.Mode().Perm(), Before: contents, After: append([]byte(nil), contents...), UpdatedDigest: digest}, nil
	}
	matches := instanceAssignment.FindAllIndex(contents, -1)
	if len(matches) != 1 {
		return preparedEnvironmentNodeCount{}, fmt.Errorf("config.rb must contain exactly one num_instances assignment")
	}
	oldLine := contents[matches[0][0]:matches[0][1]]
	newline := []byte(fmt.Sprintf("$num_instances = %d\n", nextCount))
	if bytes.HasSuffix(oldLine, []byte("\r\n")) {
		newline = []byte(fmt.Sprintf("$num_instances = %d\r\n", nextCount))
	}
	updated := append([]byte(nil), contents[:matches[0][0]]...)
	updated = append(updated, newline...)
	updated = append(updated, contents[matches[0][1]:]...)
	updatedSum := sha256.Sum256(updated)
	return preparedEnvironmentNodeCount{Path: path, Mode: info.Mode().Perm(), Before: contents, After: updated, UpdatedDigest: "sha256:" + hex.EncodeToString(updatedSum[:])}, nil
}

func (s *Service) updateEnvironmentNodeCount(deployment upmcontext.Deployment, candidate upmplan.Plan, nextCount int) (string, error) {
	if nextCount < 3 || nextCount > 8 {
		return "", fmt.Errorf("node count %d is outside the supported range", nextCount)
	}
	path := filepath.Clean(deployment.ConfigFile)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("config.rb is not a safe regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read config.rb: %w", err)
	}
	currentDigest := sha256.Sum256(contents)
	digest := "sha256:" + hex.EncodeToString(currentDigest[:])
	if digest != candidate.Basis.ConfigDigest {
		return "", fmt.Errorf("config.rb changed since Plan admission")
	}
	matches := instanceAssignment.FindAllIndex(contents, -1)
	if len(matches) != 1 {
		return "", fmt.Errorf("config.rb must contain exactly one num_instances assignment")
	}
	oldLine := contents[matches[0][0]:matches[0][1]]
	newline := []byte(fmt.Sprintf("$num_instances = %d\n", nextCount))
	if bytes.HasSuffix(oldLine, []byte("\r\n")) {
		newline = []byte(fmt.Sprintf("$num_instances = %d\r\n", nextCount))
	}
	updated := append([]byte(nil), contents[:matches[0][0]]...)
	updated = append(updated, newline...)
	updated = append(updated, contents[matches[0][1]:]...)
	if bytes.Equal(contents, updated) {
		return digest, nil
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".upmctl-config-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create config replacement: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("set config replacement permissions: %w", err)
	}
	if _, err := temporary.Write(updated); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("write config replacement: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return "", fmt.Errorf("sync config replacement: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return "", fmt.Errorf("close config replacement: %w", err)
	}
	currentInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, currentInfo) {
		return "", fmt.Errorf("config.rb identity changed during replacement")
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(current, contents) {
		return "", fmt.Errorf("config.rb content changed during replacement")
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return "", fmt.Errorf("publish config replacement: %w", err)
	}
	readBack, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(readBack, updated) {
		return "", fmt.Errorf("config.rb replacement failed strict readback")
	}
	updatedDigest := sha256.Sum256(updated)
	return "sha256:" + hex.EncodeToString(updatedDigest[:]), nil
}

func (s *Service) bindAddedMachine(ctx context.Context, deployment upmcontext.Deployment, candidate upmplan.Plan, expectedCount int) (vm.Machine, error) {
	if err := ctx.Err(); err != nil {
		return vm.Machine{}, err
	}
	validation := upmconfig.ParseFile(deployment.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete || validation.Config.NodeCount != expectedCount {
		return vm.Machine{}, fmt.Errorf("new node config is not safe and complete")
	}
	observed, err := s.observe(ctx, deployment, validation.Config)
	if err != nil {
		return vm.Machine{}, err
	}
	if err := ctx.Err(); err != nil {
		return vm.Machine{}, err
	}
	machine, found := findMachine(observed, candidate.Target.Name)
	if !found || machine.Identity.LibvirtUUID == "" {
		return vm.Machine{}, fmt.Errorf("new node %q does not have an observed libvirt identity", candidate.Target.Name)
	}
	store := managedenv.NewStore(deployment.Workspace)
	expected, err := store.Read()
	if err != nil {
		return vm.Machine{}, err
	}
	next := cloneManagedState(expected)
	if next.Machines == nil {
		next.Machines = map[string]string{}
	}
	next.Machines[candidate.Target.Name] = strings.ToLower(machine.Identity.LibvirtUUID)
	next.Status = "ACTIVE"
	next.Files["vagrant/config.rb"] = validation.Digest
	if err := ctx.Err(); err != nil {
		return vm.Machine{}, err
	}
	_, err = store.Replace(expected, next)
	if err != nil {
		return vm.Machine{}, err
	}
	return machine, nil
}

// bindAddedInventory publishes the new worker's generated-host declaration
// only after Vagrant has proved the VM identity. Vagrant's --no-provision
// boundary does not regenerate Kubespray inventory, so this narrowly scoped
// mutation is part of node.add rather than a caller-editable repair command.
func (s *Service) bindAddedInventory(deployment upmcontext.Deployment, candidate upmplan.Plan, previous upmconfig.Config, machine vm.Machine, env vmstart.Environment) error {
	if machine.Network.SSHHost == "" || machine.Network.SSHPort < 1 || machine.Network.SSHPort > 65535 {
		return fmt.Errorf("new node %q has no safe Vagrant SSH endpoint", candidate.Target.Name)
	}
	index := machine.Index
	if index == 0 {
		parsed, parseErr := strconv.Atoi(strings.TrimPrefix(candidate.Target.Name, "k8s-"))
		if parseErr != nil {
			return fmt.Errorf("new node %q has an invalid topology index", candidate.Target.Name)
		}
		index = parsed
	}
	internalIP, err := expectedEnvironmentNodeIP(previous, index)
	if err != nil {
		return err
	}
	expectedBefore := lifecycleExpectedNodeNames(previous)
	runtimePaths, err := inventory.RuntimePathsFromEnvironment([]string(env))
	if err != nil {
		return fmt.Errorf("derive inventory runtime paths from the fixed mutation environment: %w", err)
	}
	mutation, err := inventory.AddNode(inventory.AddNodeInput{
		Workspace: deployment.Workspace, ExpectedNodes: expectedBefore, Target: candidate.Target.Name,
		AnsibleHost: machine.Network.SSHHost, AnsiblePort: machine.Network.SSHPort,
		InternalIP: internalIP, ExpectedSemanticDigest: candidate.Basis.InventoryDigest, RuntimePaths: runtimePaths,
	})
	if err != nil {
		return err
	}
	if mutation.After.Path != mutation.Before.Path || len(mutation.After.Nodes) != previous.NodeCount+1 {
		return fmt.Errorf("inventory mutation read-back did not prove the expanded topology")
	}
	return nil
}

func expectedEnvironmentNodeIP(config upmconfig.Config, index int) (string, error) {
	if index < 1 || index > 8 {
		return "", fmt.Errorf("node index %d is outside the supported topology", index)
	}
	prefix := config.Network.SubnetPrefix
	if config.Network.Mode == "nat" {
		prefix = "192.168.200"
	}
	if prefix == "" {
		return "", fmt.Errorf("network subnet prefix is unavailable for node address derivation")
	}
	address := net.ParseIP(prefix + "." + strconv.Itoa(config.Network.SubnetSplit4+index)).To4()
	if address == nil {
		return "", fmt.Errorf("derived node address is invalid")
	}
	return address.String(), nil
}

// reconcileNodeTopologyPublication renders the complete node.remove or node
// recovery target state,
// durably stages all four artifacts, and then rolls the canonical files
// forward. No canonical file is touched before the publication manifest and
// active marker are fsynced; state.json is always the final artifact.
func reconcileNodeTopologyPublication(runtime environmentRuntime, candidate upmplan.Plan, intent operation.Operation, lease *envlock.Lease) (string, error) {
	if candidate.Action != upmplan.ActionNodeRemove && candidate.Action != upmplan.ActionNodeAddRecovery && candidate.Action != upmplan.ActionNodeRemoveRecovery {
		return "", fmt.Errorf("node topology publication requires node.remove or node recovery")
	}
	transactionID, publicationOperationID, err := nodeTopologyPublicationIdentity(candidate, intent)
	if err != nil || lease == nil || lease.Token == 0 || lease.LockID == "" {
		return "", fmt.Errorf("node topology publication identity or fencing is incomplete")
	}
	if err := lease.Validate(); err != nil {
		return "", fmt.Errorf("validate Environment lease before topology publication: %w", err)
	}
	if intent.Fencing.LockID != lease.LockID || intent.Fencing.Token != lease.Token {
		return "", fmt.Errorf("node topology publication lease does not match the immutable Operation fencing")
	}
	store := noderecovery.NewPublicationStore(runtime.Deployment.Workspace)
	if candidate.Action == upmplan.ActionNodeRemove {
		if _, found, inspectErr := store.InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: intent.Fencing.LockID, Token: intent.Fencing.Token}); found {
			if inspectErr != nil {
				return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("inspect node.remove publication: %w", inspectErr)}
			}
			return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("an exact node.remove publication already exists; retry the same Apply for local-only continuation")}
		}
	} else if outcome, found, resumeErr := store.Resume(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, lease.Token); found {
		if resumeErr != nil {
			return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("resume node recovery publication: %w", resumeErr)}
		}
		return outcome.ManifestDigest, nil
	}
	expectedNodes := make([]string, 0, len(runtime.Inventory.Nodes))
	for _, node := range runtime.Inventory.Nodes {
		expectedNodes = append(expectedNodes, node.Name)
	}
	preparedInventory, err := inventory.PrepareRemoveNode(inventory.RemoveNodeInput{
		Workspace: runtime.Deployment.Workspace, ExpectedNodes: expectedNodes, Target: candidate.Target.Name,
		ExpectedSemanticDigest: candidate.Basis.InventoryDigest,
	})
	if err != nil {
		return "", fmt.Errorf("prepare recovered Kubespray inventory: %w", err)
	}
	nextCount := runtime.Config.NodeCount
	if candidate.Action == upmplan.ActionNodeRemove || candidate.Action == upmplan.ActionNodeAddRecovery {
		nextCount--
	}
	legacy, err := prepareEnvironmentNodeCount(runtime.Deployment, candidate, nextCount)
	if err != nil {
		return "", fmt.Errorf("prepare recovered config.rb: %w", err)
	}
	typed, err := prepareEnvironmentConfigNodeCount(runtime.Deployment, candidate, nextCount)
	if err != nil {
		return "", fmt.Errorf("prepare recovered typed EnvironmentConfig: %w", err)
	}
	stateStore := managedenv.NewStore(runtime.Deployment.Workspace)
	expectedState, err := stateStore.Read()
	if err != nil {
		return "", fmt.Errorf("read Managed State: %w", err)
	}
	currentDigest, err := managedStateDigest(runtime.Deployment.StateFile)
	if err != nil || currentDigest != candidate.Basis.ManagedStateDigest {
		return "", fmt.Errorf("Managed State changed before recovery publication")
	}
	nextState := cloneManagedState(expectedState)
	delete(nextState.Machines, candidate.Target.Name)
	nextState.Files["vagrant/config.rb"] = legacy.UpdatedDigest
	nextState.Status = "ACTIVE"
	preparedState, err := stateStore.PrepareReplace(expectedState, nextState)
	if err != nil {
		return "", fmt.Errorf("prepare recovered Managed State: %w", err)
	}
	publication := noderecovery.Publication{
		TransactionID: transactionID, OperationID: publicationOperationID,
		EnvironmentID: candidate.EnvironmentID, Target: candidate.Target.Name, LockID: lease.LockID, FencingToken: lease.Token,
		Artifacts: []noderecovery.ArtifactTransition{
			{Kind: "inventory", Path: preparedInventory.Path, Mode: preparedInventory.Mode, Before: preparedInventory.BeforeBytes, After: preparedInventory.AfterBytes},
			{Kind: "legacy-config", Path: legacy.Path, Mode: legacy.Mode, Before: legacy.Before, After: legacy.After},
			{Kind: "typed-config", Path: typed.File.Path, Mode: typed.File.Mode, Before: typed.File.Before, After: typed.File.After},
			{Kind: "managed-state", Path: preparedState.Path, Mode: preparedState.Mode, Before: preparedState.Before, After: preparedState.After},
		},
	}
	var outcome noderecovery.PublicationOutcome
	if candidate.Action == upmplan.ActionNodeRemove {
		if _, prepareErr := store.Prepare(publication); prepareErr != nil {
			if prepared, _ := store.Prepared(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name); prepared {
				return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("prepare node.remove publication: %w", prepareErr)}
			}
			return "", fmt.Errorf("prepare node.remove publication: %w", prepareErr)
		}
		if err := lease.Validate(); err != nil {
			return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("validate Environment lease before node.remove topology roll-forward: %w", err)}
		}
		outcome, _, err = store.ReconcileInitialNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, noderecovery.Fencing{LockID: intent.Fencing.LockID, Token: intent.Fencing.Token})
	} else {
		if _, prepareErr := store.Prepare(publication); prepareErr != nil {
			if prepared, _ := store.Prepared(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name); prepared {
				return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("prepare node recovery publication: %w", prepareErr)}
			}
			return "", fmt.Errorf("prepare node recovery publication: %w", prepareErr)
		}
		if err := lease.Validate(); err != nil {
			return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("validate Environment lease before topology roll-forward: %w", err)}
		}
		outcome, err = store.Reconcile(transactionID)
	}
	if err != nil {
		return "", &nodeRecoveryPublicationPendingError{cause: fmt.Errorf("reconcile node recovery publication: %w", err)}
	}
	return outcome.ManifestDigest, nil
}

func nodeTopologyPublicationIdentity(candidate upmplan.Plan, intent operation.Operation) (string, string, error) {
	operationID := candidate.RecoveryOfOperationID
	if candidate.Action == upmplan.ActionNodeRemove {
		operationID = intent.OperationID
	}
	if !strings.HasPrefix(operationID, "operation-") || len(operationID) != len("operation-")+64 {
		return "", "", fmt.Errorf("publication Operation ID is invalid")
	}
	return "recovery-publication-" + strings.TrimPrefix(operationID, "operation-"), operationID, nil
}

func (s *Service) resumeNodeRecoveryPublication(ctx context.Context, candidate upmplan.Plan, existing operation.Inspection, lease *envlock.Lease, request ApplyRequest, requestedAt time.Time, clock func() time.Time) (ApplyResult, bool, *Error) {
	if candidate.Action == upmplan.ActionNodeRemove {
		return s.resumeOrdinaryNodeRemovePublication(ctx, candidate, existing, lease, request, requestedAt, clock)
	}
	if existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || (candidate.Action != upmplan.ActionNodeRemove && candidate.Action != upmplan.ActionNodeAddRecovery && candidate.Action != upmplan.ActionNodeRemoveRecovery) {
		return ApplyResult{}, false, nil
	}
	intent := existing.Operation
	var running *operation.StepRunning
	var receiptEntry *operation.JournalEntry
	for index := range existing.Journal.Entries {
		entry := &existing.Journal.Entries[index]
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			copy := payload
			running, receiptEntry = &copy, nil
		case operation.CommandCompleted:
			if running != nil && payload.StepID == running.StepID && payload.Outcome == "EXITED" && payload.ExitCode != nil && *payload.ExitCode == 0 {
				copy := *entry
				receiptEntry = &copy
			}
		case operation.StepCompleted:
			if running != nil && payload.StepID == running.StepID {
				running, receiptEntry = nil, nil
			}
		}
	}
	if running == nil || receiptEntry == nil || (running.StepCode != operation.StepCodeNodeRemoveVM && running.StepCode != operation.StepCodeNodeAddRecoveryVM && running.StepCode != operation.StepCodeNodeRemoveRecoveryTopology) {
		return ApplyResult{}, false, nil
	}
	stepIndex := -1
	for index := range intent.Workflow {
		if intent.Workflow[index].StepID == running.StepID && intent.Workflow[index].StepCode == running.StepCode {
			stepIndex = index
			break
		}
	}
	if stepIndex < 0 || stepIndex+1 != len(intent.Workflow)-1 || intent.Workflow[stepIndex+1].StepCode != operation.StepCodeEnvironmentVerify {
		return ApplyResult{}, true, applyError("UPMCTL_RECOVERY_PUBLICATION_INVALID", "pending publication is not at the fixed final recovery boundary", "inspect the immutable recovery Operation and publication manifest", 3)
	}
	transactionID, publicationOperationID, identityErr := nodeTopologyPublicationIdentity(candidate, intent)
	if identityErr != nil {
		return ApplyResult{}, true, applyError("UPMCTL_RECOVERY_PUBLICATION_INVALID", identityErr.Error(), "inspect the immutable Operation and publication manifest", 3)
	}
	publication := noderecovery.NewPublicationStore(lease.Workspace)
	publicationOutcome, found, err := publication.Resume(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, lease.Token)
	if !found {
		return ApplyResult{}, false, nil
	} else if err != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_RECOVERY_PUBLICATION_PENDING", err.Error(), "retry the same Apply after resolving local file drift; do not replay external commands", 6)
	}

	deployment, appErr := s.DiscoverContext("", lease.Workspace)
	if appErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, appErr
	}
	localCandidate := candidate
	if typed, typedErr := loadEnvironmentConfigBinding(deployment); typedErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, typedErr
	} else {
		localCandidate.Basis.EnvironmentConfigDigest = typed.Digest
	}
	runtime, runtimeErr := s.environmentRuntimeObservation(ctx, deployment, localCandidate, false)
	if runtimeErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, runtimeErr
	}
	step := intent.Workflow[stepIndex]
	complete, message := s.environmentStepPostcondition(localCandidate, intent, step, runtime)
	if !complete {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED", message, "inspect the committed local topology; do not replay the external command", 3)
	}
	opStore := operation.NewStore(lease.Workspace)
	journalFailure := func(err error) (ApplyResult, bool, *Error) {
		result, appErr := existingAfterJournalFailure(request, requestedAt, opStore, *existing.Claim, clock(), err)
		return result, true, appErr
	}
	post := environmentObservationPayload("POST_EXECUTION", runtime, step.Resource, true, clock())
	post.TopologyPublicationDigest = &publicationOutcome.ManifestDigest
	if _, _, err := opStore.Append(intent.OperationID, 1, clock(), post); err != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_OPERATION_JOURNAL_FAILED", err.Error(), "retry the same Apply; do not replay the external command", 70)
	}
	if _, _, err := opStore.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: step.StepID, ObservationDigest: post.ObservedStateDigest, ReceiptDigest: receiptEntry.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
		return journalFailure(err)
	}

	verify := intent.Workflow[stepIndex+1]
	startedAt := clock()
	if _, _, err := opStore.Append(intent.OperationID, 1, startedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: verify.StepID, StepCode: verify.StepCode, StartedAt: startedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
		return journalFailure(err)
	}
	command, commandErr := s.executeEnvironmentStep(ctx, verify, runtime, intent, nil)
	verifyReceipt, err := appendLifecycleCommandReceipt(opStore, intent.OperationID, verify.StepID, command, clock)
	if err != nil {
		return journalFailure(err)
	}
	verifyEvidence := s.environmentVerificationEvidence(ctx, localCandidate, intent, verify, runtime)
	if commandErr != nil || !command.successfulExit() || !verifyEvidence.Complete {
		result, appErr := s.terminalAfterIntent(request, requestedAt, opStore, intent, existing.Claim, "PARTIAL", "STARTED", "RECOVERY_VERIFY_FAILED", environmentVerificationFailureMessage(verifyEvidence), []string{"local publication is committed; no external command was replayed"}, clock)
		return result, true, appErr
	}
	verifyPost := environmentObservationPayloadWithHealth("POST_EXECUTION", runtime, verify.Resource, true, verifyEvidence.CNIHealthy, verifyEvidence.CriticalDaemonSetsHealthy, clock())
	if _, _, err := opStore.Append(intent.OperationID, 1, clock(), verifyPost); err != nil {
		return journalFailure(err)
	}
	if _, _, err := opStore.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: verify.StepID, ObservationDigest: verifyPost.ObservedStateDigest, ReceiptDigest: verifyReceipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
		return journalFailure(err)
	}
	if err := s.finalizeEnvironmentState(runtime, localCandidate); err != nil {
		result, appErr := s.terminalAfterIntent(request, requestedAt, opStore, intent, existing.Claim, "PARTIAL", "STARTED", "MANAGED_STATE_UPDATE_FAILED", err.Error(), []string{"local recovery publication and verify completed"}, clock)
		return result, true, appErr
	}
	result, terminalErr := s.terminalAfterIntent(request, requestedAt, opStore, intent, existing.Claim, "SUCCEEDED", "STARTED", "ENVIRONMENT_WORKFLOW_SUCCEEDED", "recovery publication resumed without replaying an external command", []string{"publication manifest committed and final verification passed"}, clock)
	return result, true, terminalErr
}

func (s *Service) finalizeEnvironmentState(runtime environmentRuntime, candidate upmplan.Plan) error {
	store := managedenv.NewStore(runtime.Deployment.Workspace)
	expected, err := store.Read()
	if err != nil {
		return err
	}
	next := cloneManagedState(expected)
	validation := upmconfig.ParseFile(runtime.Deployment.ConfigFile)
	if validation.Safe && validation.Valid && validation.Complete {
		next.Files["vagrant/config.rb"] = validation.Digest
	}
	switch candidate.Action {
	case upmplan.ActionClusterDeploy:
		next.Machines = map[string]string{}
		for _, machine := range provisionedMachines(runtime.Observed, runtime.Config) {
			next.Machines[machine.Name] = strings.ToLower(machine.Identity.LibvirtUUID)
		}
		next.Status = "ACTIVE"
	case upmplan.ActionClusterDestroy:
		next.Machines = map[string]string{}
		next.Status = "DESTROYED"
	case upmplan.ActionNodeAdd, upmplan.ActionNodeRemove, upmplan.ActionNodeAddRecovery:
		next.Status = "ACTIVE"
		next.Machines = map[string]string{}
		for _, machine := range managedMachines(runtime.Observed) {
			next.Machines[machine.Name] = strings.ToLower(machine.Identity.LibvirtUUID)
		}
	}
	_, err = store.Replace(expected, next)
	return err
}

func provisionedMachines(observed vm.List, config upmconfig.Config) []vm.Machine {
	result := make([]vm.Machine, 0, len(config.ExpectedNodes()))
	expected := map[string]bool{}
	for _, node := range config.ExpectedNodes() {
		expected[node.Name] = true
	}
	for _, machine := range observed.Machines {
		if expected[machine.Name] && machine.Identity.LibvirtUUID != "" {
			result = append(result, machine)
		}
	}
	return result
}

func cloneManagedState(value managedenv.State) managedenv.State {
	copy := value
	copy.Files = make(map[string]string, len(value.Files))
	for key, item := range value.Files {
		copy.Files[key] = item
	}
	copy.Machines = make(map[string]string, len(value.Machines))
	for key, item := range value.Machines {
		copy.Machines[key] = item
	}
	return copy
}

// Keep the compiler honest when future changes remove a dependency that is
// currently part of the fixed boundary.
var _ = upmdigest.Sum
var _ = kubectlmaintenance.ActionDrain
var _ = vmstart.Provider
