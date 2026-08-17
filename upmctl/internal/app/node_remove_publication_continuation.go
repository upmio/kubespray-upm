package app

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/managedenv"
	"github.com/upmio/kubespray-upm/upmctl/internal/noderecovery"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

// nodeRemovePublicationProgress is a journal-derived view of the only safe
// suffix that can follow an ordinary node.remove destroy receipt. Every bool
// corresponds to a durable event; the continuation appends only the next
// missing event, making each journal boundary independently crash-safe.
type nodeRemovePublicationProgress struct {
	destroyStep      operation.WorkflowStep
	verifyStep       operation.WorkflowStep
	destroyReceipt   *operation.JournalEntry
	destroyPost      *operation.ObservationRecorded
	destroyCompleted bool
	verifyRunning    bool
	verifyReceipt    *operation.JournalEntry
	verifyPost       *operation.ObservationRecorded
	verifyCompleted  bool
}

func deriveNodeRemovePublicationProgress(inspection operation.Inspection) (nodeRemovePublicationProgress, bool) {
	var result nodeRemovePublicationProgress
	intent := inspection.Operation
	if intent.Action != operation.ActionNodeRemove || len(intent.Workflow) < 2 {
		return result, false
	}
	result.destroyStep = intent.Workflow[len(intent.Workflow)-2]
	result.verifyStep = intent.Workflow[len(intent.Workflow)-1]
	if result.destroyStep.StepCode != operation.StepCodeNodeRemoveVM || result.verifyStep.StepCode != operation.StepCodeEnvironmentVerify {
		return result, false
	}
	currentStep := ""
	for index := range inspection.Journal.Entries {
		entry := inspection.Journal.Entries[index]
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			currentStep = payload.StepID
			if payload.StepID == result.verifyStep.StepID {
				result.verifyRunning = true
			}
		case operation.CommandCompleted:
			copy := entry
			switch payload.StepID {
			case result.destroyStep.StepID:
				result.destroyReceipt = &copy
			case result.verifyStep.StepID:
				result.verifyReceipt = &copy
			}
		case operation.ObservationRecorded:
			if payload.Phase != "POST_EXECUTION" {
				continue
			}
			copy := payload
			switch currentStep {
			case result.destroyStep.StepID:
				result.destroyPost = &copy
			case result.verifyStep.StepID:
				result.verifyPost = &copy
			}
		case operation.StepCompleted:
			switch payload.StepID {
			case result.destroyStep.StepID:
				result.destroyCompleted = true
			case result.verifyStep.StepID:
				result.verifyCompleted = true
			}
			if currentStep == payload.StepID {
				currentStep = ""
			}
		}
	}
	return result, result.destroyReceipt != nil
}

func succeededNodeRemoveDestroyReceipt(entry *operation.JournalEntry, step operation.WorkflowStep) bool {
	if entry == nil {
		return false
	}
	payload, ok := entry.Payload.(operation.CommandCompleted)
	return ok && payload.StepID == step.StepID && payload.Outcome == "EXITED" && payload.ExitCode != nil && *payload.ExitCode == 0
}

func nodeRemovePublicationStoreError(err error, remediation string) *Error {
	if errors.Is(err, noderecovery.ErrPublicationInvalid) {
		return applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", err.Error(), remediation, 3)
	}
	return applyError("UPMCTL_RECOVERY_PUBLICATION_PENDING", err.Error(), remediation, 6)
}

// resumeOrdinaryNodeRemovePublication is deliberately not operation resume.
// It is reachable only by a repeat Apply of the already claimed immutable
// node.remove Plan. It may roll the manifest's four local files forward, then
// adds only missing journal evidence and the synthetic, read-only final
// verification. No Vagrant, Kubespray, Ansible, or kubectl mutation executor
// is available on this path.
func (s *Service) resumeOrdinaryNodeRemovePublication(ctx context.Context, candidate upmplan.Plan, existing operation.Inspection, lease *envlock.Lease, request ApplyRequest, requestedAt time.Time, clock func() time.Time) (ApplyResult, bool, *Error) {
	if candidate.Action != upmplan.ActionNodeRemove || existing.Terminal != nil || existing.Status != "RUNNING" || existing.Claim == nil || lease == nil {
		return ApplyResult{}, false, nil
	}
	intent := existing.Operation
	progress, eligible := deriveNodeRemovePublicationProgress(existing)
	if !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) {
		return ApplyResult{}, false, nil
	}
	if existing.Claim.LockFencing == nil || existing.Claim.LockFencing.LockID != intent.Fencing.LockID || existing.Claim.LockFencing.Token != intent.Fencing.Token {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", "the immutable node.remove Claim fencing does not match its Operation", "inspect the exact Claim and Operation bindings; no external command was run", 3)
	}
	transactionID, publicationOperationID, identityErr := nodeTopologyPublicationIdentity(candidate, intent)
	if identityErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", identityErr.Error(), "inspect the immutable node.remove Operation and publication manifest", 3)
	}
	publication := noderecovery.NewPublicationStore(lease.Workspace)
	originalFencing := noderecovery.Fencing{LockID: intent.Fencing.LockID, Token: intent.Fencing.Token}
	status, publicationFound, publicationErr := publication.InspectNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, originalFencing)
	if publicationErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, nodeRemovePublicationStoreError(publicationErr, "inspect the exact four-file publication; do not replay the VM destroy")
	}
	if !publicationFound {
		return ApplyResult{}, false, nil
	}
	if err := validateNodeRemovePublicationStableWorkspace(lease.Workspace, candidate.EnvironmentID); err != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError(err.Error())
	}

	// Re-prove absence before changing even a local topology artifact. The
	// observer is deliberately rendered with the removed tail still expected,
	// so a reduced config.rb cannot turn an unobserved target into a synthetic
	// absence witness.
	preRuntime, preErr := s.nodeRemovePublicationRuntimeObservation(ctx, lease.Workspace, candidate)
	if preErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, preErr
	}
	preRuntime, preErr = s.waitForNodeRemovePublicationAbsence(ctx, lease.Workspace, candidate, intent, progress.destroyStep, lease, preRuntime)
	if preErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, preErr
	}
	if !nodeRemovePublicationAbsenceProven(intent, progress.destroyStep, preRuntime) {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED", "fresh Vagrant, libvirt, and Kubernetes observation does not prove the destroyed node absent", "do not replay the VM destroy; restore complete read-only observation before retrying the same Apply", 3)
	}

	publicationOutcome := status.Outcome
	if progress.destroyPost == nil {
		if err := lease.Validate(); err != nil {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; reacquire a stable Environment lock before local publication recovery", 6)
		}
		if err := validateNodeRemovePublicationStableWorkspace(lease.Workspace, candidate.EnvironmentID); err != nil {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError(err.Error())
		}
		outcome, found, resumeErr := publication.ResumeNodeRemove(transactionID, publicationOperationID, candidate.EnvironmentID, candidate.Target.Name, originalFencing, noderecovery.Fencing{LockID: lease.LockID, Token: lease.Token})
		if !found {
			return ApplyResult{}, false, nil
		}
		if resumeErr != nil {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, nodeRemovePublicationStoreError(resumeErr, "resolve exact local publication state and retry the same Apply; do not replay the VM destroy")
		}
		publicationOutcome = outcome
	} else {
		// Once the destroy POST observation is durable, its publication fence is
		// immutable journal evidence. Do not advance the token again merely to
		// append the remaining suffix.
		if status.State != noderecovery.PublicationCommitted && status.State != noderecovery.PublicationCommittedActive {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", "a destroy POST observation exists but the four-file publication is not committed", "inspect the exact publication and journal; no external command was run", 3)
		}
		if status.State == noderecovery.PublicationCommittedActive {
			if err := lease.Validate(); err != nil {
				return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; reacquire a stable Environment lock before marker cleanup", 6)
			}
			if err := validateNodeRemovePublicationStableWorkspace(lease.Workspace, candidate.EnvironmentID); err != nil {
				return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError(err.Error())
			}
			outcome, reconcileErr := publication.Reconcile(transactionID)
			if reconcileErr != nil {
				return newApplyResult(request, requestedAt, applyInProgress, existing), true, nodeRemovePublicationStoreError(reconcileErr, "inspect the committed publication marker before retrying")
			}
			publicationOutcome = outcome
		}
	}

	localCandidate, runtime, runtimeErr := s.nodeRemovePublicationFinalRuntime(ctx, lease.Workspace, candidate)
	if runtimeErr != nil {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, runtimeErr
	}
	if complete, message := s.environmentStepPostcondition(localCandidate, intent, progress.destroyStep, runtime); !complete {
		return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED", message, "inspect the committed local topology and fresh absence observation; do not replay the VM destroy", 3)
	}

	store := operation.NewStore(lease.Workspace)
	journalFailure := func(err error) (ApplyResult, bool, *Error) {
		result, appErr := existingAfterJournalFailure(request, requestedAt, store, *existing.Claim, clock(), err)
		return result, true, appErr
	}
	for iteration := 0; iteration < 8; iteration++ {
		if err := lease.Validate(); err != nil {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; reacquire a stable Environment lock before completing the read-only suffix", 6)
		}
		if err := validateNodeRemovePublicationStableWorkspace(lease.Workspace, candidate.EnvironmentID); err != nil {
			return newApplyResult(request, requestedAt, applyInProgress, existing), true, pendingNodeRemovePublicationError(err.Error())
		}
		current, inspectErr := store.Inspect(intent.OperationID, clock())
		if inspectErr != nil {
			return ApplyResult{}, true, applyError("UPMCTL_OPERATION_INVALID", inspectErr.Error(), "inspect the immutable node.remove Operation journal", 70)
		}
		current, attachErr := operation.AttachClaim(current, *existing.Claim)
		if attachErr != nil {
			return ApplyResult{}, true, applyError("UPMCTL_OPERATION_INVALID", attachErr.Error(), "inspect exact Claim and Operation bindings", 70)
		}
		if current.Terminal != nil {
			return newApplyResult(request, requestedAt, applyReusedTerminal, current), true, nil
		}
		progress, eligible = deriveNodeRemovePublicationProgress(current)
		if !eligible || !succeededNodeRemoveDestroyReceipt(progress.destroyReceipt, progress.destroyStep) {
			return newApplyResult(request, requestedAt, applyInProgress, current), true, applyError("UPMCTL_RECOVERY_PUBLICATION_INVALID", "node.remove journal no longer has the exact durable destroy boundary", "inspect the immutable Operation; do not replay any command", 3)
		}

		if !progress.destroyCompleted {
			if progress.destroyPost == nil {
				post := environmentObservationPayload("POST_EXECUTION", runtime, progress.destroyStep.Resource, true, clock())
				post = normalizeNodeRemoveAbsentObservation(post, localCandidate, progress.destroyStep, true)
				post.TopologyPublicationDigest = &publicationOutcome.ManifestDigest
				post.PublicationFencing = &operation.Fencing{LockID: publicationOutcome.EffectiveFencing.LockID, Token: publicationOutcome.EffectiveFencing.Token}
				if _, _, err := store.Append(intent.OperationID, 1, clock(), post); err != nil {
					return journalFailure(err)
				}
				continue
			}
			if progress.destroyPost.TopologyPublicationDigest == nil || *progress.destroyPost.TopologyPublicationDigest != publicationOutcome.ManifestDigest || progress.destroyPost.PublicationFencing == nil || progress.destroyPost.PublicationFencing.LockID != publicationOutcome.EffectiveFencing.LockID || progress.destroyPost.PublicationFencing.Token != publicationOutcome.EffectiveFencing.Token {
				return newApplyResult(request, requestedAt, applyInProgress, current), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", "destroy-step journal observation is not bound to the committed publication manifest and effective fencing", "inspect the immutable Operation and publication evidence", 3)
			}
			if !operation.EnvironmentStepPostcondition(intent, progress.destroyStep, *progress.destroyPost) {
				return newApplyResult(request, requestedAt, applyInProgress, current), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", "destroy-step journal observation does not prove the required node absence postcondition", "inspect the immutable journal and publication evidence; no external command was run", 3)
			}
			if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: progress.destroyStep.StepID, ObservationDigest: progress.destroyPost.ObservedStateDigest, ReceiptDigest: progress.destroyReceipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
				return journalFailure(err)
			}
			continue
		}

		localCandidate, runtime, runtimeErr = s.nodeRemovePublicationFinalRuntime(ctx, lease.Workspace, candidate)
		if runtimeErr != nil {
			return newApplyResult(request, requestedAt, applyInProgress, current), true, runtimeErr
		}
		if !progress.verifyRunning {
			startedAt := clock()
			if _, _, err := store.Append(intent.OperationID, 1, startedAt, operation.StepRunning{Type: operation.PayloadStepRunning, StepID: progress.verifyStep.StepID, StepCode: progress.verifyStep.StepCode, StartedAt: startedAt.UTC().Format(time.RFC3339Nano)}); err != nil {
				return journalFailure(err)
			}
			continue
		}
		if progress.verifyReceipt == nil {
			command, commandErr := s.executeEnvironmentStep(ctx, progress.verifyStep, runtime, intent, nil)
			if _, err := appendLifecycleCommandReceipt(store, intent.OperationID, progress.verifyStep.StepID, command, clock); err != nil {
				return journalFailure(err)
			}
			if commandErr != nil || !command.successfulExit() {
				result, appErr := s.terminalAfterIntent(request, requestedAt, store, intent, existing.Claim, "PARTIAL", "STARTED", "RECOVERY_VERIFY_FAILED", "the synthetic final verification did not prove the committed topology healthy", []string{"publication is committed", "no external command was replayed"}, clock)
				return result, true, appErr
			}
			continue
		}
		if !succeededNodeRemoveDestroyReceipt(progress.verifyReceipt, progress.verifyStep) {
			result, appErr := s.terminalAfterIntent(request, requestedAt, store, intent, existing.Claim, "PARTIAL", "STARTED", "RECOVERY_VERIFY_FAILED", "the durable synthetic final verification receipt did not succeed", []string{"publication is committed", "no external command was replayed"}, clock)
			return result, true, appErr
		}
		if progress.verifyPost == nil {
			verification := s.environmentVerificationEvidence(ctx, localCandidate, intent, progress.verifyStep, runtime)
			if !verification.Complete {
				result, appErr := s.terminalAfterIntent(request, requestedAt, store, intent, existing.Claim, "PARTIAL", "STARTED", "RECOVERY_VERIFY_FAILED", environmentVerificationFailureMessage(verification), []string{"publication is committed", "no external command was replayed"}, clock)
				return result, true, appErr
			}
			post := environmentObservationPayloadWithHealth("POST_EXECUTION", runtime, progress.verifyStep.Resource, true, verification.CNIHealthy, verification.CriticalDaemonSetsHealthy, clock())
			post = normalizeNodeRemoveAbsentObservation(post, localCandidate, progress.verifyStep, true)
			if _, _, err := store.Append(intent.OperationID, 1, clock(), post); err != nil {
				return journalFailure(err)
			}
			continue
		}
		if !progress.verifyCompleted {
			if !operation.EnvironmentStepPostcondition(intent, progress.verifyStep, *progress.verifyPost) {
				return newApplyResult(request, requestedAt, applyInProgress, current), true, applyError("UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID", "final verification journal observation does not prove the immutable verify postcondition", "inspect the immutable journal; no external command was run", 3)
			}
			if _, _, err := store.Append(intent.OperationID, 1, clock(), operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: progress.verifyStep.StepID, ObservationDigest: progress.verifyPost.ObservedStateDigest, ReceiptDigest: progress.verifyReceipt.EntryDigest, CompletedAt: clock().UTC().Format(time.RFC3339Nano)}); err != nil {
				return journalFailure(err)
			}
			continue
		}
		result, terminalErr := s.terminalAfterIntent(request, requestedAt, store, intent, existing.Claim, "SUCCEEDED", "STARTED", "ENVIRONMENT_WORKFLOW_SUCCEEDED", "node.remove topology publication and read-only final verification completed", []string{"same Claim and Operation were retained", "no external command was replayed"}, clock)
		return result, true, terminalErr
	}
	return newApplyResult(request, requestedAt, applyInProgress, existing), true, applyError("UPMCTL_RECOVERY_PUBLICATION_PENDING", "node.remove publication journal did not converge within its fixed local suffix", "inspect the immutable journal; do not replay any external command", 6)
}

// nodeRemovePublicationRuntimeObservation deliberately tolerates the four
// before/after combinations created by publication interruption. It forces
// the removed tail into the observer's expected topology, so a reduced
// config.rb never masks a live VM/domain/Kubernetes Node.
func (s *Service) nodeRemovePublicationRuntimeObservation(ctx context.Context, workspace string, candidate upmplan.Plan) (environmentRuntime, *Error) {
	raw, discoverErr := s.DiscoverContext("", workspace)
	if discoverErr != nil {
		return environmentRuntime{}, discoverErr
	}
	state, stateErr := managedenv.NewStore(raw.Workspace).Read()
	if stateErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_MANAGED_STATE_INVALID", stateErr.Error(), "restore a structurally valid Managed State before retrying the exact publication", 3)
	}
	if state.EnvironmentID != candidate.EnvironmentID || state.Workspace != raw.Workspace {
		return environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "Managed State identity does not match the pending node.remove publication", "do not replay; inspect the exact publication manifest", 3)
	}
	validation := upmconfig.ParseFile(raw.ConfigFile)
	if !validation.Safe || !validation.Valid || !validation.Complete {
		return environmentRuntime{}, applyError("UPMCTL_CONFIG_INVALID", "config.rb is not safe and complete at the node.remove publication boundary", "repair config.rb before retrying the exact publication", 3)
	}
	index, indexErr := strconv.Atoi(strings.TrimPrefix(candidate.Target.Name, "k8s-"))
	if indexErr != nil || index < 3 || index > 8 || (validation.Config.NodeCount != index && validation.Config.NodeCount != index-1) {
		return environmentRuntime{}, applyError("UPMCTL_RECOVERY_PUBLICATION_INVALID", "config.rb node count is outside the exact node.remove publication before/after boundary", "do not replay; inspect the immutable publication manifest", 3)
	}
	fresh := recoveryManagedDeployment(raw, state)
	// A partial four-file publication intentionally permits config.rb and the
	// typed document to be at adjacent before/after images. The manifest has
	// already bound both bytes, so use the identity-validated typed source here
	// rather than the normal compatibility gate; the full witness is restored
	// by nodeRemovePublicationFinalRuntime after local convergence.
	typed, typedErr := loadTypedEnvironmentConfigBinding(fresh)
	if typedErr != nil {
		return environmentRuntime{}, typedErr
	}
	observeConfig := validation.Config
	observeConfig.NodeCount = index
	observed, observeErr := s.observe(ctx, fresh, observeConfig)
	if observeErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_VM_OBSERVE_FAILED", observeErr.Error(), "restore read-only Vagrant, libvirt, and Kubernetes observation", 4)
	}
	digest, digestErr := upmplan.ObservedDigest(observed)
	if digestErr != nil {
		return environmentRuntime{}, applyError("UPMCTL_OBSERVED_STATE_INVALID", digestErr.Error(), "repair read-only observation before retrying", 3)
	}
	return environmentRuntime{Deployment: fresh, Config: observeConfig, Declarative: typed.Config, Observed: observed, Digest: digest}, nil
}

func nodeRemovePublicationAbsenceProven(intent operation.Operation, step operation.WorkflowStep, runtime environmentRuntime) bool {
	observed := runtime.Observed
	if observed.Sources.Vagrant != "observed" || observed.Sources.Libvirt != "observed" || observed.Sources.Kubernetes != "observed" || observed.Sources.KubernetesAPI != "reachable" {
		return false
	}
	payload := environmentObservationPayload("POST_EXECUTION", runtime, step.Resource, true, time.Now().UTC())
	if operation.EnvironmentStepPostcondition(intent, step, payload) {
		return true
	}
	if intent.Action != operation.ActionNodeRemove || step.StepCode != operation.StepCodeNodeRemoveVM || step.Resource == "" || step.Resource != intent.Target.Name {
		return false
	}
	target, found := findMachine(observed, step.Resource)
	if !found {
		return false
	}
	// Before config.rb is reduced, Vagrant reports a declared destroyed tail as
	// not_created. At the ACTIVE/all-after boundary the same successful status
	// query omits that no-longer-declared tail, which the VM observer records as
	// source "absent". Accept both negative representations only after the
	// global Vagrant source was proven observed above and alongside independent
	// libvirt-inventory and Kubernetes absence below.
	vagrantAbsent := target.Sources["vagrant"] == "absent" ||
		(target.Sources["vagrant"] == "observed" && (target.VagrantState == "not_created" || target.VagrantState == "not created"))
	libvirtAbsent := target.Sources["libvirtInventory"] == "absent"
	kubernetesAbsent := target.Sources["kubernetes"] == "absent" && !target.Kubernetes.Present && target.Identity.KubernetesNode == "" && target.Identity.KubernetesNodeUID == ""
	return vagrantAbsent && libvirtAbsent && kubernetesAbsent
}

// waitForNodeRemovePublicationAbsence uses the existing bounded
// postcondition window to let independent Vagrant, libvirt, and Kubernetes
// readers converge after a successful destroy receipt. Every iteration is
// read-only and revalidates the Environment lease and stable workspace; it
// never invokes the destroy or any other mutation executor.
func (s *Service) waitForNodeRemovePublicationAbsence(ctx context.Context, workspace string, candidate upmplan.Plan, intent operation.Operation, step operation.WorkflowStep, lease *envlock.Lease, current environmentRuntime) (environmentRuntime, *Error) {
	if nodeRemovePublicationAbsenceProven(intent, step, current) || s.postconditionTimeout <= 0 {
		return current, nil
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
			return current, applyError("UPMCTL_ENVIRONMENT_LEASE_LOST", err.Error(), "do not replay; reacquire a stable Environment lock before retrying read-only absence observation", 6)
		}
		if err := validateNodeRemovePublicationStableWorkspace(workspace, candidate.EnvironmentID); err != nil {
			return current, pendingNodeRemovePublicationError(err.Error())
		}
		remaining := deadline.Sub(now())
		if remaining <= 0 {
			return current, nil
		}
		waitFor := s.postconditionInterval
		if waitFor <= 0 || waitFor > remaining {
			waitFor = remaining
		}
		if err := waiter(verifyContext, waitFor); err != nil {
			if errors.Is(err, context.DeadlineExceeded) && verifyContext.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				return current, nil
			}
			return current, applyError("UPMCTL_INTERRUPTED", err.Error(), "retry the same Apply; no external command was replayed", 6)
		}
		next, appErr := s.nodeRemovePublicationRuntimeObservation(verifyContext, workspace, candidate)
		if appErr != nil {
			if appErr.Code == "UPMCTL_VM_OBSERVE_FAILED" && verifyContext.Err() == nil {
				continue
			}
			if errors.Is(verifyContext.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
				return current, nil
			}
			return current, appErr
		}
		current = next
		if nodeRemovePublicationAbsenceProven(intent, step, current) {
			return current, nil
		}
	}
}

func (s *Service) nodeRemovePublicationFinalRuntime(ctx context.Context, workspace string, candidate upmplan.Plan) (upmplan.Plan, environmentRuntime, *Error) {
	deployment, appErr := s.DiscoverContext("", workspace)
	if appErr != nil {
		return upmplan.Plan{}, environmentRuntime{}, appErr
	}
	if deployment.Workspace != workspace || !deployment.Managed || deployment.Trust != upmcontext.TrustManagedValid || deployment.EnvironmentID != candidate.EnvironmentID {
		return upmplan.Plan{}, environmentRuntime{}, applyError("UPMCTL_ENVIRONMENT_DRIFT", "the four-file node.remove publication did not restore a digest-bound Managed Environment", "inspect the publication manifest and local topology before retrying", 3)
	}
	typed, typedErr := loadEnvironmentConfigBinding(deployment)
	if typedErr != nil {
		return upmplan.Plan{}, environmentRuntime{}, typedErr
	}
	localCandidate := candidate
	localCandidate.Basis.EnvironmentConfigDigest = typed.Digest
	runtime, runtimeErr := s.environmentRuntimeObservation(ctx, deployment, localCandidate, false)
	if runtimeErr != nil {
		return upmplan.Plan{}, environmentRuntime{}, runtimeErr
	}
	return localCandidate, runtime, nil
}
