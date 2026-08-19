package noderecovery

import (
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
)

const (
	ProofCodeInputInvalid          = "RECOVERY_DESTROY_PROOF_INPUT_INVALID"
	ProofCodeOperationInvalid      = "RECOVERY_DESTROY_OPERATION_INVALID"
	ProofCodeClaimInvalid          = "RECOVERY_DESTROY_CLAIM_INVALID"
	ProofCodeOperationMismatch     = "RECOVERY_DESTROY_OPERATION_MISMATCH"
	ProofCodeTerminalInvalid       = "RECOVERY_DESTROY_TERMINAL_INVALID"
	ProofCodeWorkflowInvalid       = "RECOVERY_DESTROY_WORKFLOW_INVALID"
	ProofCodeReceiptMissing        = "RECOVERY_DESTROY_RECEIPT_MISSING"
	ProofCodeReceiptFailed         = "RECOVERY_DESTROY_RECEIPT_FAILED"
	ProofCodeReceiptBindingInvalid = "RECOVERY_DESTROY_RECEIPT_BINDING_INVALID"
	ProofCodeFreshAbsenceInvalid   = "RECOVERY_DESTROY_FRESH_ABSENCE_INVALID"
	ProofCodeFreshAbsenceStale     = "RECOVERY_DESTROY_FRESH_ABSENCE_STALE"
)

// ProofError is a stable, fail-closed rejection from the old node.remove
// destroy-boundary verifier. Code is safe for application-layer error mapping;
// Message never contains command output or paths.
type ProofError struct {
	Code    string
	Message string
}

func (e *ProofError) Error() string { return e.Code + ": " + e.Message }

// FreshAbsence is the read-only observation taken after the old Operation
// reached a terminal state. The three independent state fields in Target are
// all required; a missing VM inferred from only Vagrant, libvirt, or
// Kubernetes is not a recovery proof.
type FreshAbsence struct {
	ObservedAt          time.Time
	ObservationComplete bool
	Target              operation.TargetObservation
}

// DestroyProofInput carries immutable old-operation evidence plus a fresh
// observation. The caller supplies the expected recovery environment and
// target so an otherwise valid journal cannot be reused across recovery
// scopes.
type DestroyProofInput struct {
	Operation     operation.Operation
	Journal       []operation.JournalEntry
	Claim         admission.PlanClaim
	EnvironmentID string
	Target        string
	FreshAbsence  FreshAbsence
	CheckedAt     time.Time
}

// DestroyProof is the immutable evidence needed by recover-remove. It binds
// the exact successful Vagrant destroy receipt, old journal head, and old VM
// and Kubernetes identities. It does not authorize any external command.
type DestroyProof struct {
	OperationID              string
	EnvironmentID            string
	Target                   string
	DestroyStepID            string
	DestroyReceiptDigest     string
	JournalHeadDigest        string
	DestroyedLibvirtUUID     string
	RemovedKubernetesNodeUID string
	FreshObservedAt          time.Time
}

// ProveNodeRemoveDestroy accepts only the fixed node.remove workflow whose
// destroy command has a durable EXITED/0 receipt and whose current target is
// freshly absent from Vagrant, libvirt, and Kubernetes. The function is
// read-only and validates the complete Operation journal hash chain through
// operation.BuildInspection before interpreting any receipt.
func ProveNodeRemoveDestroy(input DestroyProofInput) (DestroyProof, error) {
	if input.CheckedAt.IsZero() || input.EnvironmentID == "" || input.Target == "" {
		return DestroyProof{}, proofError(ProofCodeInputInvalid, "checkedAt, environmentId, and target are required")
	}
	inspection, err := operation.BuildInspection(input.Operation, input.Journal, input.CheckedAt)
	if err != nil {
		return DestroyProof{}, proofError(ProofCodeOperationInvalid, "old Operation or journal integrity is invalid")
	}
	inspection, err = operation.AttachClaim(inspection, input.Claim)
	if err != nil {
		return DestroyProof{}, proofError(ProofCodeClaimInvalid, "stored PlanClaim is missing, invalid, or does not match the old Operation")
	}
	intent := inspection.Operation
	if intent.Action != operation.ActionNodeRemove || intent.EnvironmentBinding.EnvironmentID != input.EnvironmentID || intent.Target.Kind != "Node" || intent.Target.Name != input.Target {
		return DestroyProof{}, proofError(ProofCodeOperationMismatch, "old Operation action, environment, or target does not match recovery")
	}
	if inspection.Terminal == nil || (inspection.Status != "PARTIAL" && inspection.Status != "INTERRUPTED") {
		return DestroyProof{}, proofError(ProofCodeTerminalInvalid, "old Operation is not terminal PARTIAL or INTERRUPTED")
	}
	if !fixedNodeRemoveWorkflow(intent.Workflow, input.Target) {
		return DestroyProof{}, proofError(ProofCodeWorkflowInvalid, "old Operation does not contain the fixed target-bound node.remove workflow")
	}

	destroyStep := intent.Workflow[2]
	runningSeen := false
	var receipt *operation.JournalEntry
	for index := range inspection.Journal.Entries {
		entry := &inspection.Journal.Entries[index]
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			if payload.StepID == destroyStep.StepID && payload.StepCode == destroyStep.StepCode {
				runningSeen = true
			}
		case operation.CommandCompleted:
			if payload.StepID != destroyStep.StepID {
				continue
			}
			if !runningSeen {
				return DestroyProof{}, proofError(ProofCodeReceiptBindingInvalid, "destroy receipt is not preceded by its STEP_RUNNING boundary")
			}
			if payload.Outcome != "EXITED" || payload.ExitCode == nil || *payload.ExitCode != 0 {
				return DestroyProof{}, proofError(ProofCodeReceiptFailed, "destroy command did not durably complete with EXITED and exitCode 0")
			}
			copy := *entry
			receipt = &copy
		case operation.StepCompleted:
			if payload.StepID == destroyStep.StepID {
				if receipt == nil || payload.ReceiptDigest != receipt.EntryDigest {
					return DestroyProof{}, proofError(ProofCodeReceiptBindingInvalid, "destroy STEP_COMPLETED is not bound to the successful command receipt")
				}
			}
		}
	}
	if !runningSeen || receipt == nil {
		return DestroyProof{}, proofError(ProofCodeReceiptMissing, "old Operation has no successful durable destroy command receipt")
	}
	if inspection.Journal.HeadDigest == nil || *inspection.Journal.HeadDigest == "" {
		return DestroyProof{}, proofError(ProofCodeReceiptBindingInvalid, "old Operation journal has no integrity-bound head digest")
	}

	libvirtUUID, nodeUID, ok := boundTargetIdentity(intent.Baseline, input.Target)
	if !ok {
		return DestroyProof{}, proofError(ProofCodeOperationInvalid, "old Operation baseline does not bind one target VM identity")
	}
	if err := validateFreshAbsence(input.FreshAbsence, input.Target, input.CheckedAt, inspection.Journal.Entries[len(inspection.Journal.Entries)-1].RecordedAt); err != nil {
		return DestroyProof{}, err
	}

	return DestroyProof{
		OperationID: intent.OperationID, EnvironmentID: input.EnvironmentID, Target: input.Target,
		DestroyStepID: destroyStep.StepID, DestroyReceiptDigest: receipt.EntryDigest,
		JournalHeadDigest: *inspection.Journal.HeadDigest, DestroyedLibvirtUUID: libvirtUUID,
		RemovedKubernetesNodeUID: nodeUID, FreshObservedAt: input.FreshAbsence.ObservedAt.UTC(),
	}, nil
}

func fixedNodeRemoveWorkflow(workflow []operation.WorkflowStep, target string) bool {
	if len(workflow) != 4 {
		return false
	}
	want := []struct {
		id, code, command string
	}{
		{"environment-01", operation.StepCodeNodeDrain, operation.CommandKubectlDrain},
		{"environment-02", operation.StepCodeNodeRemoveKubespray, operation.CommandKubesprayRemoveNode},
		{"environment-03", operation.StepCodeNodeRemoveVM, operation.CommandVagrantDestroy},
		{"environment-04", operation.StepCodeEnvironmentVerify, operation.CommandEnvironmentVerify},
	}
	for index, step := range workflow {
		if step.StepID != want[index].id || step.StepCode != want[index].code || step.CommandKind != want[index].command || step.Resource != target || step.RequiredReceipt != operation.ReceiptCommand {
			return false
		}
	}
	return true
}

func boundTargetIdentity(baseline operation.BaselineSnapshot, target string) (string, string, bool) {
	var found *operation.BaselineVM
	for index := range baseline.VMs {
		if baseline.VMs[index].Name != target {
			continue
		}
		if found != nil {
			return "", "", false
		}
		found = &baseline.VMs[index]
	}
	if found == nil || found.LibvirtUUID == "" || found.KubernetesNodeUID == nil || *found.KubernetesNodeUID == "" {
		return "", "", false
	}
	return found.LibvirtUUID, *found.KubernetesNodeUID, true
}

func validateFreshAbsence(absence FreshAbsence, target string, checkedAt time.Time, journalHeadRecordedAt string) error {
	if absence.ObservedAt.IsZero() || !absence.ObservationComplete || absence.ObservedAt.After(checkedAt) {
		return proofError(ProofCodeFreshAbsenceInvalid, "fresh absence observation is incomplete or has an invalid timestamp")
	}
	journalAt, err := time.Parse(time.RFC3339Nano, journalHeadRecordedAt)
	if err != nil || absence.ObservedAt.Before(journalAt) {
		return proofError(ProofCodeFreshAbsenceStale, "absence observation predates the old Operation terminal journal head")
	}
	observed := absence.Target
	if observed.Name != target || observed.Health != "MISSING" || observed.VagrantState != "not_created" || observed.LibvirtState != "not_created" || observed.SSHState != "not-applicable" || observed.KubernetesState != "missing" {
		return proofError(ProofCodeFreshAbsenceInvalid, "fresh observation does not jointly prove Vagrant, libvirt, and Kubernetes absence")
	}
	if observed.LibvirtUUID != nil || observed.KubernetesNodeUID != nil || observed.InternalIP != nil || observed.NodeReady != nil {
		return proofError(ProofCodeFreshAbsenceInvalid, "fresh absence observation still carries a VM or Kubernetes Node identity")
	}
	return nil
}

func proofError(code, message string) error {
	return &ProofError{Code: code, Message: message}
}
