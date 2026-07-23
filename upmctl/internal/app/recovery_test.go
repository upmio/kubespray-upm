package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/admission"
	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/envlock"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestResumeOperationObservesHealthyWorkerWithoutReplayingMutation(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	partial, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, degraded,
		runner.Result{Started: true, ExitCode: 1}, errors.New("vagrant exited 1"), "req-recovery-partial")
	beforeCalls := commandRunner.CallCount()
	healthy := healthyRunningList(pre, "k8s-3")
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, healthy))
	now := time.Date(2026, 7, 17, 8, 5, 0, 0, time.UTC)

	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		partial.Operation.Operation.OperationID, fixedClock(now))
	if appErr != nil {
		t.Fatalf("ResumeOperation() error = %#v", appErr)
	}
	if inspection.Status != "SUCCEEDED" || inspection.Terminal == nil || inspection.Terminal.ReasonCode != "VM_START_RECOVERY_SUCCEEDED" {
		t.Fatalf("ResumeOperation() = %#v", inspection)
	}
	if commandRunner.CallCount() != beforeCalls {
		t.Fatalf("resume mutation calls = %d, before %d", commandRunner.CallCount(), beforeCalls)
	}
	entries := inspection.Journal.Entries
	if len(entries) < 2 || entries[len(entries)-2].Attempt != 2 || entries[len(entries)-1].Attempt != 2 {
		t.Fatalf("recovery attempts = %#v", entries)
	}
	observation, ok := entries[len(entries)-2].Payload.(operation.ObservationRecorded)
	if !ok || observation.Phase != "RECOVERY" || !observation.ObservationComplete {
		t.Fatalf("first recovery event = %#v", entries[len(entries)-2])
	}
}

func TestApplyUnknownOutcomeResumesHealthyWithoutCommandReplay(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	healthy := healthyRunningList(pre, "k8s-3")
	interrupted, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, healthy,
		runner.Result{Started: true, ExitCode: -1}, errors.New("wait state unavailable"), "req-unknown-outcome")
	if interrupted.Operation.Status != "INTERRUPTED" || interrupted.Operation.Terminal == nil || interrupted.Operation.Terminal.ReasonCode != "VM_START_OUTCOME_UNKNOWN" {
		t.Fatalf("unknown-outcome Apply = %#v", interrupted.Operation)
	}
	for _, entry := range interrupted.Operation.Journal.Entries {
		if _, ok := entry.Payload.(operation.CommandCompleted); ok {
			t.Fatalf("unknown outcome persisted COMMAND_COMPLETED: %#v", entry)
		}
	}
	beforeCalls := commandRunner.CallCount()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, healthy))
	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		interrupted.Operation.Operation.OperationID, fixedClock(time.Date(2026, 7, 17, 8, 6, 0, 0, time.UTC)))
	if appErr != nil || inspection.Status != "SUCCEEDED" || inspection.Terminal == nil || inspection.Terminal.ReasonCode != "VM_START_RECOVERY_SUCCEEDED" {
		t.Fatalf("ResumeOperation(unknown outcome) = %#v, %#v", inspection, appErr)
	}
	if commandRunner.CallCount() != beforeCalls {
		t.Fatalf("unknown-outcome recovery replayed mutation: calls=%d before=%d", commandRunner.CallCount(), beforeCalls)
	}
}

func TestResumeOperationStoppedWorkerRemainsPartialWithoutReplayingVagrant(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	partial, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, degraded,
		runner.Result{Started: true, ExitCode: 1}, errors.New("vagrant exited 1"), "req-recovery-stopped")
	beforeCalls := commandRunner.CallCount()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, pre))

	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		partial.Operation.Operation.OperationID, fixedClock(time.Date(2026, 7, 17, 8, 5, 0, 0, time.UTC)))
	if appErr != nil || inspection.Status != "PARTIAL" || inspection.Terminal == nil || inspection.Terminal.ReasonCode != "RECOVERY_VM_STOPPED" {
		t.Fatalf("ResumeOperation() = %#v, %#v", inspection, appErr)
	}
	if commandRunner.CallCount() != beforeCalls {
		t.Fatalf("resume replayed mutation: calls=%d before=%d", commandRunner.CallCount(), beforeCalls)
	}
}

func TestResumeOperationPollsBoundedlyUntilHealthConverges(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	partial, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, degraded,
		runner.Result{Started: true, ExitCode: 1}, errors.New("vagrant exited 1"), "req-recovery-poll")
	healthy := healthyRunningList(pre, "k8s-3")
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, degraded, healthy))
	fakeClock := testkit.NewFakeClock(time.Date(2026, 7, 17, 8, 5, 0, 0, time.UTC))
	waiter := testkit.NewFakeWaiter(fakeClock, testkit.ExpectedWait(5*time.Second, nil))
	service.postconditionNow = fakeClock.Now
	service.postconditionWait = waiter.Wait
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = 5 * time.Second
	beforeCalls := commandRunner.CallCount()

	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		partial.Operation.Operation.OperationID, fixedClock(fakeClock.Peek()))
	if appErr != nil || inspection.Status != "SUCCEEDED" {
		t.Fatalf("ResumeOperation(poll) = %#v, %#v", inspection, appErr)
	}
	waiter.AssertDone(t)
	if commandRunner.CallCount() != beforeCalls {
		t.Fatalf("bounded recovery replayed mutation: calls=%d before=%d", commandRunner.CallCount(), beforeCalls)
	}
}

func TestResumeOperationIdentityDriftIsFailClosedAndDoesNotWrite(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	partial, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, degraded,
		runner.Result{Started: true, ExitCode: 1}, errors.New("vagrant exited 1"), "req-recovery-drift")
	drifted := healthyRunningList(pre, "k8s-3")
	driftedTarget, _ := machineByName(&drifted, "k8s-3")
	driftedTarget.Identity.KubernetesNodeUID = "node-uid-replaced"
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, drifted))
	beforeEntries := partial.Operation.Journal.EntryCount

	_, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		partial.Operation.Operation.OperationID, fixedClock(time.Date(2026, 7, 17, 8, 5, 0, 0, time.UTC)))
	if appErr == nil || appErr.Code != "UPMCTL_OPERATION_IDENTITY_DRIFT" {
		t.Fatalf("ResumeOperation(identity drift) error = %#v", appErr)
	}
	after, err := operation.NewStore(workspace).Inspect(partial.Operation.Operation.OperationID, time.Now().UTC())
	if err != nil || after.Journal.EntryCount != beforeEntries {
		t.Fatalf("journal after rejected recovery = %#v, %v", after.Journal, err)
	}
}

func TestResumeOperationRecoversOrphanedStepWithoutCommandCompletion(t *testing.T) {
	workspace, operationID, pre, commandRunner := orphanedStepFixture(t)
	healthy := healthyRunningList(pre, "k8s-3")
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, healthy))

	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace, operationID,
		fixedClock(time.Date(2026, 7, 17, 8, 6, 0, 0, time.UTC)))
	if appErr != nil || inspection.Status != "SUCCEEDED" || inspection.Terminal == nil || inspection.Terminal.ReasonCode != "VM_START_RECOVERY_SUCCEEDED" {
		t.Fatalf("ResumeOperation(orphaned step) = %#v, %#v", inspection, appErr)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("orphaned recovery replayed mutation: %d calls", commandRunner.CallCount())
	}
}

func TestResumeOperationContinuesAfterRecoveryObservationCrashBoundary(t *testing.T) {
	workspace, operationID, pre, commandRunner := orphanedStepFixture(t)
	healthy := healthyRunningList(pre, "k8s-3")
	store := operation.NewStore(workspace)
	intent, err := store.Read(operationID)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := envlock.Acquire(context.Background(), workspace, intent.EnvironmentBinding.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	healthyTarget, _ := findMachine(healthy, "k8s-3")
	digest, err := upmplan.ObservedDigest(healthy)
	if err != nil {
		t.Fatal(err)
	}
	observedAt := time.Date(2026, 7, 17, 8, 5, 0, 0, time.UTC)
	health := true
	observation := observationPayload("RECOVERY", healthyTarget, digest, true, &health, &health, observedAt)
	observation.RecoveryFencing = &operation.Fencing{LockID: lease.LockID, Token: lease.Token}
	if _, _, err := store.Append(operationID, 2, observedAt, observation); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	crashed, err := store.Inspect(operationID, observedAt.Add(time.Second))
	if err != nil || crashed.Status != "RUNNING" || !crashed.Recovery.ResumeAvailable {
		t.Fatalf("crash-boundary inspection = %#v, %v", crashed, err)
	}

	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, healthy))
	inspection, appErr := service.ResumeOperation(context.Background(), workspace, workspace, operationID,
		fixedClock(observedAt.Add(time.Minute)))
	if appErr != nil || inspection.Status != "SUCCEEDED" {
		t.Fatalf("ResumeOperation(after recovery crash) = %#v, %#v", inspection, appErr)
	}
	if got := inspection.Journal.Entries[len(inspection.Journal.Entries)-2].Attempt; got != 3 {
		t.Fatalf("continued recovery attempt = %d, want 3", got)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("continued recovery replayed mutation: %d calls", commandRunner.CallCount())
	}
}

func TestResumeOperationRejectsUnrelatedVMResourceDrift(t *testing.T) {
	workspace, operationID, pre, commandRunner := orphanedStepFixture(t)
	drifted := healthyRunningList(pre, "k8s-3")
	unrelated, _ := machineByName(&drifted, "k8s-2")
	unrelated.Resources.MemoryMiB++
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, drifted))

	_, appErr := service.ResumeOperation(context.Background(), workspace, workspace, operationID,
		fixedClock(time.Date(2026, 7, 17, 8, 6, 0, 0, time.UTC)))
	if appErr == nil || appErr.Code != "UPMCTL_OPERATION_BASIS_DRIFT" {
		t.Fatalf("ResumeOperation(unrelated drift) error = %#v", appErr)
	}
	inspection, err := operation.NewStore(workspace).Inspect(operationID, time.Now().UTC())
	if err != nil || inspection.Journal.EntryCount != 3 {
		t.Fatalf("rejected drift wrote journal = %#v, %v", inspection.Journal, err)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("drifted recovery replayed mutation: %d calls", commandRunner.CallCount())
	}
}

func TestResumeOperationRejectsFullBaselineDriftWithoutJournalOrMutation(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*vm.List)
		wantCode string
	}{
		{
			name: "sources", wantCode: "UPMCTL_OPERATION_OBSERVATION_FAILED",
			mutate: func(observed *vm.List) { observed.Sources.KubernetesAPI = "unreachable" },
		},
		{
			name: "VM membership", wantCode: "UPMCTL_OPERATION_BASIS_DRIFT",
			mutate: func(observed *vm.List) {
				for index, machine := range observed.Machines {
					if machine.Name == "k8s-2" {
						observed.Machines = append(observed.Machines[:index], observed.Machines[index+1:]...)
						return
					}
				}
			},
		},
		{
			name: "target disk", wantCode: "UPMCTL_OPERATION_IDENTITY_DRIFT",
			mutate: func(observed *vm.List) {
				target, _ := machineByName(observed, "k8s-3")
				target.Resources.ObservedDisks = append(target.Resources.ObservedDisks, vm.Disk{Type: "file", Device: "disk", Target: "vdc", Source: "/unexpected/disk"})
			},
		},
		{
			name: "target cordon", wantCode: "UPMCTL_OPERATION_IDENTITY_DRIFT",
			mutate: func(observed *vm.List) {
				target, _ := machineByName(observed, "k8s-3")
				target.Kubernetes.Unschedulable = !target.Kubernetes.Unschedulable
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace, operationID, pre, commandRunner := orphanedStepFixture(t)
			observed := healthyRunningList(pre, "k8s-3")
			test.mutate(&observed)
			service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, observed))
			before, err := operation.NewStore(workspace).Inspect(operationID, time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			_, appErr := service.ResumeOperation(context.Background(), workspace, workspace, operationID,
				fixedClock(time.Date(2026, 7, 17, 8, 6, 0, 0, time.UTC)))
			if appErr == nil || appErr.Code != test.wantCode {
				t.Fatalf("ResumeOperation(%s drift) error = %#v, want %s", test.name, appErr, test.wantCode)
			}
			after, err := operation.NewStore(workspace).Inspect(operationID, time.Now().UTC())
			if err != nil || after.Journal.EntryCount != before.Journal.EntryCount || after.Journal.HeadDigest == nil || before.Journal.HeadDigest == nil || *after.Journal.HeadDigest != *before.Journal.HeadDigest {
				t.Fatalf("rejected %s drift changed journal: before=%#v after=%#v err=%v", test.name, before.Journal, after.Journal, err)
			}
			if commandRunner.CallCount() != 0 {
				t.Fatalf("rejected %s drift invoked mutation: %d calls", test.name, commandRunner.CallCount())
			}
		})
	}
}

func TestCancelOperationCancelsOrphanIntentBeforeAnyStep(t *testing.T) {
	for _, publishClaim := range []bool{false, true} {
		name := "orphan-intent"
		if publishClaim {
			name = "claimed-before-step"
		}
		t.Run(name, func(t *testing.T) {
			workspace, candidate, approved, pre := eligibleApplyFixture(t, "k8s-3")
			service := applyTestService(testkit.NewScriptedRunner(), filepath.Join(workspace, "bin", "vagrant"),
				func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) { return pre, nil })
			createdAt := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
			claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
				Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host",
				Source: "application-service", AuthMethod: "internal-admission",
			}, admission.AdmissionBasis{
				PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
				EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
				CheckedAt: createdAt.Format(time.RFC3339Nano),
			}, &admission.LockFencing{LockID: "lock-" + strings.Repeat("a", 64), Token: 1}, createdAt)
			if err != nil {
				t.Fatal(err)
			}
			canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatal(err)
			}
			deployment, appErr := service.DiscoverContext(workspace, canonicalWorkspace)
			if appErr != nil {
				t.Fatal(appErr)
			}
			target, _ := findMachine(pre, "k8s-3")
			intent, err := service.buildOperationIntent(deployment, candidate, approved, claim, pre, target,
				ApplyRequest{RequestID: "req-cancel-orphan", CLIVersion: "0.1.0-test"},
				&envlock.Lease{LockID: claim.LockFencing.LockID, Token: claim.LockFencing.Token}, createdAt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := operation.NewStore(workspace).Save(intent); err != nil {
				t.Fatal(err)
			}
			if publishClaim {
				if _, err := admission.NewStore(workspace).Save(admission.ClaimArtifact(claim)); err != nil {
					t.Fatal(err)
				}
				if _, _, err := operation.NewStore(workspace).Append(intent.OperationID, 1, createdAt.Add(time.Second), operation.ClaimRecorded{
					Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt,
				}); err != nil {
					t.Fatal(err)
				}
			}

			inspection, cancelErr := service.CancelOperation(context.Background(), workspace, workspace, intent.OperationID, fixedClock(createdAt.Add(time.Minute)))
			if cancelErr != nil || inspection.Status != "CANCELLED" || inspection.SideEffectState != "NOT_STARTED" || inspection.Terminal == nil {
				t.Fatalf("CancelOperation() = %#v, %#v", inspection, cancelErr)
			}
			repeated, cancelErr := service.CancelOperation(context.Background(), workspace, workspace, intent.OperationID, fixedClock(createdAt.Add(2*time.Minute)))
			if cancelErr != nil || repeated.Status != "CANCELLED" || repeated.Journal.EntryCount != inspection.Journal.EntryCount {
				t.Fatalf("repeated CancelOperation() = %#v, %#v", repeated, cancelErr)
			}
			queried, queryErr := service.GetOperation(workspace, workspace, intent.OperationID, createdAt.Add(3*time.Minute))
			if queryErr != nil || queried.Status != "CANCELLED" || queried.Journal.EntryCount != inspection.Journal.EntryCount {
				t.Fatalf("GetOperation(orphan CANCELLED) = %#v, %#v", queried, queryErr)
			}
			result, applyErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
				ApplyRequest{RequestID: "req-reuse-cancelled", CLIVersion: "0.1.0-test"}, fixedClock(createdAt.Add(4*time.Minute)))
			if applyErr != nil || result.Disposition != applyReusedTerminal || result.Operation.Status != "CANCELLED" || result.Operation.Journal.EntryCount != inspection.Journal.EntryCount {
				t.Fatalf("ApplyPlan(orphan CANCELLED) = %#v, %#v", result, applyErr)
			}
		})
	}
}

func TestCancelOperationAfterStepStartIsRejectedWithoutJournalOrMutation(t *testing.T) {
	workspace, operationID, pre, commandRunner := orphanedStepFixture(t)
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"),
		func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) { return pre, nil })
	before, err := operation.NewStore(workspace).Inspect(operationID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	_, appErr := service.CancelOperation(context.Background(), workspace, workspace, operationID,
		fixedClock(time.Date(2026, 7, 17, 8, 10, 0, 0, time.UTC)))
	if appErr == nil || appErr.Code != "UPMCTL_OPERATION_NOT_AVAILABLE" {
		t.Fatalf("CancelOperation(after STEP_RUNNING) error = %#v", appErr)
	}
	after, err := operation.NewStore(workspace).Inspect(operationID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if after.Journal.EntryCount != before.Journal.EntryCount || after.Journal.HeadDigest == nil || before.Journal.HeadDigest == nil || *after.Journal.HeadDigest != *before.Journal.HeadDigest {
		t.Fatalf("rejected cancel changed journal: before=%#v after=%#v", before.Journal, after.Journal)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("rejected cancel invoked mutation runner %d time(s)", commandRunner.CallCount())
	}
}

func orphanedStepFixture(t *testing.T) (string, string, vm.List, *testkit.ScriptedRunner) {
	t.Helper()
	workspace, candidate, approved, pre := eligibleApplyFixture(t, "k8s-3")
	commandRunner := testkit.NewScriptedRunner()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), nil)
	lease, err := envlock.Acquire(context.Background(), workspace, candidate.EnvironmentID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	createdAt := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
		Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host",
		Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: createdAt.Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: lease.LockID, Token: lease.Token}, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	deployment, appErr := service.DiscoverContext(workspace, lease.Workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	target, _ := findMachine(pre, candidate.Target.Name)
	intent, err := service.buildOperationIntent(deployment, candidate, approved, claim, pre, target,
		ApplyRequest{RequestID: "req-orphaned-step", CLIVersion: "0.1.0-test"}, lease, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	store := operation.NewStore(workspace)
	if _, err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	if _, err := admission.NewStore(workspace).Save(admission.ClaimArtifact(claim)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Append(intent.OperationID, 1, createdAt, operation.ClaimRecorded{Type: operation.PayloadClaimRecorded, ClaimID: claim.ClaimID, ClaimDigest: claim.ClaimDigest, ClaimedAt: claim.ClaimedAt}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Append(intent.OperationID, 1, createdAt.Add(time.Second), observationPayload("PRE_EXECUTION", target, candidate.Basis.ObservedStateDigest, true, nil, nil, createdAt.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Append(intent.OperationID, 1, createdAt.Add(2*time.Second), operation.StepRunning{Type: operation.PayloadStepRunning, StepID: vmStartStepID, StepCode: operation.StepCodeVMStartNoProvision, StartedAt: createdAt.Add(2 * time.Second).Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	return workspace, intent.OperationID, pre, commandRunner
}
