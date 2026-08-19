package noderecovery

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
)

const proofTestDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var proofTestTime = time.Date(2026, 8, 14, 1, 0, 0, 0, time.UTC)

func TestProveNodeRemoveDestroyAcceptsSuccessfulBoundReceiptAndFreshAbsence(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, receiptDigest := mustDestroyBoundaryJournal(t, intent)
	absence := FreshAbsence{
		ObservedAt:          proofTestTime.Add(20 * time.Second),
		ObservationComplete: true,
		Target: operation.TargetObservation{
			Name: intent.Target.Name, Health: "MISSING", VagrantState: "not_created",
			LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing",
		},
	}

	proof, err := ProveNodeRemoveDestroy(DestroyProofInput{
		Operation: intent, Journal: journal, Claim: planClaimForOperation(t, intent), EnvironmentID: intent.EnvironmentBinding.EnvironmentID,
		Target: intent.Target.Name, FreshAbsence: absence, CheckedAt: proofTestTime.Add(21 * time.Second),
	})
	if err != nil {
		t.Fatalf("ProveNodeRemoveDestroy() error = %v", err)
	}
	if proof.OperationID != intent.OperationID || proof.EnvironmentID != intent.EnvironmentBinding.EnvironmentID || proof.Target != intent.Target.Name {
		t.Fatalf("proof identity = %#v", proof)
	}
	if proof.DestroyReceiptDigest != receiptDigest {
		t.Fatalf("destroy receipt digest = %q, want %q", proof.DestroyReceiptDigest, receiptDigest)
	}
	if proof.JournalHeadDigest != journal[len(journal)-1].EntryDigest {
		t.Fatalf("journal head digest = %q, want %q", proof.JournalHeadDigest, journal[len(journal)-1].EntryDigest)
	}
	if proof.DestroyedLibvirtUUID != "11111111-2222-3333-4444-000000000004" {
		t.Fatalf("destroyed UUID = %q", proof.DestroyedLibvirtUUID)
	}
}

func TestProveNodeRemoveDestroyRequiresExactStoredClaimBinding(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	valid := validDestroyProofInput(intent, journal)
	for _, test := range []struct {
		name   string
		mutate func(*admission.PlanClaim)
	}{
		{"missing claim", func(value *admission.PlanClaim) { *value = admission.PlanClaim{} }},
		{"claim digest mismatch", func(value *admission.PlanClaim) { value.ClaimDigest = proofTestDigest }},
		{"plan binding mismatch", func(value *admission.PlanClaim) { value.PlanDigest = "sha256:" + strings.Repeat("b", 64) }},
		{"approval binding mismatch", func(value *admission.PlanClaim) { value.ApprovalDigest = "sha256:" + strings.Repeat("b", 64) }},
		{"environment binding mismatch", func(value *admission.PlanClaim) { value.EnvironmentID = "env-other" }},
		{"action binding mismatch", func(value *admission.PlanClaim) { value.Action = plan.ActionNodeAdd }},
		{"scope binding mismatch", func(value *admission.PlanClaim) { value.Scope = plan.ActionNodeRemove + ":k8s-3" }},
		{"basis binding mismatch", func(value *admission.PlanClaim) { value.Basis.ConfigDigest = "sha256:" + strings.Repeat("b", 64) }},
		{"fencing binding mismatch", func(value *admission.PlanClaim) { value.LockFencing.Token++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			test.mutate(&input.Claim)
			_, err := ProveNodeRemoveDestroy(input)
			requireProofCode(t, err, ProofCodeClaimInvalid)
		})
	}
}

func TestProveNodeRemoveDestroyRejectsWrongRecoveryBindingOrTerminal(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	valid := validDestroyProofInput(intent, journal)
	for _, test := range []struct {
		name     string
		mutate   func(*DestroyProofInput)
		wantCode string
	}{
		{"wrong environment", func(input *DestroyProofInput) { input.EnvironmentID = "env-other" }, ProofCodeOperationMismatch},
		{"wrong target", func(input *DestroyProofInput) { input.Target = "k8s-3" }, ProofCodeOperationMismatch},
		{"not terminal", func(input *DestroyProofInput) { input.Journal = input.Journal[:len(input.Journal)-1] }, ProofCodeTerminalInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			input.Journal = append([]operation.JournalEntry(nil), valid.Journal...)
			test.mutate(&input)
			_, err := ProveNodeRemoveDestroy(input)
			requireProofCode(t, err, test.wantCode)
		})
	}
}

func TestProveNodeRemoveDestroyAcceptsInterruptedTerminal(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	journal = rebuildTerminalAfter(t, intent, journal[:len(journal)-1], operation.OperationTerminal{
		Type: operation.PayloadOperationTerminal, Status: "INTERRUPTED", SideEffectState: "STARTED",
		ReasonCode: "PROCESS_INTERRUPTED", Message: "process ended after destroy receipt", CompletedAt: proofTestTime.Add(13 * time.Second).Format(time.RFC3339Nano),
	})
	if _, err := ProveNodeRemoveDestroy(validDestroyProofInput(intent, journal)); err != nil {
		t.Fatalf("ProveNodeRemoveDestroy(INTERRUPTED) error = %v", err)
	}
}

func TestProveNodeRemoveDestroyRejectsTamperedAction(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	intent.Action = operation.ActionNodeAdd
	_, err := ProveNodeRemoveDestroy(validDestroyProofInput(intent, journal))
	requireProofCode(t, err, ProofCodeOperationInvalid)
}

func TestProveNodeRemoveDestroyRejectsNonFixedWorkflow(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	intent.Workflow = append([]operation.WorkflowStep(nil), intent.Workflow...)
	// Operation validation historically permits a worker resource that differs
	// from Target. The proof must close that gap even when the unused final
	// verify step has not appeared in the partial journal yet.
	intent.Workflow[3].Resource = "k8s-3"
	intent.OperationDigest = ""
	var err error
	intent, err = operation.NewIntent(intent)
	if err != nil {
		t.Fatalf("build structurally valid wrong-resource Operation: %v", err)
	}
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	_, err = ProveNodeRemoveDestroy(validDestroyProofInput(intent, journal))
	requireProofCode(t, err, ProofCodeWorkflowInvalid)
}

func TestProveNodeRemoveDestroyRejectsUnprovenDestroyCommand(t *testing.T) {
	for _, test := range []struct {
		name     string
		journal  func(*testing.T, operation.Operation) []operation.JournalEntry
		wantCode string
	}{
		{
			name: "STEP_RUNNING without receipt",
			journal: func(t *testing.T, intent operation.Operation) []operation.JournalEntry {
				journal, _ := mustDestroyBoundaryJournal(t, intent)
				return rebuildTerminalAfter(t, intent, journal[:12-1], operation.OperationTerminal{
					Type: operation.PayloadOperationTerminal, Status: "PARTIAL", SideEffectState: "MAY_HAVE_STARTED",
					ReasonCode: "DESTROY_RECEIPT_MISSING", Message: "destroy boundary is uncertain", CompletedAt: proofTestTime.Add(12 * time.Second).Format(time.RFC3339Nano),
				})
			},
			wantCode: ProofCodeReceiptMissing,
		},
		{
			name: "receipt has nonzero exit",
			journal: func(t *testing.T, intent operation.Operation) []operation.JournalEntry {
				journal, _ := mustDestroyBoundaryJournal(t, intent)
				exitCode := 17
				failed := operation.CommandCompleted{Type: operation.PayloadCommandCompleted, StepID: "environment-03", Outcome: "EXITED", ExitCode: &exitCode,
					StdoutDigest: proofTestDigest, StderrDigest: proofTestDigest, FinishedAt: proofTestTime.Add(12 * time.Second).Format(time.RFC3339Nano)}
				return rebuildDestroyReceiptAndTerminal(t, intent, journal, failed)
			},
			wantCode: ProofCodeReceiptFailed,
		},
		{
			name: "receipt belongs to another step",
			journal: func(t *testing.T, intent operation.Operation) []operation.JournalEntry {
				journal, _ := mustDestroyBoundaryJournal(t, intent)
				wrong := successfulCommand("environment-02", proofTestTime.Add(12*time.Second))
				return rebuildDestroyReceiptAndTerminal(t, intent, journal, wrong)
			},
			wantCode: ProofCodeOperationInvalid,
		},
		{
			name: "STEP_COMPLETED points to another receipt digest",
			journal: func(t *testing.T, intent operation.Operation) []operation.JournalEntry {
				journal, _ := mustDestroyBoundaryJournal(t, intent)
				journal = append([]operation.JournalEntry(nil), journal[:len(journal)-1]...)
				absence := operation.ObservationRecorded{Type: operation.PayloadObservation, Phase: "POST_EXECUTION",
					ObservedAt: proofTestTime.Add(13 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: proofTestDigest, ObservationComplete: true,
					Target: operation.TargetObservation{Name: intent.Target.Name, Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing"}}
				journal = appendJournalEntry(t, intent, journal, absence, proofTestTime.Add(13*time.Second))
				completed := operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: "environment-03", ObservationDigest: proofTestDigest,
					ReceiptDigest: "sha256:" + strings.Repeat("b", 64), CompletedAt: proofTestTime.Add(14 * time.Second).Format(time.RFC3339Nano)}
				return appendJournalEntry(t, intent, journal, completed, proofTestTime.Add(14*time.Second))
			},
			wantCode: ProofCodeOperationInvalid,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			intent := mustNodeRemoveOperation(t)
			journal := test.journal(t, intent)
			input := validDestroyProofInput(intent, journal)
			// Keep the fresh observation after every synthetic journal variant.
			input.FreshAbsence.ObservedAt = proofTestTime.Add(30 * time.Second)
			input.CheckedAt = proofTestTime.Add(31 * time.Second)
			_, err := ProveNodeRemoveDestroy(input)
			requireProofCode(t, err, test.wantCode)
		})
	}
}

func TestProveNodeRemoveDestroyRequiresFreshThreeSourceAbsence(t *testing.T) {
	intent := mustNodeRemoveOperation(t)
	journal, _ := mustDestroyBoundaryJournal(t, intent)
	valid := validDestroyProofInput(intent, journal)
	uuid := "11111111-2222-3333-4444-000000000004"
	for _, test := range []struct {
		name     string
		mutate   func(*FreshAbsence)
		wantCode string
	}{
		{"incomplete", func(value *FreshAbsence) { value.ObservationComplete = false }, ProofCodeFreshAbsenceInvalid},
		{"stale", func(value *FreshAbsence) { value.ObservedAt = proofTestTime }, ProofCodeFreshAbsenceStale},
		{"Vagrant still running", func(value *FreshAbsence) { value.Target.VagrantState = "running" }, ProofCodeFreshAbsenceInvalid},
		{"libvirt still running", func(value *FreshAbsence) { value.Target.LibvirtState = "running" }, ProofCodeFreshAbsenceInvalid},
		{"Kubernetes Node still present", func(value *FreshAbsence) { value.Target.KubernetesState = "ready" }, ProofCodeFreshAbsenceInvalid},
		{"old UUID still observed", func(value *FreshAbsence) { value.Target.LibvirtUUID = &uuid }, ProofCodeFreshAbsenceInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := valid
			test.mutate(&input.FreshAbsence)
			_, err := ProveNodeRemoveDestroy(input)
			requireProofCode(t, err, test.wantCode)
		})
	}
}

func validDestroyProofInput(intent operation.Operation, journal []operation.JournalEntry) DestroyProofInput {
	return DestroyProofInput{
		Operation: intent, Journal: journal, Claim: planClaimForOperation(nil, intent), EnvironmentID: intent.EnvironmentBinding.EnvironmentID, Target: intent.Target.Name,
		FreshAbsence: FreshAbsence{ObservedAt: proofTestTime.Add(20 * time.Second), ObservationComplete: true,
			Target: operation.TargetObservation{Name: intent.Target.Name, Health: "MISSING", VagrantState: "not_created", LibvirtState: "not_created", SSHState: "not-applicable", KubernetesState: "missing"}},
		CheckedAt: proofTestTime.Add(21 * time.Second),
	}
}

func planClaimForOperation(t *testing.T, intent operation.Operation) admission.PlanClaim {
	claim := admission.PlanClaim{
		APIVersion: admission.APIVersion, Kind: admission.KindPlanClaim,
		PlanID: intent.PlanBinding.PlanID, PlanDigest: intent.PlanBinding.PlanDigest,
		ApprovalID: intent.ApprovalBinding.ApprovalID, ApprovalDigest: intent.ApprovalBinding.ApprovalDigest,
		EnvironmentID: intent.EnvironmentBinding.EnvironmentID, Action: intent.Action, Scope: intent.Scope,
		Basis: intent.Basis, OperationID: intent.OperationID, ClaimedAt: intent.ClaimBinding.ClaimedAt,
		Claimer:        admission.ActorObservation{Subject: "uid:1000", UID: "1000", Username: "operator", Hostname: "proof-host", Source: "application-service", AuthMethod: "internal-admission", ObservedAt: intent.ClaimBinding.ClaimedAt},
		AdmissionBasis: admission.AdmissionBasis{PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved, EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch, CheckedAt: intent.ClaimBinding.ClaimedAt},
		LockFencing:    &admission.LockFencing{LockID: intent.Fencing.LockID, Token: intent.Fencing.Token},
	}
	var err error
	claim.ClaimDigest, err = claim.ExpectedDigest()
	if err == nil {
		claim.ClaimID, err = claim.ExpectedID()
	}
	if err != nil {
		if t != nil {
			t.Fatal(err)
		}
		panic(err)
	}
	return claim
}

func rebuildDestroyReceiptAndTerminal(t *testing.T, intent operation.Operation, journal []operation.JournalEntry, receipt operation.CommandCompleted) []operation.JournalEntry {
	t.Helper()
	result := append([]operation.JournalEntry(nil), journal[:11]...)
	result = appendJournalEntry(t, intent, result, receipt, proofTestTime.Add(12*time.Second))
	terminal := operation.OperationTerminal{Type: operation.PayloadOperationTerminal, Status: "PARTIAL", SideEffectState: "STARTED",
		ReasonCode: "STATE_PUBLICATION_FAILED", Message: "destroy command ended before local state publication", CompletedAt: proofTestTime.Add(13 * time.Second).Format(time.RFC3339Nano)}
	return appendJournalEntry(t, intent, result, terminal, proofTestTime.Add(13*time.Second))
}

func rebuildTerminalAfter(t *testing.T, intent operation.Operation, journal []operation.JournalEntry, terminal operation.OperationTerminal) []operation.JournalEntry {
	t.Helper()
	result := append([]operation.JournalEntry(nil), journal...)
	return appendJournalEntry(t, intent, result, terminal, proofTestTime.Add(time.Duration(len(result)+1)*time.Second))
}

func appendJournalEntry(t *testing.T, intent operation.Operation, journal []operation.JournalEntry, payload operation.JournalPayload, at time.Time) []operation.JournalEntry {
	t.Helper()
	var previous *string
	if len(journal) > 0 {
		value := journal[len(journal)-1].EntryDigest
		previous = &value
	}
	entry, err := operation.NewJournalEntry(intent, 1, len(journal)+1, previous, at, payload)
	if err != nil {
		t.Fatal(err)
	}
	return append(journal, entry)
}

func requireProofCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("ProveNodeRemoveDestroy() error = nil, want %s", want)
	}
	var proofErr *ProofError
	if !errors.As(err, &proofErr) || proofErr.Code != want {
		t.Fatalf("ProveNodeRemoveDestroy() error = %v, want code %s", err, want)
	}
}

func mustNodeRemoveOperation(t *testing.T) operation.Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("1", 64)
	approvalID := "approval-" + strings.Repeat("2", 64)
	environmentID, target := "env-proof-test", "k8s-4"
	scope := operation.ActionNodeRemove + ":" + target
	operationID, err := admission.DeriveOperationID(planID, approvalID, environmentID, operation.ActionNodeRemove, scope)
	if err != nil {
		t.Fatal(err)
	}
	nodeName, nodeUID, internalIP := target, "node-uid-k8s-4", "192.168.200.104"
	baseline := make([]operation.BaselineVM, 0, 4)
	for index := 1; index <= 4; index++ {
		machine := operation.BaselineVM{
			Name:        fmt.Sprintf("k8s-%d", index),
			LibvirtUUID: fmt.Sprintf("11111111-2222-3333-4444-%012d", index),
			Health:      "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running",
			DisksDigest: proofTestDigest, MachineDigest: proofTestDigest,
			VMStartStaticDigest: proofTestDigest, VMLifecycleStaticDigest: proofTestDigest,
		}
		if index == 4 {
			machine.KubernetesNodeName = &nodeName
			machine.KubernetesNodeUID = &nodeUID
			machine.InternalIP = &internalIP
		}
		baseline = append(baseline, machine)
	}
	value := operation.Operation{
		OperationID: operationID, CreatedAt: proofTestTime.Format(time.RFC3339Nano), RequestID: "proof-request", CLIVersion: "test",
		PlanBinding:        operation.PlanBinding{PlanID: planID, PlanDigest: proofTestDigest},
		ApprovalBinding:    operation.ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: proofTestDigest},
		ClaimBinding:       operation.ClaimBinding{ClaimID: "claim-" + strings.Repeat("3", 64), ClaimDigest: proofTestDigest, ClaimedAt: proofTestTime.Add(time.Second).Format(time.RFC3339Nano)},
		EnvironmentBinding: operation.EnvironmentBinding{EnvironmentID: environmentID, WorkspaceDigest: proofTestDigest, ManagedEnvironmentDigest: proofTestDigest},
		Action:             operation.ActionNodeRemove, Scope: scope,
		Target:   operation.Target{Kind: "Node", Name: target, Role: "worker", VagrantMachine: target},
		Basis:    plan.Basis{ConfigDigest: proofTestDigest, ManagedStateDigest: proofTestDigest, ObservedStateDigest: proofTestDigest, InventoryDigest: proofTestDigest},
		Baseline: operation.BaselineSnapshot{SourcesComplete: true, SourcesDigest: proofTestDigest, EnvironmentFindingsDigest: proofTestDigest, VMs: baseline},
		Fencing:  operation.Fencing{LockID: "lock-" + strings.Repeat("4", 64), Token: 1},
		Executor: operation.Executor{EnvironmentBinding: &operation.EnvironmentExecutionBinding{
			VagrantExecutablePathDigest: proofTestDigest, AnsibleExecutablePathDigest: proofTestDigest, WorkspaceDigest: proofTestDigest, RepositoryDigest: proofTestDigest,
			EnvironmentPolicy: "CLEAN_ALLOWLIST_ENVIRONMENT_V1", ProvisionExecutionTimeoutSec: 60,
			CommandExecutionTimeoutSec: 60, PostconditionTimeoutSec: 60,
		}},
		Workflow: []operation.WorkflowStep{
			{StepID: "environment-01", StepCode: operation.StepCodeNodeDrain, CommandKind: operation.CommandKubectlDrain, Resource: target, RequiredReceipt: operation.ReceiptCommand},
			{StepID: "environment-02", StepCode: operation.StepCodeNodeRemoveKubespray, CommandKind: operation.CommandKubesprayRemoveNode, Resource: target, RequiredReceipt: operation.ReceiptCommand},
			{StepID: "environment-03", StepCode: operation.StepCodeNodeRemoveVM, CommandKind: operation.CommandVagrantDestroy, Resource: target, RequiredReceipt: operation.ReceiptCommand},
			{StepID: "environment-04", StepCode: operation.StepCodeEnvironmentVerify, CommandKind: operation.CommandEnvironmentVerify, Resource: target, RequiredReceipt: operation.ReceiptCommand},
		},
	}
	claim := planClaimForOperation(t, value)
	value.ClaimBinding.ClaimID = claim.ClaimID
	value.ClaimBinding.ClaimDigest = claim.ClaimDigest
	created, err := operation.NewIntent(value)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func mustDestroyBoundaryJournal(t *testing.T, intent operation.Operation) ([]operation.JournalEntry, string) {
	t.Helper()
	entries := make([]operation.JournalEntry, 0, 13)
	appendEntry := func(payload operation.JournalPayload) operation.JournalEntry {
		t.Helper()
		var previous *string
		if len(entries) > 0 {
			value := entries[len(entries)-1].EntryDigest
			previous = &value
		}
		entry, err := operation.NewJournalEntry(intent, 1, len(entries)+1, previous, proofTestTime.Add(time.Duration(len(entries)+1)*time.Second), payload)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
		return entry
	}
	appendEntry(operation.ClaimRecorded{Type: operation.PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	appendEntry(proofObservation(intent, "PRE_EXECUTION", false, false))

	appendEntry(operation.StepRunning{Type: operation.PayloadStepRunning, StepID: "environment-01", StepCode: operation.StepCodeNodeDrain, StartedAt: proofTestTime.Add(3 * time.Second).Format(time.RFC3339Nano)})
	drainReceipt := appendEntry(successfulCommand("environment-01", proofTestTime.Add(4*time.Second)))
	drainObservation := proofObservation(intent, "POST_EXECUTION", true, false)
	appendEntry(drainObservation)
	appendEntry(operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: "environment-01", ObservationDigest: drainObservation.ObservedStateDigest, ReceiptDigest: drainReceipt.EntryDigest, CompletedAt: proofTestTime.Add(6 * time.Second).Format(time.RFC3339Nano)})

	appendEntry(operation.StepRunning{Type: operation.PayloadStepRunning, StepID: "environment-02", StepCode: operation.StepCodeNodeRemoveKubespray, StartedAt: proofTestTime.Add(7 * time.Second).Format(time.RFC3339Nano)})
	removeReceipt := appendEntry(successfulCommand("environment-02", proofTestTime.Add(8*time.Second)))
	removeObservation := proofObservation(intent, "POST_EXECUTION", true, true)
	appendEntry(removeObservation)
	appendEntry(operation.StepCompleted{Type: operation.PayloadStepCompleted, StepID: "environment-02", ObservationDigest: removeObservation.ObservedStateDigest, ReceiptDigest: removeReceipt.EntryDigest, CompletedAt: proofTestTime.Add(10 * time.Second).Format(time.RFC3339Nano)})

	appendEntry(operation.StepRunning{Type: operation.PayloadStepRunning, StepID: "environment-03", StepCode: operation.StepCodeNodeRemoveVM, StartedAt: proofTestTime.Add(11 * time.Second).Format(time.RFC3339Nano)})
	destroyReceipt := appendEntry(successfulCommand("environment-03", proofTestTime.Add(12*time.Second)))
	appendEntry(operation.OperationTerminal{Type: operation.PayloadOperationTerminal, Status: "PARTIAL", SideEffectState: "STARTED", ReasonCode: "STATE_PUBLICATION_FAILED", Message: "destroy succeeded before local publication failed", CompletedAt: proofTestTime.Add(13 * time.Second).Format(time.RFC3339Nano)})
	return entries, destroyReceipt.EntryDigest
}

func successfulCommand(stepID string, at time.Time) operation.CommandCompleted {
	exitCode := 0
	return operation.CommandCompleted{Type: operation.PayloadCommandCompleted, StepID: stepID, Outcome: "EXITED", ExitCode: &exitCode,
		StdoutDigest: proofTestDigest, StderrDigest: proofTestDigest, FinishedAt: at.Format(time.RFC3339Nano)}
}

func proofObservation(intent operation.Operation, phase string, cordoned, nodeMissing bool) operation.ObservationRecorded {
	ready := true
	uuid := "11111111-2222-3333-4444-000000000004"
	nodeUID, internalIP := "node-uid-k8s-4", "192.168.200.104"
	target := operation.TargetObservation{Name: intent.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, LibvirtUUID: &uuid, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP, NodeUnschedulable: &cordoned}
	if nodeMissing {
		target.KubernetesState = "missing"
		target.KubernetesNodeUID = nil
		target.NodeReady = nil
	}
	return operation.ObservationRecorded{Type: operation.PayloadObservation, Phase: phase, ObservedAt: proofTestTime.Add(2 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: proofTestDigest, ObservationComplete: true, Target: target}
}
