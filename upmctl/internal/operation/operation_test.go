package operation

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	"github.com/upmio/kubespray-upm/upmctl/internal/controlstate"
	"github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

const testDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var testCreatedAt = time.Date(2026, 7, 20, 4, 0, 0, 0, time.UTC)

func TestIntentDigestAndIDAreStable(t *testing.T) {
	first := mustOperation(t)
	second := mustOperation(t)
	if first.OperationID != second.OperationID || first.OperationDigest != second.OperationDigest {
		t.Fatalf("stable intent changed: %#v != %#v", first, second)
	}
	tampered := first
	tampered.RequestID = "different"
	if err := ValidateIntegrity(tampered); err == nil || !strings.Contains(err.Error(), "operationDigest") {
		t.Fatalf("ValidateIntegrity(tampered) = %v, want digest rejection", err)
	}
}

func TestValidatePayloadAcceptsNodeAddRecoveryStep(t *testing.T) {
	payload := StepRunning{
		Type:      PayloadStepRunning,
		StepID:    "environment-01",
		StepCode:  StepCodeNodeAddRecoveryVM,
		StartedAt: testCreatedAt.Format(time.RFC3339Nano),
	}
	if err := validatePayload(payload); err != nil {
		t.Fatalf("node.add recovery STEP_RUNNING payload rejected: %v", err)
	}
}

func TestNodeAddGuestBaselinePostconditionRequiresStructuredCompleteEvidence(t *testing.T) {
	ready := false
	uuid := "11111111-2222-4333-8444-555555555555"
	intent := Operation{Action: ActionNodeAdd}
	step := WorkflowStep{StepCode: StepCodeNodeAddGuestBaseline, Resource: "k8s-4"}
	observation := ObservationRecorded{
		Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: testCreatedAt.Format(time.RFC3339Nano),
		ObservedStateDigest: testDigest, ObservationComplete: true,
		Target: TargetObservation{Name: "k8s-4", Health: "RUNNING_DEGRADED", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "missing", NodeReady: &ready, LibvirtUUID: &uuid},
	}
	if EnvironmentStepPostcondition(intent, step, observation) {
		t.Fatal("node.add Guest Baseline completed without structured evidence")
	}

	volumeGroup := "upmvg"
	observation.Target.GuestBaseline = &GuestBaselineObservation{
		Complete: true, ExpectedTimeZone: "Asia/Shanghai", TimeZone: "Asia/Shanghai", LocalRTC: "no",
		NTP: true, NTPSynchronized: true, ChronydActive: true, ChronydEnabled: true,
		SwapDisabled: true, FirewalldInactive: true, VolumeGroupRequired: true,
		ExpectedVolumeGroup: &volumeGroup, VolumeGroupReady: true, ObservedVolumeGroups: []string{volumeGroup}, Findings: []string{},
	}
	if !EnvironmentStepPostcondition(intent, step, observation) {
		t.Fatal("node.add Guest Baseline rejected complete structured evidence")
	}

	observation.Target.GuestBaseline.LocalRTC = "yes"
	if EnvironmentStepPostcondition(intent, step, observation) {
		t.Fatal("node.add Guest Baseline accepted LocalRTC=yes")
	}
}

func TestVolumeGroupNameContractBoundaries(t *testing.T) {
	tests := []struct {
		name  string
		value string
		valid bool
	}{
		{name: "63 characters", value: strings.Repeat("a", 63), valid: true},
		{name: "64 characters", value: strings.Repeat("a", 64), valid: true},
		{name: "127 characters", value: strings.Repeat("a", 127), valid: true},
		{name: "128 characters", value: strings.Repeat("a", 128)},
		{name: "leading plus", value: "+vg.data-1", valid: true},
		{name: "leading underscore", value: "_vg.data-1", valid: true},
		{name: "leading hyphen", value: "-vg"},
		{name: "leading dot", value: ".vg"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			volumeGroup := test.value
			guest := &GuestBaselineObservation{
				ExpectedTimeZone: "Asia/Shanghai", TimeZone: "Asia/Shanghai", LocalRTC: "no",
				VolumeGroupRequired: true, ExpectedVolumeGroup: &volumeGroup,
				ObservedVolumeGroups: []string{volumeGroup}, Findings: []string{},
			}
			storage := &StoragePreconditionObservation{
				ExpectedCount: 1, ExpectedSizeBytes: 1073741824,
				ExpectedVolumeGroup: volumeGroup, Devices: []StorageDeviceObservation{}, Findings: []string{},
			}
			guestErr := validateGuestBaselineObservation(guest)
			storageErr := validateStoragePreconditionObservation(storage)
			if test.valid {
				if guestErr != nil || storageErr != nil {
					t.Fatalf("valid VG %q: guest=%v storage=%v", test.value, guestErr, storageErr)
				}
				return
			}
			if guestErr == nil || storageErr == nil {
				t.Fatalf("invalid VG %q: guest=%v storage=%v", test.value, guestErr, storageErr)
			}
		})
	}
}

func TestLegacyFourStepNodeAddOperationIsReadableButCannotBeCreated(t *testing.T) {
	current := mustNodeAddOperation(t)
	legacy := current
	legacy.Workflow = append(append([]WorkflowStep(nil), current.Workflow[:1]...), current.Workflow[2:]...)
	legacy.RiskLevel = RiskR2
	for index := range legacy.Workflow {
		legacy.Workflow[index].StepID = fmt.Sprintf("environment-%02d", index+1)
	}
	legacy.OperationDigest = ""
	var err error
	legacy.OperationDigest, err = legacy.ExpectedDigest()
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateIntegrity(legacy); err != nil {
		t.Fatalf("historical Operation integrity = %v", err)
	}
	if err := ValidateCurrentContract(legacy); err == nil || !strings.Contains(err.Error(), "stale workflow") {
		t.Fatalf("current contract accepted historical Operation: %v", err)
	}
	contents, err := encodeOperation(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := decodeOperation(contents); err != nil || decoded.OperationDigest != legacy.OperationDigest {
		t.Fatalf("decode historical Operation = %#v, %v", decoded, err)
	}
	if _, err := NewIntent(legacy); err == nil || !strings.Contains(err.Error(), "stale workflow") {
		t.Fatalf("NewIntent historical Operation error = %v", err)
	}
	if _, err := NewStore(t.TempDir()).Save(legacy); err == nil || !strings.Contains(err.Error(), "stale workflow") {
		t.Fatalf("Save historical Operation error = %v", err)
	}

	for _, test := range []struct {
		name string
		base Operation
		risk string
	}{
		{name: "current five-step cannot use historical R2", base: current, risk: RiskR2},
		{name: "historical four-step cannot use current R3", base: legacy, risk: RiskR3},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := test.base
			candidate.RiskLevel = test.risk
			candidate.OperationDigest = ""
			candidate.OperationDigest, err = candidate.ExpectedDigest()
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateIntegrity(candidate); err == nil || !strings.Contains(err.Error(), "target or scope") {
				t.Fatalf("ValidateIntegrity(cross-combination) = %v", err)
			}
		})
	}
}

func TestNodeAddVolumeGroupBaselineRequiresExactlyOneCompleteStorageWitness(t *testing.T) {
	t.Run("missing witness", func(t *testing.T) {
		store, intent, at := nodeAddBaselineProjection(t)
		receipt, _, err := store.Append(intent.OperationID, 1, at, successfulCommandPayload("environment-02", at))
		if err != nil {
			t.Fatal(err)
		}
		observation := completeNodeAddGuestBaselineObservation(intent, at.Add(time.Second), "local_vg")
		appendPayload(t, store, intent, at.Add(time.Second), observation)
		_, _, err = store.Append(intent.OperationID, 1, at.Add(2*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "environment-02", ObservationDigest: observation.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: at.Add(2 * time.Second).Format(time.RFC3339Nano)})
		if err == nil || !strings.Contains(err.Error(), "one complete matching storage precondition witness") {
			t.Fatalf("missing storage witness completion error = %v", err)
		}
	})

	t.Run("duplicate witness", func(t *testing.T) {
		store, intent, at := nodeAddBaselineProjection(t)
		storage := completeStoragePreconditionObservation(intent, at, "local_vg")
		appendPayload(t, store, intent, at, storage)
		if _, _, err := store.Append(intent.OperationID, 1, at.Add(time.Second), storage); err == nil || !strings.Contains(err.Error(), "duplicate storage precondition") {
			t.Fatalf("duplicate storage witness error = %v", err)
		}
	})

	t.Run("incomplete witness cannot precede command", func(t *testing.T) {
		store, intent, at := nodeAddBaselineProjection(t)
		storage := completeStoragePreconditionObservation(intent, at, "local_vg")
		storage.ObservationComplete = false
		storage.Target.StoragePrecondition.Complete = false
		storage.Target.StoragePrecondition.Findings = []string{"STORAGE_PRECONDITION_DEVICE_MOUNTED"}
		storage.Target.StoragePrecondition.Devices[0].Mounted = true
		appendPayload(t, store, intent, at, storage)
		if _, _, err := store.Append(intent.OperationID, 1, at.Add(time.Second), successfulCommandPayload("environment-02", at.Add(time.Second))); err == nil || !strings.Contains(err.Error(), "incomplete storage precondition") {
			t.Fatalf("command after incomplete storage witness error = %v", err)
		}
	})
}

func nodeAddBaselineProjection(t *testing.T) (*Store, Operation, time.Time) {
	t.Helper()
	store := NewStore(t.TempDir())
	intent := mustNodeAddOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	at := testCreatedAt.Add(time.Second)
	appendPayload(t, store, intent, at, ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	pre := nodeAddTargetObservation(intent, at.Add(time.Second))
	pre.Phase = "PRE_EXECUTION"
	appendPayload(t, store, intent, at.Add(time.Second), pre)
	appendPayload(t, store, intent, at.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "environment-01", StepCode: StepCodeNodeAddVM, StartedAt: at.Add(2 * time.Second).Format(time.RFC3339Nano)})
	receipt, _, err := store.Append(intent.OperationID, 1, at.Add(3*time.Second), successfulCommandPayload("environment-01", at.Add(3*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	post := nodeAddTargetObservation(intent, at.Add(4*time.Second))
	appendPayload(t, store, intent, at.Add(4*time.Second), post)
	appendPayload(t, store, intent, at.Add(5*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "environment-01", ObservationDigest: post.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: at.Add(5 * time.Second).Format(time.RFC3339Nano)})
	appendPayload(t, store, intent, at.Add(6*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "environment-02", StepCode: StepCodeNodeAddGuestBaseline, StartedAt: at.Add(6 * time.Second).Format(time.RFC3339Nano)})
	return store, intent, at.Add(7 * time.Second)
}

func successfulCommandPayload(stepID string, at time.Time) CommandCompleted {
	code := 0
	return CommandCompleted{Type: PayloadCommandCompleted, StepID: stepID, Outcome: "EXITED", ExitCode: &code, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: at.Format(time.RFC3339Nano)}
}

func nodeAddTargetObservation(intent Operation, at time.Time) ObservationRecorded {
	ready, unhealthy := false, false
	uuid := "44444444-4444-4444-8444-444444444444"
	return ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: at.Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: TargetObservation{Name: intent.Target.Name, Health: "RUNNING_DEGRADED", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "missing", NodeReady: &ready, CNIHealthy: &unhealthy, CriticalDaemonSetsHealthy: &unhealthy, LibvirtUUID: &uuid}}
}

func completeStoragePreconditionObservation(intent Operation, at time.Time, volumeGroup string) ObservationRecorded {
	observation := nodeAddTargetObservation(intent, at)
	observation.Phase = "STORAGE_PRECONDITION"
	observation.Target.StoragePrecondition = &StoragePreconditionObservation{Complete: true, ExpectedCount: 1, ExpectedSizeBytes: 214748364800, ExpectedVolumeGroup: volumeGroup, MatchedStableIDCount: 1, Devices: []StorageDeviceObservation{{StableID: "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-0", Device: "/dev/sda", SizeBytes: 214748364800}}, Findings: []string{}}
	return observation
}

func completeNodeAddGuestBaselineObservation(intent Operation, at time.Time, volumeGroup string) ObservationRecorded {
	observation := nodeAddTargetObservation(intent, at)
	observation.Target.GuestBaseline = &GuestBaselineObservation{Complete: true, ExpectedTimeZone: "Asia/Shanghai", TimeZone: "Asia/Shanghai", LocalRTC: "no", NTP: true, NTPSynchronized: true, ChronydActive: true, ChronydEnabled: true, SwapDisabled: true, FirewalldInactive: true, VolumeGroupRequired: true, ExpectedVolumeGroup: &volumeGroup, VolumeGroupReady: true, ObservedVolumeGroups: []string{volumeGroup}, Findings: []string{}}
	return observation
}

func TestCommandCompletedFailureSummaryIsBoundedAndSafe(t *testing.T) {
	exitFailure, exitSuccess := 17, 0
	base := CommandCompleted{
		Type: PayloadCommandCompleted, StepID: "environment-01", Outcome: "EXITED", ExitCode: &exitFailure,
		StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Format(time.RFC3339Nano),
	}
	for _, test := range []struct {
		name    string
		payload CommandCompleted
		wantErr bool
	}{
		{
			name: "accepts matched safe nonzero summary",
			payload: func() CommandCompleted {
				value := base
				value.FailureSummary = &FailureSummary{Code: "COMMAND_EXIT_NONZERO", Message: "unable to connect to libvirt daemon"}
				return value
			}(),
		},
		{
			name: "rejects summary on successful receipt",
			payload: func() CommandCompleted {
				value := base
				value.ExitCode = &exitSuccess
				value.FailureSummary = &FailureSummary{Code: "COMMAND_EXIT_NONZERO", Message: "the fixed command exited with a non-zero status"}
				return value
			}(),
			wantErr: true,
		},
		{
			name: "rejects summary code for another outcome",
			payload: func() CommandCompleted {
				value := base
				value.FailureSummary = &FailureSummary{Code: "COMMAND_TIMED_OUT", Message: "the fixed command timed out; its final effect may be unknown"}
				return value
			}(),
			wantErr: true,
		},
		{
			name: "rejects credential marker",
			payload: func() CommandCompleted {
				value := base
				value.FailureSummary = &FailureSummary{Code: "COMMAND_EXIT_NONZERO", Message: "KUBECONFIG=/root/secret-admin.conf"}
				return value
			}(),
			wantErr: true,
		},
		{
			name: "rejects generic key value text",
			payload: func() CommandCompleted {
				value := base
				value.FailureSummary = &FailureSummary{Code: "COMMAND_EXIT_NONZERO", Message: "status=failed"}
				return value
			}(),
			wantErr: true,
		},
		{
			name: "rejects oversized summary",
			payload: func() CommandCompleted {
				value := base
				value.FailureSummary = &FailureSummary{Code: "COMMAND_EXIT_NONZERO", Message: strings.Repeat("x", 257)}
				return value
			}(),
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validatePayload(test.payload)
			if (err != nil) != test.wantErr {
				t.Fatalf("validatePayload() error = %v, wantErr=%t", err, test.wantErr)
			}
		})
	}
}

func TestLifecycleExecutorBindingIsIndependentAndIntegrityBound(t *testing.T) {
	intent := mustRestartWorkflowOperation(t)
	if intent.Executor.LifecycleBinding == nil {
		t.Fatal("lifecycle binding is missing")
	}
	if intent.Executor.ExecutablePathDigest != "" || intent.Executor.WorkingDirectoryDigest != "" || intent.Executor.EnvironmentPolicy != "" || intent.Executor.ExecutionTimeoutSeconds != 0 || intent.Executor.PostconditionTimeoutSeconds != 0 {
		t.Fatalf("lifecycle intent retained legacy combined executor fields: %#v", intent.Executor)
	}

	mutated := intent
	binding := *intent.Executor.LifecycleBinding
	binding.KubectlExecutablePathDigest = "sha256:" + strings.Repeat("b", 64)
	mutated.Executor.LifecycleBinding = &binding
	mutated.OperationDigest = ""
	mutated, err := NewIntent(mutated)
	if err != nil {
		t.Fatalf("NewIntent with independently changed kubectl binding: %v", err)
	}
	if mutated.OperationDigest == intent.OperationDigest {
		t.Fatal("changing the kubectl binding did not change operationDigest")
	}
}

func TestLifecycleExecutorBindingRejectsIncompleteOrMutablePolicy(t *testing.T) {
	otherDigest := "sha256:" + strings.Repeat("b", 64)
	for _, test := range []struct {
		name   string
		mutate func(*Operation)
	}{
		{"missing-binding", func(value *Operation) { value.Executor.LifecycleBinding = nil }},
		{"legacy-combined-executable", func(value *Operation) { value.Executor.ExecutablePathDigest = testDigest }},
		{"missing-kubeconfig", func(value *Operation) { value.Executor.LifecycleBinding.KubeconfigPathDigest = "" }},
		{"workspace-does-not-match-environment", func(value *Operation) { value.Executor.LifecycleBinding.WorkspaceDigest = otherDigest }},
		{"vagrant-policy-is-not-closed", func(value *Operation) {
			value.Executor.LifecycleBinding.VagrantEnvironmentPolicy = EnvironmentPolicyCleanAllowlist
		}},
		{"kubectl-policy-is-not-closed", func(value *Operation) {
			value.Executor.LifecycleBinding.KubectlEnvironmentPolicy = EnvironmentPolicyCleanAllowlist
		}},
		{"per-command-timeout-drift", func(value *Operation) { value.Executor.LifecycleBinding.TimeoutPolicy.HaltExecutionTimeoutSeconds++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := mustRestartWorkflowOperation(t)
			if value.Executor.LifecycleBinding != nil {
				binding := *value.Executor.LifecycleBinding
				value.Executor.LifecycleBinding = &binding
			}
			test.mutate(&value)
			value.OperationDigest = ""
			if _, err := NewIntent(value); err == nil {
				t.Fatal("NewIntent accepted an invalid lifecycle executor binding")
			}
		})
	}
}

func TestStoreBuildsCompleteSuccessfulProjection(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	operation := mustOperation(t)
	path, err := store.Save(operation)
	if err != nil {
		t.Fatal(err)
	}
	assertMode(t, filepath.Dir(path), 0o700)
	assertMode(t, path, 0o600)
	if _, err := store.Save(operation); !errors.Is(err, ErrOperationExists) {
		t.Fatalf("second Save error = %v", err)
	}
	created, err := store.Inspect(operation.OperationID, testCreatedAt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if created.Status != "CREATED" || created.Phase != "INTENT_RECORDED" || created.Recovery.OrdinaryApplyAllowed || created.Recovery.ResumeRequired || created.Recovery.ResumeAvailable || created.Recovery.AutomaticReplay || len(created.Journal.Entries) != 0 {
		t.Fatalf("created projection = %#v", created)
	}

	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
	appendPayload(t, store, operation, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
	exitCode := 0
	appendPayload(t, store, operation, testCreatedAt.Add(3*time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: "start-worker", Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
	ready, healthy, uuid, uid, internalIP := true, true, operation.Target.LibvirtUUID, "node-uid", operation.Target.InternalIP
	appendPayload(t, store, operation, testCreatedAt.Add(4*time.Second), ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: TargetObservation{Name: operation.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &uuid, KubernetesNodeUID: &uid, InternalIP: &internalIP}})
	appendPayload(t, store, operation, testCreatedAt.Add(5*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_SUCCEEDED", Message: "worker reached the required health state", CompletedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"observed-state:" + testDigest}})

	inspection, err := store.Inspect(operation.OperationID, testCreatedAt.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "SUCCEEDED" || inspection.Phase != "TERMINAL" || inspection.SideEffectState != "STARTED" || inspection.Journal.EntryCount != 5 || inspection.Journal.LastSequence != 5 || inspection.Journal.HeadDigest == nil || inspection.Terminal == nil || inspection.LastCompletedStep != "start-worker" || inspection.CurrentStep != "" {
		t.Fatalf("terminal projection = %#v", inspection)
	}
	if inspection.Recovery.OrdinaryApplyAllowed || inspection.Recovery.ResumeRequired || inspection.Recovery.ResumeAvailable || inspection.Recovery.AutomaticReplay {
		t.Fatalf("recovery projection = %#v", inspection.Recovery)
	}
	for index, entry := range inspection.Journal.Entries {
		if entry.Sequence != index+1 {
			t.Fatalf("sequence[%d]=%d", index, entry.Sequence)
		}
		if index == 0 && entry.PreviousEntryDigest != nil {
			t.Fatal("first entry has previous digest")
		}
		if index > 0 && (entry.PreviousEntryDigest == nil || *entry.PreviousEntryDigest != inspection.Journal.Entries[index-1].EntryDigest) {
			t.Fatalf("broken chain at %d", index+1)
		}
	}
}

func TestJournalRejectsInvalidTransitionBeforePublish(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	operation := mustOperation(t)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	_, _, err := store.Append(operation.OperationID, 1, testCreatedAt.Add(time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "out of order") {
		t.Fatalf("Append invalid transition error = %v", err)
	}
	inspection, err := store.Inspect(operation.OperationID, testCreatedAt.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Journal.EntryCount != 0 {
		t.Fatalf("rejected event became durable: %#v", inspection.Journal)
	}
}

func TestPostExecutionObservationMustFollowSuccessfulCommandCompletion(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	operation := mustOperation(t)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{
		Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID,
		ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt,
	})
	appendPayload(t, store, operation, testCreatedAt.Add(2*time.Second), StepRunning{
		Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision,
		StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano),
	})
	ready, healthy := true, true
	uuid, uid, internalIP := operation.Target.LibvirtUUID, "node-uid", operation.Target.InternalIP
	_, _, err := store.Append(operation.OperationID, 1, testCreatedAt.Add(3*time.Second), ObservationRecorded{
		Type: PayloadObservation, Phase: "POST_EXECUTION",
		ObservedAt:          testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano),
		ObservedStateDigest: testDigest, ObservationComplete: true,
		Target: TargetObservation{Name: operation.Target.Name, Health: "RUNNING_HEALTHY",
			VagrantState: "running", LibvirtState: "running", SSHState: "reachable",
			KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy,
			CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &uuid,
			KubernetesNodeUID: &uid, InternalIP: &internalIP},
	})
	if err == nil || !strings.Contains(err.Error(), "before command completion") {
		t.Fatalf("POST_EXECUTION before COMMAND_COMPLETED error = %v", err)
	}
	inspection, inspectErr := store.Inspect(operation.OperationID, testCreatedAt.Add(4*time.Second))
	if inspectErr != nil || inspection.Journal.EntryCount != 2 {
		t.Fatalf("rejected POST became durable: %#v, %v", inspection.Journal, inspectErr)
	}
}

func TestTopologyPublicationDigestIsStrictAndPostExecutionOnly(t *testing.T) {
	intent := mustOperation(t)
	valid := testDigest
	for _, test := range []struct {
		name   string
		phase  string
		digest *string
	}{
		{name: "valid post execution", phase: "POST_EXECUTION", digest: &valid},
		{name: "malformed digest", phase: "POST_EXECUTION", digest: ptrString("sha256:not-a-digest")},
		{name: "pre execution", phase: "PRE_EXECUTION", digest: &valid},
		{name: "recovery", phase: "RECOVERY", digest: &valid},
	} {
		t.Run(test.name, func(t *testing.T) {
			payload := ObservationRecorded{
				Type: PayloadObservation, Phase: test.phase,
				ObservedAt:          testCreatedAt.Add(time.Second).Format(time.RFC3339Nano),
				ObservedStateDigest: testDigest, ObservationComplete: true,
				Target:                    TargetObservation{Name: intent.Target.Name, Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off", SSHState: "unavailable", KubernetesState: "not-ready"},
				TopologyPublicationDigest: test.digest,
			}
			if test.phase == "RECOVERY" {
				payload.RecoveryFencing = &Fencing{LockID: intent.Fencing.LockID, Token: intent.Fencing.Token}
			}
			_, err := NewJournalEntry(intent, 1, 1, nil, testCreatedAt.Add(time.Second), payload)
			if test.name == "valid post execution" {
				if err != nil {
					t.Fatalf("NewJournalEntry() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "topologyPublicationDigest") {
				t.Fatalf("NewJournalEntry() error = %v, want topologyPublicationDigest rejection", err)
			}
		})
	}
}

func TestTopologyPublicationDigestStrictJSONRoundTrip(t *testing.T) {
	intent := mustOperation(t)
	digest := testDigest
	payload := ObservationRecorded{
		Type: PayloadObservation, Phase: "POST_EXECUTION",
		ObservedAt:          testCreatedAt.Add(time.Second).Format(time.RFC3339Nano),
		ObservedStateDigest: testDigest, ObservationComplete: true,
		Target:                    TargetObservation{Name: intent.Target.Name, Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off", SSHState: "unavailable", KubernetesState: "not-ready"},
		TopologyPublicationDigest: &digest,
	}
	entry, err := NewJournalEntry(intent, 1, 1, nil, testCreatedAt.Add(time.Second), payload)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := encodeJournalEntry(entry)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeJournalEntry(encoded, intent)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decoded.Payload.(ObservationRecorded)
	if !ok || got.TopologyPublicationDigest == nil || *got.TopologyPublicationDigest != digest {
		t.Fatalf("decoded topology publication digest = %#v", decoded.Payload)
	}
	tampered := bytes.Replace(encoded, []byte(`"topologyPublicationDigest":`), []byte(`"unknownPublicationField":true,"topologyPublicationDigest":`), 1)
	if _, err := decodeJournalEntry(tampered, intent); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("strict journal decode error = %v, want unknown field rejection", err)
	}
}

func ptrString(value string) *string { return &value }

func TestSucceededRequiresHealthyIdentityPreservingObservation(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	operation := mustOperation(t)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
	appendPayload(t, store, operation, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
	exitCode := 0
	appendPayload(t, store, operation, testCreatedAt.Add(3*time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: "start-worker", Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
	ready, healthy, driftedUUID := true, true, "99999999-2222-3333-4444-555555555555"
	appendPayload(t, store, operation, testCreatedAt.Add(4*time.Second), ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: TargetObservation{Name: operation.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &driftedUUID}})
	_, _, err := store.Append(operation.OperationID, 1, testCreatedAt.Add(5*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_SUCCEEDED", Message: "healthy but identity drifted", CompletedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
	if err == nil || !strings.Contains(err.Error(), "healthy postconditions") {
		t.Fatalf("SUCCEEDED with identity drift error=%v", err)
	}
	inspection, err := store.Inspect(operation.OperationID, testCreatedAt.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "RUNNING" || inspection.Journal.EntryCount != 4 {
		t.Fatalf("invalid terminal became durable: %#v", inspection)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(6*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "PARTIAL", SideEffectState: "STARTED", ReasonCode: "TARGET_IDENTITY_DRIFT", Message: "target identity changed after start", CompletedAt: testCreatedAt.Add(6 * time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
	inspection, err = store.Inspect(operation.OperationID, testCreatedAt.Add(7*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "PARTIAL" || !inspection.Recovery.ResumeRequired {
		t.Fatalf("partial projection=%#v", inspection)
	}
}

func TestCancelIsOnlyValidBeforeStepRunning(t *testing.T) {
	t.Run("created", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "CANCELLED", SideEffectState: "NOT_STARTED", ReasonCode: "OPERATION_CANCELLED", Message: "cancelled before admission claim", CompletedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano), Evidence: []string{"no step was started"}})
		inspection, err := store.Inspect(intent.OperationID, testCreatedAt.Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if inspection.Status != "CANCELLED" || inspection.SideEffectState != "NOT_STARTED" || inspection.Recovery.CancelAvailable || inspection.Recovery.ResumeAvailable {
			t.Fatalf("cancelled projection = %#v", inspection)
		}
	})

	t.Run("after-step-running", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
		_, _, err := store.Append(intent.OperationID, 1, testCreatedAt.Add(3*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "CANCELLED", SideEffectState: "NOT_STARTED", ReasonCode: "OPERATION_CANCELLED", Message: "must not cancel a started step", CompletedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"step was started"}})
		if err == nil || !strings.Contains(err.Error(), "cannot follow a started step") {
			t.Fatalf("cancel after STEP_RUNNING error = %v", err)
		}
	})
}

func TestRecoverableTerminalRequiresNewAttemptRecoveryObservation(t *testing.T) {
	store := NewStore(t.TempDir())
	intent := mustOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
	appendPayload(t, store, intent, testCreatedAt.Add(3*time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: "start-worker", Outcome: "TIMED_OUT", StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
	appendPayload(t, store, intent, testCreatedAt.Add(4*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "INTERRUPTED", SideEffectState: "MAY_HAVE_STARTED", ReasonCode: "PROCESS_INTERRUPTED", Message: "command outcome is unknown", CompletedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"re-observation required"}})

	_, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(5*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "must begin with recovery observation") {
		t.Fatalf("blind replay transition error = %v", err)
	}

	ready, healthy := true, true
	uuid, uid, internalIP := intent.Target.LibvirtUUID, *intent.Target.KubernetesNodeUID, intent.Target.InternalIP
	recoveredAt := testCreatedAt.Add(6 * time.Second)
	recoveryFencing := Fencing{LockID: intent.Fencing.LockID, Token: 2}
	recovery := ObservationRecorded{Type: PayloadObservation, Phase: "RECOVERY", ObservedAt: recoveredAt.Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: TargetObservation{Name: intent.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &uuid, KubernetesNodeUID: &uid, InternalIP: &internalIP}, RecoveryFencing: &recoveryFencing}
	if _, _, err := store.Append(intent.OperationID, 2, recoveredAt, recovery); err != nil {
		t.Fatal(err)
	}
	succeededAt := testCreatedAt.Add(7 * time.Second)
	if _, _, err := store.Append(intent.OperationID, 2, succeededAt, OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_RECOVERED", Message: "recovery observation proved all postconditions", CompletedAt: succeededAt.Format(time.RFC3339Nano), Evidence: []string{"no command replayed"}}); err != nil {
		t.Fatal(err)
	}
	inspection, err := store.Inspect(intent.OperationID, testCreatedAt.Add(8*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "SUCCEEDED" || inspection.Journal.EntryCount != 6 || inspection.Journal.Entries[4].Attempt != 2 || inspection.Journal.Entries[5].Attempt != 2 || inspection.Recovery.ResumeRequired || inspection.Recovery.ResumeAvailable {
		t.Fatalf("recovered projection = %#v", inspection)
	}
}

func TestOrphanedStepCanBeRecoveredWithoutCommandCompleted(t *testing.T) {
	store := NewStore(t.TempDir())
	intent := mustOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
	inspection, err := store.Inspect(intent.OperationID, testCreatedAt.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Phase != "EXECUTING" || !inspection.Recovery.ResumeAvailable || inspection.Recovery.CancelAvailable {
		t.Fatalf("orphanable step projection = %#v", inspection.Recovery)
	}

	recovery := healthyRecovery(intent, 2, testCreatedAt.Add(4*time.Second))
	if _, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(4*time.Second), recovery); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(5*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_RECOVERED", Message: "fresh recovery proved the unknown outcome", CompletedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"no replay"}}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryCannotInventSideEffectOrReuseFailedPostObservation(t *testing.T) {
	t.Run("no-step-running", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		_, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(2*time.Second), healthyRecovery(intent, 2, testCreatedAt.Add(2*time.Second)))
		if err == nil || !strings.Contains(err.Error(), "orphaned side-effect boundary") {
			t.Fatalf("recovery without STEP_RUNNING error = %v", err)
		}
	})

	t.Run("known-failed-command", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
		exitCode := 1
		appendPayload(t, store, intent, testCreatedAt.Add(3*time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: "start-worker", Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
		post := healthyRecovery(intent, 2, testCreatedAt.Add(4*time.Second))
		post.Phase, post.RecoveryFencing = "POST_EXECUTION", nil
		appendPayload(t, store, intent, testCreatedAt.Add(4*time.Second), post)
		_, _, err := store.Append(intent.OperationID, 1, testCreatedAt.Add(5*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_SUCCEEDED", Message: "must reject failed command", CompletedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
		if err == nil || !strings.Contains(err.Error(), "healthy postconditions") {
			t.Fatalf("failed command fake success error = %v", err)
		}
	})

	t.Run("incomplete-recovery", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
		recovery := healthyRecovery(intent, 2, testCreatedAt.Add(3*time.Second))
		recovery.ObservationComplete = false
		if _, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(3*time.Second), recovery); err != nil {
			t.Fatal(err)
		}
		_, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(4*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_START_RECOVERED", Message: "must reject incomplete recovery", CompletedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
		if err == nil || !strings.Contains(err.Error(), "healthy postconditions") {
			t.Fatalf("incomplete recovery fake success error = %v", err)
		}
	})
}

func TestDanglingRecoveryCanStartAnotherFencedAttempt(t *testing.T) {
	store := NewStore(t.TempDir())
	intent := mustOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
	if _, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(3*time.Second), healthyRecovery(intent, 2, testCreatedAt.Add(3*time.Second))); err != nil {
		t.Fatal(err)
	}
	third := healthyRecovery(intent, 3, testCreatedAt.Add(4*time.Second))
	third.RecoveryFencing.Token = 3
	if _, _, err := store.Append(intent.OperationID, 3, testCreatedAt.Add(4*time.Second), third); err != nil {
		t.Fatal(err)
	}
	inspection, err := store.Inspect(intent.OperationID, testCreatedAt.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "RUNNING" || inspection.Phase != "VERIFYING" || !inspection.Recovery.ResumeAvailable || inspection.Recovery.CancelAvailable {
		t.Fatalf("dangling recovery projection = %#v", inspection)
	}
}

func TestRecoveryRequiresSameLockAndIncreasingToken(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*ObservationRecorded)
	}{
		{"different-lock", func(value *ObservationRecorded) { value.RecoveryFencing.LockID = "lock-" + strings.Repeat("9", 64) }},
		{"stale-token", func(value *ObservationRecorded) { value.RecoveryFencing.Token = 1 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := NewStore(t.TempDir())
			intent := mustOperation(t)
			if _, err := store.Save(intent); err != nil {
				t.Fatal(err)
			}
			appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
			appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "start-worker", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(2 * time.Second).Format(time.RFC3339Nano)})
			recovery := healthyRecovery(intent, 2, testCreatedAt.Add(3*time.Second))
			test.mutate(&recovery)
			_, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(3*time.Second), recovery)
			if err == nil || !strings.Contains(err.Error(), "increasing fencing token") {
				t.Fatalf("invalid recovery fencing error = %v", err)
			}
		})
	}
}

func TestRestartWorkflowRequiresOrderedDurableStepReceipts(t *testing.T) {
	store := NewStore(t.TempDir())
	intent := mustRestartWorkflowOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	pre := lifecyclePreObservation(intent, testCreatedAt.Add(2*time.Second))
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), pre)

	_, _, err := store.Append(intent.OperationID, 1, testCreatedAt.Add(3*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "restart-start", StepCode: StepCodeVMStartNoProvision, StartedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "next immutable step") {
		t.Fatalf("out-of-order first workflow step error = %v", err)
	}
	if got, _ := store.Inspect(intent.OperationID, testCreatedAt.Add(3*time.Second)); got.Journal.EntryCount != 2 {
		t.Fatalf("rejected workflow step became durable: %#v", got.Journal)
	}

	appendPayload(t, store, intent, testCreatedAt.Add(3*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "restart-cordon", StepCode: StepCodeNodeCordon, StartedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
	_, _, err = store.Append(intent.OperationID, 1, testCreatedAt.Add(4*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "restart-stop", ObservationDigest: testDigest, ReceiptDigest: testDigest, CompletedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "out of order") {
		t.Fatalf("step completion before receipts error = %v", err)
	}

	exitCode := 0
	cordonReceipt, _, err := store.Append(intent.OperationID, 1, testCreatedAt.Add(4*time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: "restart-cordon", Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.Append(intent.OperationID, 1, testCreatedAt.Add(5*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "restart-cordon", ObservationDigest: testDigest, ReceiptDigest: cordonReceipt.EntryDigest, CompletedAt: testCreatedAt.Add(5 * time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "out of order") {
		t.Fatalf("step completion before observation error = %v", err)
	}
	cordonObservation := lifecycleWorkflowObservation(intent, testCreatedAt.Add(5*time.Second), true)
	appendPayload(t, store, intent, testCreatedAt.Add(5*time.Second), cordonObservation)
	_, _, err = store.Append(intent.OperationID, 1, testCreatedAt.Add(6*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "restart-cordon", ObservationDigest: testDigest, ReceiptDigest: "sha256:" + strings.Repeat("9", 64), CompletedAt: testCreatedAt.Add(6 * time.Second).Format(time.RFC3339Nano)})
	if err == nil || !strings.Contains(err.Error(), "binding is invalid") {
		t.Fatalf("wrong workflow receipt error = %v", err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(6*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: "restart-cordon", ObservationDigest: testDigest, ReceiptDigest: cordonReceipt.EntryDigest, CompletedAt: testCreatedAt.Add(6 * time.Second).Format(time.RFC3339Nano)})

	now := testCreatedAt.Add(7 * time.Second)
	for _, step := range intent.Workflow[1:] {
		appendPayload(t, store, intent, now, StepRunning{Type: PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: now.Format(time.RFC3339Nano)})
		now = now.Add(time.Second)
		receipt, _, err := store.Append(intent.OperationID, 1, now, CommandCompleted{Type: PayloadCommandCompleted, StepID: step.StepID, Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: now.Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
		observation := lifecycleWorkflowObservation(intent, now, step.StepCode != StepCodeNodeUncordon)
		switch step.StepCode {
		case StepCodeNodeDrain:
			setDrainedWitness(&observation)
		case StepCodeVMStopGraceful:
			observation = stoppedWorkflowObservation(intent, now, testDigest)
		}
		appendPayload(t, store, intent, now, observation)
		now = now.Add(time.Second)
		appendPayload(t, store, intent, now, StepCompleted{Type: PayloadStepCompleted, StepID: step.StepID, ObservationDigest: testDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: now.Format(time.RFC3339Nano)})
		now = now.Add(time.Second)
	}
	appendPayload(t, store, intent, now, OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_RESTART_SUCCEEDED", Message: "all immutable workflow steps completed", CompletedAt: now.Format(time.RFC3339Nano), Evidence: []string{"cordon drain stop start and uncordon receipts verified"}})

	inspection, err := store.Inspect(intent.OperationID, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "SUCCEEDED" || inspection.LastCompletedStep != "restart-uncordon" || inspection.Journal.EntryCount != 23 {
		t.Fatalf("restart workflow projection = %#v", inspection)
	}
}

func TestWorkflowCannotSkipStepCompletionOrReplayUncertainStep(t *testing.T) {
	t.Run("terminal-before-step-completion", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustRestartWorkflowOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), lifecyclePreObservation(intent, testCreatedAt.Add(2*time.Second)))
		appendPayload(t, store, intent, testCreatedAt.Add(3*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "restart-cordon", StepCode: StepCodeNodeCordon, StartedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
		_, _, err := store.Append(intent.OperationID, 1, testCreatedAt.Add(4*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_RESTART_SUCCEEDED", Message: "must not skip receipts", CompletedAt: testCreatedAt.Add(4 * time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
		if err == nil || !strings.Contains(err.Error(), "every immutable workflow step receipt") {
			t.Fatalf("success without completed workflow error = %v", err)
		}
	})

	t.Run("uncertain-step-replay", func(t *testing.T) {
		store := NewStore(t.TempDir())
		intent := mustRestartWorkflowOperation(t)
		if _, err := store.Save(intent); err != nil {
			t.Fatal(err)
		}
		appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
		appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), lifecyclePreObservation(intent, testCreatedAt.Add(2*time.Second)))
		appendPayload(t, store, intent, testCreatedAt.Add(3*time.Second), StepRunning{Type: PayloadStepRunning, StepID: "restart-cordon", StepCode: StepCodeNodeCordon, StartedAt: testCreatedAt.Add(3 * time.Second).Format(time.RFC3339Nano)})
		recovery := stoppedWorkflowObservation(intent, testCreatedAt.Add(4*time.Second), testDigest)
		recovery.Phase = "RECOVERY"
		recovery.RecoveryFencing = &Fencing{LockID: intent.Fencing.LockID, Token: 2}
		_, _, err := store.Append(intent.OperationID, 2, testCreatedAt.Add(4*time.Second), recovery)
		if err == nil || !strings.Contains(err.Error(), "resume is unavailable") {
			t.Fatalf("lifecycle workflow recovery error = %v", err)
		}
	})
}

func TestStopWorkflowCanSucceedOnlyAfterBoundReceiptAndStoppedObservation(t *testing.T) {
	store := NewStore(t.TempDir())
	intent := mustStopWorkflowOperation(t)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), lifecyclePreObservation(intent, testCreatedAt.Add(2*time.Second)))
	exitCode := 0
	now := testCreatedAt.Add(3 * time.Second)
	for _, step := range intent.Workflow {
		appendPayload(t, store, intent, now, StepRunning{Type: PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: now.Format(time.RFC3339Nano)})
		now = now.Add(time.Second)
		receipt, _, err := store.Append(intent.OperationID, 1, now, CommandCompleted{Type: PayloadCommandCompleted, StepID: step.StepID, Outcome: "EXITED", ExitCode: &exitCode, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: now.Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
		observation := lifecycleWorkflowObservation(intent, now, true)
		if step.StepCode == StepCodeNodeDrain {
			setDrainedWitness(&observation)
		}
		if step.StepCode == StepCodeVMStopGraceful {
			observation = stoppedWorkflowObservation(intent, now, testDigest)
		}
		appendPayload(t, store, intent, now, observation)
		now = now.Add(time.Second)
		appendPayload(t, store, intent, now, StepCompleted{Type: PayloadStepCompleted, StepID: step.StepID, ObservationDigest: testDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: now.Format(time.RFC3339Nano)})
		now = now.Add(time.Second)
	}
	appendPayload(t, store, intent, now, OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "VM_STOP_SUCCEEDED", Message: "the stop workflow receipts and postcondition are complete", CompletedAt: now.Format(time.RFC3339Nano), Evidence: []string{"cordon drain and stopped identity verified"}})
	inspection, err := store.Inspect(intent.OperationID, now.Add(time.Second))
	if err != nil || inspection.Status != "SUCCEEDED" || inspection.LastCompletedStep != "stop-worker" {
		t.Fatalf("stop workflow projection = %#v, %v", inspection, err)
	}
}

func TestWorkflowDefinitionIsImmutableAndActionSpecific(t *testing.T) {
	intent := mustRestartWorkflowOperation(t)
	tampered := intent
	tampered.Workflow = cloneWorkflow(intent.Workflow)
	tampered.Workflow[0].CommandKind = CommandVagrantStart
	if err := ValidateIntegrity(tampered); err == nil || !strings.Contains(err.Error(), "command kind") {
		t.Fatalf("tampered workflow validation error = %v", err)
	}

	invalid := intent
	invalid.OperationDigest = ""
	invalid.Workflow = []WorkflowStep{
		{StepID: "restart-start", StepCode: StepCodeVMStartNoProvision, CommandKind: CommandVagrantStart, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-drain", StepCode: StepCodeNodeDrain, CommandKind: CommandKubectlDrain, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-stop", StepCode: StepCodeVMStopGraceful, CommandKind: CommandVagrantStop, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-cordon", StepCode: StepCodeNodeCordon, CommandKind: CommandKubectlCordon, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-uncordon", StepCode: StepCodeNodeUncordon, CommandKind: CommandKubectlUncordon, RequiredReceipt: ReceiptCommand},
	}
	if _, err := NewIntent(invalid); err == nil || !strings.Contains(err.Error(), "step order") {
		t.Fatalf("wrong action workflow order error = %v", err)
	}

	missingUncordon := intent
	missingUncordon.OperationDigest = ""
	missingUncordon.Workflow = append([]WorkflowStep(nil), missingUncordon.Workflow[:4]...)
	if _, err := NewIntent(missingUncordon); err == nil || !strings.Contains(err.Error(), "workflow does not match") {
		t.Fatalf("restart without durable uncordon workflow validation error = %v", err)
	}
}

func TestClusterOperationIntentBindsCompleteFixedRestartWorkflow(t *testing.T) {
	intent := mustClusterWorkflowOperation(t, ActionClusterRestart)
	if intent.Target.Kind != "Cluster" || intent.Target.Name != "cluster" || intent.RiskLevel != RiskR3 || len(intent.Workflow) != 6 || intent.Executor.ClusterBinding == nil {
		t.Fatalf("cluster intent = %#v", intent)
	}
	if err := ValidateIntegrity(intent); err != nil {
		t.Fatalf("ValidateIntegrity(cluster) = %v", err)
	}
	tampered := intent
	tampered.Workflow = cloneWorkflow(intent.Workflow)
	tampered.Workflow[0], tampered.Workflow[1] = tampered.Workflow[1], tampered.Workflow[0]
	tampered.OperationDigest = ""
	if _, err := NewIntent(tampered); err == nil {
		t.Fatal("NewIntent accepted reordered cluster workflow")
	}
}

func TestClusterWorkflowProjectionAcceptsPerNodeStepEvidence(t *testing.T) {
	intent := mustClusterWorkflowOperation(t, ActionClusterStop)
	workspace := t.TempDir()
	store := NewStore(workspace)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, intent, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: intent.ClaimBinding.ClaimID, ClaimDigest: intent.ClaimBinding.ClaimDigest, ClaimedAt: intent.ClaimBinding.ClaimedAt})
	pre := clusterNodeObservation(intent, intent.Workflow[0].Resource, "RUNNING_HEALTHY", "running", "running", "reachable", "ready")
	pre.Phase = "PRE_EXECUTION"
	appendPayload(t, store, intent, testCreatedAt.Add(2*time.Second), pre)
	for index, step := range intent.Workflow {
		at := testCreatedAt.Add(time.Duration(3+index*4) * time.Second)
		appendPayload(t, store, intent, at, StepRunning{Type: PayloadStepRunning, StepID: step.StepID, StepCode: step.StepCode, StartedAt: at.Format(time.RFC3339Nano)})
		code := 0
		receipt, _, err := store.Append(intent.OperationID, 1, at.Add(time.Second), CommandCompleted{Type: PayloadCommandCompleted, StepID: step.StepID, Outcome: "EXITED", ExitCode: &code, StdoutDigest: testDigest, StderrDigest: testDigest, FinishedAt: at.Add(time.Second).Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		observation := clusterNodeObservation(intent, step.Resource, "STOPPED", "poweroff", "shut off", "unavailable", "unavailable")
		observation.ObservedAt = at.Add(2 * time.Second).Format(time.RFC3339Nano)
		appendPayload(t, store, intent, at.Add(2*time.Second), observation)
		appendPayload(t, store, intent, at.Add(3*time.Second), StepCompleted{Type: PayloadStepCompleted, StepID: step.StepID, ObservationDigest: observation.ObservedStateDigest, ReceiptDigest: receipt.EntryDigest, CompletedAt: at.Add(3 * time.Second).Format(time.RFC3339Nano)})
	}
	appendPayload(t, store, intent, testCreatedAt.Add(20*time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "SUCCEEDED", SideEffectState: "STARTED", ReasonCode: "CLUSTER_WORKFLOW_SUCCEEDED", Message: "all cluster steps completed", CompletedAt: testCreatedAt.Add(20 * time.Second).Format(time.RFC3339Nano), Evidence: []string{"fixed cluster workflow"}})
	inspection, err := store.Inspect(intent.OperationID, testCreatedAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Status != "SUCCEEDED" || inspection.LastCompletedStep != intent.Workflow[len(intent.Workflow)-1].StepID {
		t.Fatalf("cluster inspection = %#v", inspection)
	}
}

func clusterNodeObservation(intent Operation, name, health, vagrantState, libvirtState, sshState, kubernetesState string) ObservationRecorded {
	var uuid, ip string
	for _, machine := range intent.Baseline.VMs {
		if machine.Name == name {
			uuid, ip = machine.LibvirtUUID, "192.168.200."+name[len(name)-1:]
			break
		}
	}
	ready, cni, daemons := false, false, false
	if health == "RUNNING_HEALTHY" {
		ready, cni, daemons = true, true, true
	}
	return ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: testCreatedAt.Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true,
		Target: TargetObservation{Name: name, Health: health, VagrantState: vagrantState, LibvirtState: libvirtState, SSHState: sshState, KubernetesState: kubernetesState, NodeReady: &ready, CNIHealthy: &cni, CriticalDaemonSetsHealthy: &daemons, LibvirtUUID: &uuid, InternalIP: &ip}}
}

func TestBaselineFindingDigestExcludesOnlyTargetResource(t *testing.T) {
	targetFinding := vm.Finding{Code: "VM_STOPPED", Severity: "warning", Source: "vagrant", Resource: "k8s-3", Message: "target is stopped"}
	nonTargetFinding := vm.Finding{Code: "VM_DEGRADED", Severity: "warning", Source: "libvirt", Resource: "k8s-4", Message: "non-target degraded"}
	observed := vm.List{Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"}, Findings: []vm.Finding{targetFinding, nonTargetFinding}, Machines: []vm.Machine{baselineMachine("k8s-3", true), baselineMachine("k8s-4", false)}}
	first, err := NewBaselineSnapshot(observed, "k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	observed.Findings = []vm.Finding{nonTargetFinding}
	withoutTarget, _ := NewBaselineSnapshot(observed, "k8s-3")
	if first.EnvironmentFindingsDigest != withoutTarget.EnvironmentFindingsDigest {
		t.Fatal("target-scoped dynamic finding changed environment findings digest")
	}
	observed.Findings = nil
	withoutNonTarget, _ := NewBaselineSnapshot(observed, "k8s-3")
	if first.EnvironmentFindingsDigest == withoutNonTarget.EnvironmentFindingsDigest {
		t.Fatal("non-target finding drift was not bound")
	}
}

func TestNormalizeLifecycleSSHObservationRestoresStoppedEndpoint(t *testing.T) {
	observed := vm.List{Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"}, Machines: []vm.Machine{baselineMachine("k8s-3", false)}}
	baseline, err := NewBaselineSnapshot(observed, "k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	stopped := observed
	stopped.Machines = append([]vm.Machine(nil), observed.Machines...)
	stopped.Machines[0].Network.SSHHost = ""
	stopped.Machines[0].Network.SSHPort = 0
	stopped.Machines[0].Network.SSHState = "unavailable"

	normalized, err := normalizeLifecycleSSHObservation(stopped, baseline, "k8s-3")
	if err != nil {
		t.Fatalf("normalizeLifecycleSSHObservation() error = %v", err)
	}
	if got := normalized.Machines[0].Network.SSHHost; got != baseline.VMs[0].SSHHost {
		t.Fatalf("normalized SSH host = %q, want %q", got, baseline.VMs[0].SSHHost)
	}
	if got := normalized.Machines[0].Network.SSHPort; got != baseline.VMs[0].SSHPort {
		t.Fatalf("normalized SSH port = %d, want %d", got, baseline.VMs[0].SSHPort)
	}
	if stopped.Machines[0].Network.SSHHost != "" || stopped.Machines[0].Network.SSHPort != 0 {
		t.Fatal("normalization mutated the input observation")
	}
	got, err := plan.VMLifecycleStaticDigest(normalized.Machines[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := baseline.VMs[0].VMLifecycleStaticDigest; got != want {
		t.Fatalf("normalized lifecycle digest = %s, want %s", got, want)
	}
}

func TestNormalizeLifecycleSSHObservationRejectsEndpointDrift(t *testing.T) {
	observed := vm.List{Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"}, Machines: []vm.Machine{baselineMachine("k8s-3", false)}}
	baseline, err := NewBaselineSnapshot(observed, "k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*vm.Machine)
	}{
		{name: "host drift", mutate: func(machine *vm.Machine) { machine.Network.SSHHost = "127.0.0.2" }},
		{name: "port drift", mutate: func(machine *vm.Machine) { machine.Network.SSHPort = 2222 }},
		{name: "partial endpoint", mutate: func(machine *vm.Machine) { machine.Network.SSHHost = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := observed
			candidate.Machines = append([]vm.Machine(nil), observed.Machines...)
			test.mutate(&candidate.Machines[0])
			if _, err := normalizeLifecycleSSHObservation(candidate, baseline, "k8s-3"); err == nil {
				t.Fatal("normalizeLifecycleSSHObservation() accepted SSH endpoint drift")
			}
		})
	}
}

func TestValidateLifecycleBaselineAcceptsStoppedObservationWithoutSSHEndpoint(t *testing.T) {
	observed := vm.List{Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"}, Machines: []vm.Machine{baselineMachine("k8s-3", false)}}
	baseline, err := NewBaselineSnapshot(observed, "k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	intent := mustStopWorkflowOperation(t)
	intent.Baseline = baseline
	intent.Target.LibvirtUUID = observed.Machines[0].Identity.LibvirtUUID
	nodeName, nodeUID := observed.Machines[0].Identity.KubernetesNode, observed.Machines[0].Identity.KubernetesNodeUID
	intent.Target.KubernetesNodeName, intent.Target.KubernetesNodeUID = &nodeName, &nodeUID
	intent.Target.InternalIP = observed.Machines[0].Network.InternalIP
	intent.OperationDigest = ""
	intent, err = NewIntent(intent)
	if err != nil {
		t.Fatal(err)
	}

	stopped := observed
	stopped.Machines = append([]vm.Machine(nil), observed.Machines...)
	target := &stopped.Machines[0]
	target.Health, target.VagrantState, target.LibvirtState, target.KubernetesState = "STOPPED", "poweroff", "shut off", "not-ready"
	target.Power = vm.Power{Desired: "stopped", Vagrant: "poweroff", Libvirt: "shut off"}
	target.Network.SSHHost, target.Network.SSHPort, target.Network.SSHState = "", 0, "unavailable"
	target.Kubernetes.Ready, target.Kubernetes.Unschedulable = false, true

	if err := ValidateLifecycleBaseline(intent, stopped); err != nil {
		t.Fatalf("ValidateLifecycleBaseline() rejected legal stopped observation: %v", err)
	}
}

func TestEnvironmentBaselineSkipsDestroyedConfigPlaceholders(t *testing.T) {
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "unavailable", KubernetesAPI: "unavailable"},
	}
	for index := 1; index <= 5; index++ {
		observed.Machines = append(observed.Machines, vm.Machine{
			Name:         fmt.Sprintf("k8s-%d", index),
			Expected:     true,
			Managed:      true,
			VagrantState: "not_created",
			LibvirtState: "unknown",
		})
	}
	baseline, err := NewEnvironmentBaselineSnapshot(observed)
	if err != nil {
		t.Fatalf("NewEnvironmentBaselineSnapshot() error = %v", err)
	}
	if !baseline.SourcesComplete || len(baseline.VMs) != 0 {
		t.Fatalf("destroyed baseline = %#v, want complete with no VM identities", baseline)
	}
	observed.Machines[0].VagrantState = "running"
	if _, err := NewEnvironmentBaselineSnapshot(observed); err == nil {
		t.Fatal("identity-less running placeholder unexpectedly accepted")
	}
}

func TestConcurrentAppendIsContiguousAcrossStoreInstances(t *testing.T) {
	workspace := t.TempDir()
	operation := mustOperation(t)
	first := NewStore(workspace)
	if _, err := first.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, first, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
	const workers = 32
	start := make(chan struct{})
	errorsChannel := make(chan error, workers)
	var wait sync.WaitGroup
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			store := NewStore(workspace)
			_, _, err := store.Append(operation.OperationID, 1, testCreatedAt.Add(2*time.Second), preObservation(operation))
			errorsChannel <- err
		}(index)
	}
	close(start)
	wait.Wait()
	close(errorsChannel)
	for err := range errorsChannel {
		if err != nil {
			t.Errorf("concurrent Append error = %v", err)
		}
	}
	inspection, err := first.Inspect(operation.OperationID, testCreatedAt.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Journal.EntryCount != workers+1 || inspection.Journal.LastSequence != workers+1 {
		t.Fatalf("journal = %#v", inspection.Journal)
	}
}

func TestStoreRejectsTamperingAndUnsafeArtifacts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, workspace string, operation Operation)
	}{
		{"duplicate-key", func(t *testing.T, workspace string, operation Operation) {
			path := headerPath(workspace, operation.OperationID)
			contents := mustRead(t, path)
			contents = bytes.Replace(contents, []byte("{\n"), []byte("{\n  \"kind\": \"Operation\",\n"), 1)
			mustWrite(t, path, contents)
		}},
		{"unknown-field", func(t *testing.T, workspace string, operation Operation) {
			path := headerPath(workspace, operation.OperationID)
			contents := mustRead(t, path)
			contents = bytes.Replace(contents, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1)
			mustWrite(t, path, contents)
		}},
		{"trailing-json", func(t *testing.T, workspace string, operation Operation) {
			path := headerPath(workspace, operation.OperationID)
			contents := append(mustRead(t, path), []byte("{}\n")...)
			mustWrite(t, path, contents)
		}},
		{"permissions", func(t *testing.T, workspace string, operation Operation) {
			if err := os.Chmod(headerPath(workspace, operation.OperationID), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, workspace string, operation Operation) {
			path := headerPath(workspace, operation.OperationID)
			target := filepath.Join(workspace, "other.json")
			mustWrite(t, target, mustRead(t, path))
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"oversize", func(t *testing.T, workspace string, operation Operation) {
			path := headerPath(workspace, operation.OperationID)
			mustWrite(t, path, bytes.Repeat([]byte{'x'}, int(maxStoredOperationSize+1)))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			operation := mustOperation(t)
			store := NewStore(workspace)
			if _, err := store.Save(operation); err != nil {
				t.Fatal(err)
			}
			test.mutate(t, workspace, operation)
			if _, err := store.Inspect(operation.OperationID, testCreatedAt); err == nil {
				t.Fatal("Inspect tampered artifact error = nil")
			}
		})
	}
}

func TestJournalRejectsHashTamperUnknownFileAndGap(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(t *testing.T, workspace string, operation Operation)
	}{
		{"hash", func(t *testing.T, workspace string, operation Operation) {
			path := journalPath(workspace, operation.OperationID, 1)
			contents := bytes.Replace(mustRead(t, path), []byte(testDigest), []byte("sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"), 1)
			mustWrite(t, path, contents)
		}},
		{"unknown-file", func(t *testing.T, workspace string, operation Operation) {
			mustWrite(t, filepath.Join(filepath.Dir(journalPath(workspace, operation.OperationID, 1)), "notes.txt"), []byte("unsafe"))
		}},
		{"gap", func(t *testing.T, workspace string, operation Operation) {
			source := journalPath(workspace, operation.OperationID, 1)
			destination := journalPath(workspace, operation.OperationID, 2)
			if err := os.Rename(source, destination); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			operation := mustOperation(t)
			store := NewStore(workspace)
			if _, err := store.Save(operation); err != nil {
				t.Fatal(err)
			}
			appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
			test.mutate(t, workspace, operation)
			if _, err := store.Inspect(operation.OperationID, testCreatedAt.Add(time.Hour)); err == nil {
				t.Fatal("Inspect corrupted journal error = nil")
			}
		})
	}
}

func TestFailedJournalPublishLeavesPriorProjectionIntact(t *testing.T) {
	workspace := t.TempDir()
	operation := mustOperation(t)
	underlying := controlstate.New(workspace)
	store := newStoreWithArtifacts(workspace, underlying)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
	failing := newStoreWithArtifacts(workspace, &failPublishStore{artifactStore: underlying, failDirectory: journalDirectory(operation.OperationID)})
	_, _, err := failing.Append(operation.OperationID, 1, testCreatedAt.Add(2*time.Second), preObservation(operation))
	if err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("Append error = %v", err)
	}
	inspection, err := store.Inspect(operation.OperationID, testCreatedAt.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Journal.EntryCount != 1 || inspection.Phase != "CLAIM_RECORDED" {
		t.Fatalf("projection changed after failed publication: %#v", inspection)
	}
}

func TestPostPublishReadFailureReportsDurableEvent(t *testing.T) {
	workspace := t.TempDir()
	operation := mustOperation(t)
	underlying := controlstate.New(workspace)
	store := newStoreWithArtifacts(workspace, underlying)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), ClaimRecorded{Type: PayloadClaimRecorded, ClaimID: operation.ClaimBinding.ClaimID, ClaimDigest: operation.ClaimBinding.ClaimDigest, ClaimedAt: operation.ClaimBinding.ClaimedAt})
	fault := &failReadAfterPublishStore{artifactStore: underlying, directory: journalDirectory(operation.OperationID), filename: journalFilename(2)}
	failing := newStoreWithArtifacts(workspace, fault)
	entry, path, err := failing.Append(operation.OperationID, 1, testCreatedAt.Add(2*time.Second), preObservation(operation))
	if err == nil || !strings.Contains(err.Error(), "published but verified readback failed") {
		t.Fatalf("Append error = %v", err)
	}
	if entry.Sequence != 2 || path == "" {
		t.Fatalf("post-publication error lost durable identity: entry=%#v path=%q", entry, path)
	}
	inspection, err := store.Inspect(operation.OperationID, testCreatedAt.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Journal.EntryCount != 2 {
		t.Fatalf("durable event missing after injected readback failure: %#v", inspection.Journal)
	}
}

type failPublishStore struct {
	artifactStore
	failDirectory string
}

type failReadAfterPublishStore struct {
	artifactStore
	directory string
	filename  string
	mu        sync.Mutex
	armed     bool
	failed    bool
}

func (s *failReadAfterPublishStore) Publish(directory, filename string, contents []byte, maxSize int64) (string, error) {
	path, err := s.artifactStore.Publish(directory, filename, contents, maxSize)
	if err == nil && directory == s.directory && filename == s.filename {
		s.mu.Lock()
		s.armed = true
		s.mu.Unlock()
	}
	return path, err
}
func (s *failReadAfterPublishStore) Read(directory, filename string, maxSize int64) ([]byte, error) {
	s.mu.Lock()
	if s.armed && !s.failed && directory == s.directory && filename == s.filename {
		s.failed = true
		s.mu.Unlock()
		return nil, errors.New("injected post-publish read failure")
	}
	s.mu.Unlock()
	return s.artifactStore.Read(directory, filename, maxSize)
}

func (s *failPublishStore) Publish(directory, filename string, contents []byte, maxSize int64) (string, error) {
	if directory == s.failDirectory {
		return "", errors.New("injected publish failure")
	}
	return s.artifactStore.Publish(directory, filename, contents, maxSize)
}

func mustOperation(t *testing.T) Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("1", 64)
	approvalID := "approval-" + strings.Repeat("2", 64)
	operationID, err := admission.DeriveOperationID(planID, approvalID, "env-operation-test", ActionVMStart, "vm.start:k8s-3")
	if err != nil {
		t.Fatal(err)
	}
	nodeName, nodeUID := "k8s-3", "node-uid"
	internalIP, cordoned := "192.168.200.103", false
	value, err := NewIntent(Operation{OperationID: operationID, CreatedAt: testCreatedAt.Format(time.RFC3339Nano), RequestID: "request-1", CLIVersion: "test",
		PlanBinding: PlanBinding{PlanID: planID, PlanDigest: testDigest}, ApprovalBinding: ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: testDigest}, ClaimBinding: ClaimBinding{ClaimID: "claim-" + strings.Repeat("3", 64), ClaimDigest: testDigest, ClaimedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano)}, EnvironmentBinding: EnvironmentBinding{EnvironmentID: "env-operation-test", WorkspaceDigest: testDigest, ManagedEnvironmentDigest: testDigest}, Scope: "vm.start:k8s-3", Target: Target{Name: "k8s-3", VagrantMachine: "k8s-3", LibvirtUUID: "11111111-2222-3333-4444-555555555555", KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: "192.168.200.103"}, Basis: plan.Basis{ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest}, Baseline: BaselineSnapshot{SourcesComplete: true, SourcesDigest: testDigest, EnvironmentFindingsDigest: testDigest, VMs: []BaselineVM{{Name: "k8s-3", LibvirtUUID: "11111111-2222-3333-4444-555555555555", Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off", KubernetesNodeName: &nodeName, KubernetesNodeUID: &nodeUID, InternalIP: &internalIP, Cordoned: &cordoned, DisksDigest: testDigest, MachineDigest: testDigest, VMStartStaticDigest: testDigest, VMLifecycleStaticDigest: testDigest}}}, Fencing: Fencing{LockID: "lock-" + strings.Repeat("4", 64), Token: 1}, Executor: Executor{ExecutablePathDigest: testDigest, Arguments: []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"}, WorkingDirectoryDigest: testDigest, ExecutionTimeoutSeconds: 60, PostconditionTimeoutSeconds: 60}})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func mustClusterWorkflowOperation(t *testing.T, action string) Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("5", 64)
	approvalID := "approval-" + strings.Repeat("6", 64)
	scope := action + ":cluster"
	operationID, err := admission.DeriveOperationID(planID, approvalID, "env-operation-test", action, scope)
	if err != nil {
		t.Fatal(err)
	}
	workflow := clusterWorkflowSteps(action, 3)
	value := Operation{
		OperationID: operationID, CreatedAt: testCreatedAt.Format(time.RFC3339Nano), RequestID: "cluster-request", CLIVersion: "test",
		PlanBinding: PlanBinding{PlanID: planID, PlanDigest: testDigest}, ApprovalBinding: ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: testDigest},
		ClaimBinding:       ClaimBinding{ClaimID: "claim-" + strings.Repeat("7", 64), ClaimDigest: testDigest, ClaimedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano)},
		EnvironmentBinding: EnvironmentBinding{EnvironmentID: "env-operation-test", WorkspaceDigest: testDigest, ManagedEnvironmentDigest: testDigest},
		Action:             action, Scope: scope, Basis: plan.Basis{ConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest, InventoryDigest: testDigest},
		Baseline: BaselineSnapshot{SourcesComplete: true, SourcesDigest: testDigest, EnvironmentFindingsDigest: testDigest, VMs: clusterBaselineVMs()},
		Fencing:  Fencing{LockID: "lock-" + strings.Repeat("8", 64), Token: 1},
		Executor: Executor{ClusterBinding: &ClusterExecutionBinding{VagrantExecutablePathDigest: testDigest, WorkspaceDigest: testDigest, VagrantEnvironmentPolicy: EnvironmentPolicyVagrantCleanAllowlist, HaltExecutionTimeoutSeconds: LifecycleHaltExecutionTimeoutSeconds, StartExecutionTimeoutSeconds: LifecycleStartExecutionTimeoutSeconds, PostconditionTimeoutSeconds: LifecyclePostconditionTimeoutSeconds}},
		Workflow: workflow,
	}
	created, err := NewIntent(value)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func mustNodeAddOperation(t *testing.T) Operation {
	t.Helper()
	planID := "plan-" + strings.Repeat("9", 64)
	approvalID := "approval-" + strings.Repeat("a", 64)
	scope := ActionNodeAdd + ":k8s-4"
	operationID, err := admission.DeriveOperationID(planID, approvalID, "env-operation-test", ActionNodeAdd, scope)
	if err != nil {
		t.Fatal(err)
	}
	value := Operation{
		OperationID: operationID, CreatedAt: testCreatedAt.Format(time.RFC3339Nano), RequestID: "node-add-request", CLIVersion: "test",
		PlanBinding: PlanBinding{PlanID: planID, PlanDigest: testDigest}, ApprovalBinding: ApprovalBinding{ApprovalID: approvalID, ApprovalDigest: testDigest},
		ClaimBinding:       ClaimBinding{ClaimID: "claim-" + strings.Repeat("b", 64), ClaimDigest: testDigest, ClaimedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano)},
		EnvironmentBinding: EnvironmentBinding{EnvironmentID: "env-operation-test", WorkspaceDigest: testDigest, ManagedEnvironmentDigest: testDigest},
		Action:             ActionNodeAdd, Scope: scope, Target: Target{Name: "k8s-4"},
		Basis:    plan.Basis{ConfigDigest: testDigest, EnvironmentConfigDigest: testDigest, ManagedStateDigest: testDigest, ObservedStateDigest: testDigest, InventoryDigest: testDigest},
		Baseline: BaselineSnapshot{SourcesComplete: true, SourcesDigest: testDigest, EnvironmentFindingsDigest: testDigest, VMs: clusterBaselineVMs()},
		Fencing:  Fencing{LockID: "lock-" + strings.Repeat("c", 64), Token: 1},
		Executor: Executor{EnvironmentBinding: &EnvironmentExecutionBinding{
			VagrantExecutablePathDigest: testDigest, AnsibleExecutablePathDigest: testDigest, WorkspaceDigest: testDigest, RepositoryDigest: testDigest,
			EnvironmentPolicy: "CLEAN_ALLOWLIST_ENVIRONMENT_V1", ProvisionExecutionTimeoutSec: 3600, CommandExecutionTimeoutSec: 1800, PostconditionTimeoutSec: 600,
		}},
		Workflow: []WorkflowStep{
			{StepID: "environment-01", StepCode: StepCodeNodeAddVM, CommandKind: CommandVagrantStart, Resource: "k8s-4", RequiredReceipt: ReceiptCommand},
			{StepID: "environment-02", StepCode: StepCodeNodeAddGuestBaseline, CommandKind: CommandVagrantGuestBaseline, Resource: "k8s-4", RequiredReceipt: ReceiptCommand},
			{StepID: "environment-03", StepCode: StepCodeNodeAddFacts, CommandKind: CommandKubesprayFacts, Resource: "k8s-4", RequiredReceipt: ReceiptCommand},
			{StepID: "environment-04", StepCode: StepCodeNodeAddScale, CommandKind: CommandKubesprayScale, Resource: "k8s-4", RequiredReceipt: ReceiptCommand},
			{StepID: "environment-05", StepCode: StepCodeEnvironmentVerify, CommandKind: CommandEnvironmentVerify, Resource: "k8s-4", RequiredReceipt: ReceiptCommand},
		},
	}
	created, err := NewIntent(value)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func clusterWorkflowSteps(action string, count int) []WorkflowStep {
	steps := make([]WorkflowStep, 0, count*2)
	appendPhase := func(offset int, code, command, operationCode string, descending bool) {
		for index := 0; index < count; index++ {
			node := index + 1
			if descending {
				node = count - index
			}
			steps = append(steps, WorkflowStep{StepID: fmt.Sprintf("cluster-%02d-%s", offset+index+1, operationCode), StepCode: code, CommandKind: command, Resource: fmt.Sprintf("k8s-%d", node), RequiredReceipt: ReceiptCommand})
		}
	}
	switch action {
	case ActionClusterStop:
		appendPhase(0, StepCodeClusterHalt, CommandVagrantStop, "halt", true)
	case ActionClusterStart:
		appendPhase(0, StepCodeClusterUp, CommandVagrantStart, "start", false)
	case ActionClusterRestart:
		appendPhase(0, StepCodeClusterHalt, CommandVagrantStop, "halt", true)
		appendPhase(count, StepCodeClusterUp, CommandVagrantStart, "start", false)
	}
	return steps
}

func clusterBaselineVMs() []BaselineVM {
	result := make([]BaselineVM, 0, 3)
	for index := 1; index <= 3; index++ {
		uuid := fmt.Sprintf("11111111-2222-3333-4444-%012d", index)
		result = append(result, BaselineVM{Name: fmt.Sprintf("k8s-%d", index), LibvirtUUID: uuid, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", DisksDigest: testDigest, MachineDigest: testDigest, VMStartStaticDigest: testDigest, VMLifecycleStaticDigest: testDigest})
	}
	return result
}

func mustRestartWorkflowOperation(t *testing.T) Operation {
	t.Helper()
	value := mustOperation(t)
	value.Action = ActionVMRestart
	value.Scope = ActionVMRestart + ":" + value.Target.Name
	value.OperationDigest = ""
	value.Target.InitialHealth = "RUNNING_HEALTHY"
	value.Target.InitialBootID = "boot-before-restart"
	value.Basis.InventoryDigest = testDigest
	value.Basis.DisruptionDigest = testDigest
	value.Baseline.VMs[0].Health = "RUNNING_HEALTHY"
	value.Baseline.VMs[0].VagrantState = "running"
	value.Baseline.VMs[0].LibvirtState = "running"
	value.Executor = Executor{LifecycleBinding: lifecycleExecutionBinding(testDigest)}
	value.Workflow = []WorkflowStep{
		{StepID: "restart-cordon", StepCode: StepCodeNodeCordon, CommandKind: CommandKubectlCordon, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-drain", StepCode: StepCodeNodeDrain, CommandKind: CommandKubectlDrain, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-stop", StepCode: StepCodeVMStopGraceful, CommandKind: CommandVagrantStop, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-start", StepCode: StepCodeVMStartNoProvision, CommandKind: CommandVagrantStart, RequiredReceipt: ReceiptCommand},
		{StepID: "restart-uncordon", StepCode: StepCodeNodeUncordon, CommandKind: CommandKubectlUncordon, RequiredReceipt: ReceiptCommand},
	}
	operationID, err := admission.DeriveOperationID(value.PlanBinding.PlanID, value.ApprovalBinding.ApprovalID, value.EnvironmentBinding.EnvironmentID, value.Action, value.Scope)
	if err != nil {
		t.Fatal(err)
	}
	value.OperationID = operationID
	value, err = NewIntent(value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func lifecycleExecutionBinding(workspaceDigest string) *LifecycleExecutionBinding {
	return &LifecycleExecutionBinding{
		VagrantExecutablePathDigest: testDigest,
		KubectlExecutablePathDigest: testDigest,
		KubeconfigPathDigest:        testDigest,
		WorkspaceDigest:             workspaceDigest,
		VagrantEnvironmentPolicy:    EnvironmentPolicyVagrantCleanAllowlist,
		KubectlEnvironmentPolicy:    EnvironmentPolicyKubectlCleanAllowlist,
		TimeoutPolicy:               FixedLifecycleTimeoutPolicy(),
	}
}

func mustStopWorkflowOperation(t *testing.T) Operation {
	t.Helper()
	value := mustRestartWorkflowOperation(t)
	value.Action = ActionVMStop
	value.Scope = ActionVMStop + ":" + value.Target.Name
	value.OperationDigest = ""
	value.Target.InitialBootID = ""
	value.Workflow = []WorkflowStep{
		{StepID: "stop-cordon", StepCode: StepCodeNodeCordon, CommandKind: CommandKubectlCordon, RequiredReceipt: ReceiptCommand},
		{StepID: "stop-drain", StepCode: StepCodeNodeDrain, CommandKind: CommandKubectlDrain, RequiredReceipt: ReceiptCommand},
		{StepID: "stop-worker", StepCode: StepCodeVMStopGraceful, CommandKind: CommandVagrantStop, RequiredReceipt: ReceiptCommand},
	}
	operationID, err := admission.DeriveOperationID(value.PlanBinding.PlanID, value.ApprovalBinding.ApprovalID, value.EnvironmentBinding.EnvironmentID, value.Action, value.Scope)
	if err != nil {
		t.Fatal(err)
	}
	value.OperationID = operationID
	value, err = NewIntent(value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func stoppedWorkflowObservation(intent Operation, at time.Time, observedDigest string) ObservationRecorded {
	ready, unhealthy, cordoned := false, false, true
	uuid, uid, internalIP := intent.Target.LibvirtUUID, *intent.Target.KubernetesNodeUID, intent.Target.InternalIP
	return ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: at.Format(time.RFC3339Nano), ObservedStateDigest: observedDigest, ObservationComplete: true,
		Target: TargetObservation{Name: intent.Target.Name, Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off", SSHState: "unavailable", KubernetesState: "not-ready", NodeReady: &ready, CNIHealthy: &unhealthy, CriticalDaemonSetsHealthy: &unhealthy, LibvirtUUID: &uuid, KubernetesNodeUID: &uid, InternalIP: &internalIP, NodeUnschedulable: &cordoned}}
}

func lifecyclePreObservation(intent Operation, at time.Time) ObservationRecorded {
	observation := lifecycleWorkflowObservation(intent, at, false)
	observation.Phase = "PRE_EXECUTION"
	if intent.Action == ActionVMRestart {
		bootID := intent.Target.InitialBootID
		observation.Target.BootID = &bootID
	}
	return observation
}

func lifecycleWorkflowObservation(intent Operation, at time.Time, cordoned bool) ObservationRecorded {
	ready, healthy := true, true
	uuid, uid, internalIP := intent.Target.LibvirtUUID, *intent.Target.KubernetesNodeUID, intent.Target.InternalIP
	bootID := "boot-after-restart"
	if intent.Action != ActionVMRestart {
		bootID = ""
	}
	target := TargetObservation{Name: intent.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &uuid, KubernetesNodeUID: &uid, InternalIP: &internalIP, NodeUnschedulable: &cordoned}
	if bootID != "" {
		target.BootID = &bootID
	}
	return ObservationRecorded{Type: PayloadObservation, Phase: "POST_EXECUTION", ObservedAt: at.Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: target}
}

func setDrainedWitness(observation *ObservationRecorded) {
	drained := true
	digest := testDigest
	observation.Target.WorkloadsDrained = &drained
	observation.Target.DrainEvidenceDigest = &digest
}

func preObservation(operation Operation) ObservationRecorded {
	return ObservationRecorded{Type: PayloadObservation, Phase: "PRE_EXECUTION", ObservedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: TargetObservation{Name: operation.Target.Name, Health: "STOPPED", VagrantState: "poweroff", LibvirtState: "shut off", SSHState: "unavailable", KubernetesState: "not-ready"}}
}
func healthyRecovery(operation Operation, attempt int, at time.Time) ObservationRecorded {
	ready, healthy, schedulable := true, true, false
	uuid, uid, internalIP := operation.Target.LibvirtUUID, *operation.Target.KubernetesNodeUID, operation.Target.InternalIP
	bootID := "boot-after-restart"
	if operation.Action != ActionVMRestart {
		bootID = ""
	}
	fencing := Fencing{LockID: operation.Fencing.LockID, Token: uint64(attempt)}
	target := TargetObservation{Name: operation.Target.Name, Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtState: "running", SSHState: "reachable", KubernetesState: "ready", NodeReady: &ready, CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, LibvirtUUID: &uuid, KubernetesNodeUID: &uid, InternalIP: &internalIP, NodeUnschedulable: &schedulable}
	if operation.Action == ActionVMRestart {
		target.BootID = &bootID
	}
	return ObservationRecorded{Type: PayloadObservation, Phase: "RECOVERY", ObservedAt: at.Format(time.RFC3339Nano), ObservedStateDigest: testDigest, ObservationComplete: true, Target: target, RecoveryFencing: &fencing}
}
func baselineMachine(name string, target bool) vm.Machine {
	index := int(name[len(name)-1] - '0')
	uuid := fmt.Sprintf("%08d-2222-4333-8444-555555555555", index)
	internalIP := fmt.Sprintf("192.168.200.%d", 100+index)
	health, vagrantState, libvirtState := "RUNNING_HEALTHY", "running", "running"
	if target {
		health, vagrantState, libvirtState = "STOPPED", "poweroff", "shut off"
	}
	return vm.Machine{Name: name, Index: index, Expected: true, Managed: true, Role: "worker", Health: health, Consistency: "consistent", VagrantState: vagrantState, LibvirtState: libvirtState, KubernetesState: "not-ready",
		Identity: vm.Identity{VagrantMachine: name, LibvirtUUID: uuid, DomainName: "fixture_" + name, KubernetesNode: name, KubernetesNodeUID: "uid-" + name},
		Power:    vm.Power{Desired: "running", Vagrant: vagrantState, Libvirt: libvirtState}, Network: vm.Network{InternalIP: internalIP, SSHHost: internalIP, SSHPort: 22, SSHState: "unavailable"},
		Kubernetes: vm.Kubernetes{Present: true, Unschedulable: false, State: "not-ready", UID: "uid-" + name, InternalIP: internalIP}, Resources: vm.Resources{CPU: 4, MemoryMiB: 4096}, Sources: map[string]string{"vagrant": "observed", "libvirt": "observed", "kubernetes": "observed"}}
}
func appendPayload(t *testing.T, store *Store, operation Operation, at time.Time, payload JournalPayload) {
	t.Helper()
	if _, _, err := store.Append(operation.OperationID, 1, at, payload); err != nil {
		t.Fatal(err)
	}
}
func headerPath(workspace, operationID string) string {
	return filepath.Join(workspace, ".upmctl", filepath.FromSlash(operationDirectory(operationID)), headerFilename)
}
func journalPath(workspace, operationID string, sequence int) string {
	return filepath.Join(workspace, ".upmctl", filepath.FromSlash(journalDirectory(operationID)), journalFilename(sequence))
}
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	value, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
func mustWrite(t *testing.T, path string, contents []byte) {
	t.Helper()
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}
func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode=%04o want=%04o", path, info.Mode().Perm(), want)
	}
}

func TestInvalidOperationIDIsRejectedWithoutPathAccess(t *testing.T) {
	store := NewStore(t.TempDir())
	for _, value := range []string{"", "../operation-" + strings.Repeat("a", 64), "operation-" + strings.Repeat("A", 64)} {
		if _, err := store.Read(value); err == nil {
			t.Errorf("Read(%q) error=nil", value)
		}
	}
	if _, _, err := store.Append("operation-"+strings.Repeat("a", 64), 1, time.Now(), ClaimRecorded{}); !errors.Is(err, ErrOperationNotFound) {
		t.Fatalf("Append missing error=%v", err)
	}
}

func TestTerminalPreventsFurtherAppend(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	operation := mustOperation(t)
	if _, err := store.Save(operation); err != nil {
		t.Fatal(err)
	}
	appendPayload(t, store, operation, testCreatedAt.Add(time.Second), OperationTerminal{Type: PayloadOperationTerminal, Status: "BLOCKED", SideEffectState: "NOT_STARTED", ReasonCode: "CLAIM_REJECTED", Message: "claim was rejected", CompletedAt: testCreatedAt.Add(time.Second).Format(time.RFC3339Nano), Evidence: []string{}})
	_, _, err := store.Append(operation.OperationID, 1, testCreatedAt.Add(2*time.Second), preObservation(operation))
	if !errors.Is(err, ErrOperationTerminal) {
		t.Fatalf("Append after terminal error=%v", err)
	}
}

func ExampleStore_Inspect() {
	fmt.Println("Operation state is reconstructed from immutable journal entries")
	// Output: Operation state is reconstructed from immutable journal entries
}
