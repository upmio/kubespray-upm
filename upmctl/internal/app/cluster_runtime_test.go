package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	upmconfig "github.com/upmio/kubespray-upm/upmctl/internal/config"
	upmcontext "github.com/upmio/kubespray-upm/upmctl/internal/context"
	"github.com/upmio/kubespray-upm/upmctl/internal/executor/vmstart"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestClusterStopExecutesFixedOrderAndIsIdempotent(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, lifecycleKubectlExecutable(t))
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-stop-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterNodeHealth = func(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence {
		return postconditionEvidence{}
	}
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	service.observe = sequenceObserver(t, pre, pre, pre, clusterStoppedList(pre, "k8s-3"), clusterStoppedList(pre, "k8s-3"), clusterStoppedList(pre, "k8s-3", "k8s-2"), clusterStoppedList(pre, "k8s-3", "k8s-2"), clusterStoppedList(pre, "k8s-1", "k8s-2", "k8s-3"))

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-stop", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.SideEffectState != "STARTED" || len(result.Operation.Operation.Workflow) != 3 {
		t.Fatalf("cluster stop result = %#v", result.Operation)
	}
	commandRunner.AssertDone(t)
	if got := len(result.Operation.Journal.Entries); got != 15 {
		t.Fatalf("journal entry count = %d, want claim + pre + 3*(running,command,post,complete) + terminal = 15", got)
	}
	if result.Operation.Journal.Entries[1].Payload.(operation.ObservationRecorded).Phase != "PRE_EXECUTION" {
		t.Fatalf("journal pre observation = %#v", result.Operation.Journal.Entries[1].Payload)
	}
	repeated, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-stop-repeat", CLIVersion: "test"}, fixedClock(now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("repeated ApplyPlan() error = %#v", appErr)
	}
	if repeated.Disposition != "REUSED_TERMINAL" || repeated.Operation.Status != "SUCCEEDED" || commandRunner.CallCount() != 3 {
		t.Fatalf("repeated cluster stop = %#v, calls=%d", repeated, commandRunner.CallCount())
	}
}

func TestClusterStopResumeUsesDurableReceiptWithoutReplayingTheCompletedStep(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, lifecycleKubectlExecutable(t))
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-stop-resume-approval")
	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	stopped3 := clusterStoppedList(pre, "k8s-3")
	stopped32 := clusterStoppedList(pre, "k8s-3", "k8s-2")
	stopped321 := clusterStoppedList(pre, "k8s-3", "k8s-2", "k8s-1")
	// The second halt has a durable successful receipt, but the first Apply
	// observation still shows k8s-2 running. Resume must prove that receipt
	// against stopped32 and issue only the remaining k8s-1 halt.
	service.observe = sequenceObserver(t, pre, pre, pre, stopped3, stopped3, stopped3, stopped32, stopped32, stopped321)
	first, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-stop-resume", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("initial ApplyPlan() error = %#v", appErr)
	}
	if first.Operation.Status != "PARTIAL" || first.Operation.Terminal == nil || first.Operation.Terminal.ReasonCode != "CLUSTER_COMMAND_FAILED" {
		t.Fatalf("initial partial cluster operation = %#v", first.Operation)
	}
	if commandRunner.CallCount() != 2 {
		t.Fatalf("initial command count = %d, want 2", commandRunner.CallCount())
	}
	resumed, appErr := service.ResumeOperation(context.Background(), workspace, workspace, first.Operation.Operation.OperationID, fixedClock(now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ResumeOperation() error = %#v", appErr)
	}
	if resumed.Status != "SUCCEEDED" || resumed.Recovery.ResumeRequired || resumed.Recovery.ResumeAvailable {
		t.Fatalf("resumed cluster operation = %#v", resumed)
	}
	if commandRunner.CallCount() != 3 {
		t.Fatalf("resume replayed a completed cluster step: command count=%d, want 3", commandRunner.CallCount())
	}
	stepRuns := map[string]int{}
	recoverySeen := false
	for _, entry := range resumed.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.ObservationRecorded:
			if payload.Phase == "RECOVERY" {
				recoverySeen = true
				if entry.Attempt != 2 || payload.RecoveryFencing == nil {
					t.Fatalf("recovery event binding = %#v", entry)
				}
			}
		case operation.StepRunning:
			stepRuns[payload.StepID]++
		}
	}
	if !recoverySeen || stepRuns["cluster-01-halt"] != 1 || stepRuns["cluster-02-halt"] != 1 || stepRuns["cluster-03-halt"] != 1 {
		t.Fatalf("cluster resume journal did not preserve exactly-once steps: recovery=%v runs=%#v", recoverySeen, stepRuns)
	}
}

func TestClusterStopResumeIdentityDriftFailsClosedBeforeRecoveryJournal(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, lifecycleKubectlExecutable(t))
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-stop-resume-identity-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	stopped3 := clusterStoppedList(pre, "k8s-3")
	stopped32 := clusterStoppedList(pre, "k8s-3", "k8s-2")
	drifted := cloneVMList(stopped32)
	driftedTarget, found := machineByName(&drifted, "k8s-2")
	if !found {
		t.Fatal("fixture is missing k8s-2")
	}
	driftedTarget.Identity.LibvirtUUID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	service.observe = sequenceObserver(t, pre, pre, pre, stopped3, stopped3, stopped3, drifted)

	partial, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-stop-resume-identity", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("initial ApplyPlan() error = %#v", appErr)
	}
	if partial.Operation.Status != "PARTIAL" || partial.Operation.Terminal == nil {
		t.Fatalf("initial partial cluster operation = %#v", partial.Operation)
	}
	before := partial.Operation.Journal
	_, appErr = service.ResumeOperation(context.Background(), workspace, workspace,
		partial.Operation.Operation.OperationID, fixedClock(now.Add(3*time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_CLUSTER_IDENTITY_DRIFT" {
		t.Fatalf("ResumeOperation(identity drift) error = %#v", appErr)
	}
	after, err := operation.NewStore(workspace).Inspect(partial.Operation.Operation.OperationID, now.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if after.Journal.EntryCount != before.EntryCount || after.Journal.HeadDigest == nil || before.HeadDigest == nil || *after.Journal.HeadDigest != *before.HeadDigest {
		t.Fatalf("identity-drift recovery wrote journal: before=%#v after=%#v", before, after.Journal)
	}
	if commandRunner.CallCount() != 2 {
		t.Fatalf("identity-drift recovery replayed or advanced cluster workflow: calls=%d", commandRunner.CallCount())
	}
}

func TestClusterStopResumeUnknownReceiptRemainsInterruptedWithoutReplay(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, lifecycleKubectlExecutable(t))
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-stop-resume-unknown-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: -1}, errors.New("command boundary unknown"))),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	stopped3 := clusterStoppedList(pre, "k8s-3")
	stopped32 := clusterStoppedList(pre, "k8s-3", "k8s-2")
	service.observe = sequenceObserver(t, pre, pre, pre, stopped3, stopped3, stopped32, stopped32, stopped32, stopped32)

	interrupted, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-stop-resume-unknown", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("initial ApplyPlan() error = %#v", appErr)
	}
	if interrupted.Operation.Status != "INTERRUPTED" || interrupted.Operation.Terminal == nil || interrupted.Operation.Terminal.ReasonCode != "CLUSTER_COMMAND_OUTCOME_UNKNOWN" {
		t.Fatalf("unknown-outcome cluster operation = %#v", interrupted.Operation)
	}
	beforeCalls := commandRunner.CallCount()
	resumed, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		interrupted.Operation.Operation.OperationID, fixedClock(now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ResumeOperation(unknown receipt) error = %#v", appErr)
	}
	if resumed.Status != "INTERRUPTED" || resumed.Terminal == nil || resumed.Terminal.ReasonCode != "CLUSTER_COMMAND_OUTCOME_UNKNOWN" {
		t.Fatalf("unknown receipt recovery = %#v", resumed)
	}
	if commandRunner.CallCount() != beforeCalls {
		t.Fatalf("unknown receipt recovery replayed cluster mutation: before=%d after=%d", beforeCalls, commandRunner.CallCount())
	}
	if got := resumed.Journal.Entries[len(resumed.Journal.Entries)-2].Payload.(operation.ObservationRecorded).Phase; got != "RECOVERY" {
		t.Fatalf("unknown receipt recovery did not persist RECOVERY observation: %s", got)
	}
	commandRunner.AssertDone(t)
}

func TestClusterStopResumeConcurrentCallsAreFenced(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, lifecycleKubectlExecutable(t))
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-stop-resume-concurrent-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	stopped3 := clusterStoppedList(pre, "k8s-3")
	stopped32 := clusterStoppedList(pre, "k8s-3", "k8s-2")
	stopped321 := clusterStoppedList(pre, "k8s-3", "k8s-2", "k8s-1")
	service.observe = sequenceObserver(t, pre, pre, pre, stopped3, stopped3, stopped3, stopped32, stopped32, stopped321)
	partial, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-stop-resume-concurrent-initial", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil || partial.Operation.Status != "PARTIAL" {
		t.Fatalf("initial partial cluster operation = %#v, %#v", partial.Operation, appErr)
	}

	operationID := partial.Operation.Operation.OperationID
	start := make(chan struct{})
	type resumeResult struct {
		inspection operation.Inspection
		err        *Error
	}
	results := make(chan resumeResult, 2)
	var group sync.WaitGroup
	for index := 0; index < 2; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			inspection, resumeErr := service.ResumeOperation(context.Background(), workspace, workspace, operationID, fixedClock(now.Add(3*time.Minute)))
			results <- resumeResult{inspection: inspection, err: resumeErr}
		}()
	}
	close(start)
	group.Wait()
	close(results)

	succeeded, rejected := 0, 0
	for result := range results {
		if result.err == nil && result.inspection.Status == "SUCCEEDED" {
			succeeded++
			continue
		}
		if result.err != nil && result.err.Code == "UPMCTL_OPERATION_NOT_AVAILABLE" {
			rejected++
			continue
		}
		t.Fatalf("unexpected concurrent resume result = %#v, %#v", result.inspection, result.err)
	}
	if succeeded != 1 || rejected != 1 {
		t.Fatalf("concurrent resume outcomes = succeeded:%d rejected:%d, want one each", succeeded, rejected)
	}
	if commandRunner.CallCount() != 3 {
		t.Fatalf("concurrent resume replayed remaining cluster step: calls=%d", commandRunner.CallCount())
	}
	final, err := operation.NewStore(workspace).Inspect(operationID, now.Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	stepRuns := 0
	recoveryObservations := 0
	for _, entry := range final.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			if payload.StepID == "cluster-03-halt" {
				stepRuns++
			}
		case operation.ObservationRecorded:
			if payload.Phase == "RECOVERY" {
				recoveryObservations++
			}
		}
	}
	if stepRuns != 1 || recoveryObservations != 1 {
		t.Fatalf("concurrent resume journal duplicated work: stepRuns=%d recoveryObservations=%d", stepRuns, recoveryObservations)
	}
	commandRunner.AssertDone(t)
}

func TestClusterStartExecutesControlPlaneFirstAndRequiresHealthEvidence(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	fixture := stoppedClusterPlanFixture(kubeconfig, kubectl)
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	if candidate.Disposition != upmplan.DispositionActionRequired {
		t.Fatalf("start plan = %#v", candidate)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-start-approval")
	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	healthCalls := 0
	service.clusterNodeHealth = func(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence {
		healthCalls++
		healthy := healthCalls >= 3
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: healthy}
	}
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	current := now
	service.postconditionNow = func() time.Time { return current }
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = time.Second
	service.postconditionWait = func(context.Context, time.Duration) error {
		current = current.Add(time.Second)
		return nil
	}
	started1 := clusterRunningList(pre, "k8s-1")
	started1Converging := cloneVMList(started1)
	for index := range started1Converging.Machines {
		if started1Converging.Machines[index].Name != "k8s-1" {
			continue
		}
		started1Converging.Machines[index].Health = "RUNNING_DEGRADED"
		started1Converging.Machines[index].Kubernetes.Present = false
		started1Converging.Machines[index].Kubernetes.Ready = false
		started1Converging.Machines[index].Kubernetes.State = "missing"
	}
	started12 := clusterRunningList(pre, "k8s-1", "k8s-2")
	started123 := clusterRunningList(pre, "k8s-1", "k8s-2", "k8s-3")
	service.observe = sequenceObserver(t, pre, pre, pre, started1Converging, started1, started1, started1, started12, started12, started123, started123)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-start", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "cluster-03-start" {
		t.Fatalf("cluster start result = %#v", result.Operation)
	}
	if healthCalls != 5 {
		t.Fatalf("cluster node health calls = %d, want two k8s-1 convergence retries plus one check per remaining start step", healthCalls)
	}
	commandRunner.AssertDone(t)
}

func TestClusterStartDoesNotStartNextNodeBeforeCurrentNodeHealthIsProven(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	planner := New(stoppedClusterPlanFixture(kubeconfig, kubectl))
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-start-node-health-gate-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterNodeHealth = func(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence {
		healthy := false
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: false, Codes: []string{"CLUSTER_HEALTH_CNI_POD_NOT_READY"}}
	}
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: false}
	}
	service.postconditionTimeout = 0
	started1 := clusterRunningList(pre, "k8s-1")
	service.observe = sequenceObserver(t, pre, pre, pre, started1, started1, started1)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-start-node-health-gate", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if commandRunner.CallCount() != 1 {
		t.Fatalf("cluster start crossed the unhealthy k8s-1 boundary: Vagrant command count=%d, want 1", commandRunner.CallCount())
	}
	if result.Operation.LastCompletedStep != "" || result.Operation.Terminal == nil {
		t.Fatalf("unhealthy first-node boundary = %#v, want no completed start step", result.Operation)
	}
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.Terminal.ReasonCode != "CLUSTER_POSTCONDITION_NOT_PROVEN" {
		t.Fatalf("successful first-node command with unproven health = %#v, want PARTIAL/MAY_HAVE_STARTED/CLUSTER_POSTCONDITION_NOT_PROVEN", result.Operation)
	}
	for _, entry := range result.Operation.Journal.Entries {
		if payload, ok := entry.Payload.(operation.StepRunning); ok && payload.StepID == "cluster-02-start" {
			t.Fatalf("k8s-2 started before k8s-1 CNI/critical DaemonSets were healthy: %#v", result.Operation.Journal.Entries)
		}
	}
}

func TestClusterStartResumeDoesNotBypassIntermediateNodeHealthGate(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	planner := New(stoppedClusterPlanFixture(kubeconfig, kubectl))
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-start-resume-node-health-gate-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	k8s2Recovered := false
	service.clusterNodeHealth = func(_ context.Context, _ upmcontext.Deployment, _ upmconfig.Config, node string) postconditionEvidence {
		healthy := node != "k8s-2" || k8s2Recovered
		codes := []string{}
		if !healthy {
			codes = append(codes, "CLUSTER_HEALTH_CNI_POD_NOT_READY")
		}
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: healthy, Codes: codes}
	}
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: k8s2Recovered}
	}
	service.postconditionTimeout = 0
	started1 := clusterRunningList(pre, "k8s-1")
	started12 := clusterRunningList(pre, "k8s-1", "k8s-2")
	started12Converging := cloneVMList(started12)
	for index := range started12Converging.Machines {
		if started12Converging.Machines[index].Name != "k8s-2" {
			continue
		}
		started12Converging.Machines[index].Health = "RUNNING_DEGRADED"
		started12Converging.Machines[index].Kubernetes.Present = false
		started12Converging.Machines[index].Kubernetes.Ready = false
		started12Converging.Machines[index].Kubernetes.State = "missing"
	}
	started123 := clusterRunningList(pre, "k8s-1", "k8s-2", "k8s-3")
	service.observe = sequenceObserver(t,
		pre, pre, pre,
		started1, started1, started12Converging,
		started12,
		started12, started12, started123,
	)

	first, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-start-resume-node-health-gate", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if first.Operation.Status != "PARTIAL" || first.Operation.LastCompletedStep != "cluster-01-start" || !first.Operation.Recovery.ResumeAvailable {
		t.Fatalf("intermediate node boundary = %#v", first.Operation)
	}
	if commandRunner.CallCount() != 2 {
		t.Fatalf("initial operation Vagrant command count=%d, want k8s-1 and k8s-2 only", commandRunner.CallCount())
	}

	stillBlocked, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		first.Operation.Operation.OperationID, fixedClock(now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("blocked ResumeOperation() error = %#v", appErr)
	}
	if stillBlocked.Status != "PARTIAL" || stillBlocked.LastCompletedStep != "cluster-01-start" || !stillBlocked.Recovery.ResumeAvailable {
		t.Fatalf("resume bypassed unhealthy k8s-2 boundary = %#v", stillBlocked)
	}
	if commandRunner.CallCount() != 2 {
		t.Fatalf("resume started k8s-3 while k8s-2 was unhealthy: Vagrant command count=%d, want 2", commandRunner.CallCount())
	}

	k8s2Recovered = true
	resumed, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		first.Operation.Operation.OperationID, fixedClock(now.Add(4*time.Minute)))
	if appErr != nil {
		t.Fatalf("recovered ResumeOperation() error = %#v", appErr)
	}
	if resumed.Status != "SUCCEEDED" || resumed.LastCompletedStep != "cluster-03-start" || resumed.Terminal == nil || resumed.Terminal.ReasonCode != "CLUSTER_WORKFLOW_SUCCEEDED" {
		t.Fatalf("recovered cluster operation = %#v", resumed)
	}
	if commandRunner.CallCount() != 3 {
		t.Fatalf("recovery replayed k8s-2 or omitted k8s-3: Vagrant command count=%d, want 3", commandRunner.CallCount())
	}
	commandRunner.AssertDone(t)
}

func TestClusterStartResumeProvesRecoveredHealthWithoutReplayingVagrantReceipts(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	planner := New(stoppedClusterPlanFixture(kubeconfig, kubectl))
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-start-resume-health-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	externallyRecovered := false
	service.clusterNodeHealth = func(_ context.Context, _ upmcontext.Deployment, _ upmconfig.Config, node string) postconditionEvidence {
		healthy := node != "k8s-3" || externallyRecovered
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: healthy}
	}
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: externallyRecovered}
	}
	// Make the first health gate deterministic: all three Vagrant commands
	// succeed and all VMs are running, but the final Kubernetes health proof
	// expires immediately. Resume must consume only the durable receipts and a
	// fresh read-only observation after the external recovery.
	service.postconditionTimeout = 0
	started1 := clusterRunningList(pre, "k8s-1")
	started12 := clusterRunningList(pre, "k8s-1", "k8s-2")
	started123 := clusterRunningList(pre, "k8s-1", "k8s-2", "k8s-3")
	service.observe = sequenceObserver(t, pre, pre, pre, started1, started1, started12, started12, started123, started123)

	first, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-cluster-start-resume-health", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("initial ApplyPlan() error = %#v", appErr)
	}
	if first.Operation.Status != "PARTIAL" || first.Operation.Terminal == nil || first.Operation.Terminal.ReasonCode != "CLUSTER_POSTCONDITION_NOT_PROVEN" {
		t.Fatalf("initial health-timeout cluster operation = %#v", first.Operation)
	}
	if first.Operation.LastCompletedStep != "cluster-02-start" || !first.Operation.Recovery.ResumeAvailable {
		t.Fatalf("initial recovery boundary = %#v", first.Operation)
	}
	if commandRunner.CallCount() != 3 {
		t.Fatalf("initial Vagrant command count = %d, want 3", commandRunner.CallCount())
	}

	externallyRecovered = true
	resumed, appErr := service.ResumeOperation(context.Background(), workspace, workspace,
		first.Operation.Operation.OperationID, fixedClock(now.Add(3*time.Minute)))
	if appErr != nil {
		t.Fatalf("ResumeOperation() error = %#v", appErr)
	}
	if resumed.Status != "SUCCEEDED" || resumed.Terminal == nil || resumed.Terminal.ReasonCode != "CLUSTER_WORKFLOW_RECOVERED" {
		t.Fatalf("resumed cluster operation = %#v", resumed)
	}
	if resumed.LastCompletedStep != "cluster-03-start" || resumed.Recovery.ResumeRequired || resumed.Recovery.ResumeAvailable {
		t.Fatalf("resumed recovery boundary = %#v", resumed)
	}
	if commandRunner.CallCount() != 3 {
		t.Fatalf("resume replayed a successful Vagrant receipt: command count=%d, want 3", commandRunner.CallCount())
	}

	stepRuns := map[string]int{}
	receipts := map[string]int{}
	recoveryObservations := 0
	for _, entry := range resumed.Journal.Entries {
		switch payload := entry.Payload.(type) {
		case operation.StepRunning:
			stepRuns[payload.StepID]++
		case operation.CommandCompleted:
			receipts[payload.StepID]++
		case operation.ObservationRecorded:
			if payload.Phase == "RECOVERY" {
				recoveryObservations++
			}
		}
	}
	for _, stepID := range []string{"cluster-01-start", "cluster-02-start", "cluster-03-start"} {
		if stepRuns[stepID] != 1 || receipts[stepID] != 1 {
			t.Fatalf("resume did not preserve exactly-once Vagrant evidence for %s: runs=%d receipts=%d", stepID, stepRuns[stepID], receipts[stepID])
		}
	}
	if recoveryObservations != 1 {
		t.Fatalf("recovery observation count = %d, want 1", recoveryObservations)
	}
	commandRunner.AssertDone(t)
}

func TestClusterStartRetriesTransientFullClusterVerification(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	fixture := stoppedClusterPlanFixture(kubeconfig, kubectl)
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-start-full-verify-retry-approval")

	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterNodeHealth = healthyClusterNodeHealth
	fullVerifyCalls := 0
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		fullVerifyCalls++
		if fullVerifyCalls == 1 {
			return clusterVerifyEvidence{Complete: false, Codes: []string{"UPMCTL_TEST_CNI_CONVERGING"}}
		}
		return clusterVerifyEvidence{Complete: true}
	}
	current := now
	service.postconditionNow = func() time.Time { return current }
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = time.Second
	service.postconditionWait = func(context.Context, time.Duration) error {
		current = current.Add(time.Second)
		return nil
	}
	started1 := clusterRunningList(pre, "k8s-1")
	started12 := clusterRunningList(pre, "k8s-1", "k8s-2")
	started123 := clusterRunningList(pre, "k8s-1", "k8s-2", "k8s-3")
	service.observe = sequenceObserver(t, pre, pre, pre, started1, started1, started12, started12, started123, started123)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-start-full-verify-retry", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "cluster-03-start" {
		t.Fatalf("cluster start result = %#v", result.Operation)
	}
	if fullVerifyCalls != 2 {
		t.Fatalf("full cluster verify calls = %d, want 2", fullVerifyCalls)
	}
	commandRunner.AssertDone(t)
}

func TestClusterStartPreflightAcceptsUniformStoppedBaseline(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)

	planner := New(stoppedClusterPlanFixture(kubeconfig, kubectl))
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStart, now)
	if appErr != nil {
		t.Fatalf("PlanClusterLifecycle() error = %#v", appErr)
	}
	if candidate.Disposition != upmplan.DispositionActionRequired {
		t.Fatalf("cluster start Plan = %#v", candidate)
	}

	preflight, appErr := New(stoppedClusterPlanFixture(kubeconfig, kubectl)).PreflightPlan(context.Background(), workspace, workspace, candidate.PlanID, fixedClock(now.Add(time.Minute)))
	if appErr != nil {
		t.Fatalf("PreflightPlan() error = %#v", appErr)
	}
	if preflight.PreflightStatus != "PASSED" || preflight.ApplyDecision != "BLOCKED" || preflight.ExecutionAvailable {
		t.Fatalf("stopped cluster start preflight = %#v", preflight)
	}
	if preflight.Cluster == nil || preflight.Cluster.PowerState != "STOPPED" || !preflight.Cluster.PowerStateSafe {
		t.Fatalf("stopped cluster start cluster preflight = %#v", preflight.Cluster)
	}
	if containsString(preflight.Blockers, "UPMCTL_OBSERVED_STATE_UNSAFE") {
		t.Fatalf("stopped cluster start retained observed-state blocker: %#v", preflight.Blockers)
	}
}

func TestClusterRestartCompletesStopBeforeStartAndProvesBootIDChanges(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectl := lifecycleKubectlExecutable(t)
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectl)
	planner := New(fixture)
	now := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	pre, appErr := planner.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	candidate, appErr := planner.PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterRestart, now)
	if appErr != nil {
		t.Fatal(appErr)
	}
	grantTestApproval(t, workspace, candidate, "req-cluster-restart-approval")
	vagrant := lifecycleVagrantExecutable(t)
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "halt", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-1"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-2"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(clusterVagrantCommand(vagrant, canonicalWorkspace, "up", "k8s-3"), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	service := New(commandRunner)
	service.vagrantExecutable = vagrant
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.clusterNodeHealth = healthyClusterNodeHealth
	service.clusterVerify = func(context.Context, clusterRuntime, operation.Operation) clusterVerifyEvidence {
		return clusterVerifyEvidence{Complete: true}
	}
	stop3 := clusterStoppedList(pre, "k8s-3")
	stop32 := clusterStoppedList(pre, "k8s-3", "k8s-2")
	stop321 := clusterStoppedList(pre, "k8s-3", "k8s-2", "k8s-1")
	start1 := clusterRunningListWithBoot(pre, stop321, []string{"k8s-1"}, "restarted")
	start12 := clusterRunningListWithBoot(pre, stop321, []string{"k8s-1", "k8s-2"}, "restarted")
	start123 := clusterRunningListWithBoot(pre, stop321, []string{"k8s-1", "k8s-2", "k8s-3"}, "restarted")
	service.observe = sequenceObserver(t, pre, pre, pre, stop3, stop3, stop32, stop32, stop321, stop321, start1, start1, start12, start12, start123)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-restart", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "cluster-06-start" {
		t.Fatalf("cluster restart result = %#v", result.Operation)
	}
	commandRunner.AssertDone(t)
}

func healthyClusterNodeHealth(context.Context, upmcontext.Deployment, upmconfig.Config, string) postconditionEvidence {
	healthy := true
	return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
}

func stoppedClusterPlanFixture(kubeconfig, kubectl string) *planFixtureRunner {
	fixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectl)
	fixture.results["vagrant [status --machine-readable]"] = runner.Result{Stdout: "1,k8s-1,state,poweroff\n2,k8s-2,state,poweroff\n3,k8s-3,state,poweroff\n"}
	for _, uuid := range []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"} {
		fixture.results["virsh [--connect qemu:///system domstate "+uuid+"]"] = runner.Result{Stdout: "shut off\n"}
	}
	for _, node := range []string{"k8s-1", "k8s-2", "k8s-3"} {
		fixture.results["vagrant [ssh "+node+" -c true]"] = runner.Result{Started: true, ExitCode: 255}
	}
	for key := range fixture.results {
		if strings.Contains(key, "get nodes -o json") {
			fixture.results[key] = runner.Result{Started: true, ExitCode: 1, Stderr: "api unavailable"}
		}
	}
	return fixture
}

func clusterRunningList(pre vm.List, names ...string) vm.List {
	return clusterRunningListWithBoot(pre, pre, names, "")
}

func clusterRunningListWithBoot(base, value vm.List, names []string, suffix string) vm.List {
	result := cloneVMList(value)
	running := make(map[string]struct{}, len(names))
	for _, name := range names {
		running[name] = struct{}{}
	}
	for index := range result.Machines {
		machine := &result.Machines[index]
		if _, ok := running[machine.Name]; !ok {
			continue
		}
		machine.Health, machine.Consistency = "RUNNING_HEALTHY", "consistent"
		machine.VagrantState, machine.LibvirtState, machine.KubernetesState = "running", "running", "ready"
		machine.Power.Vagrant, machine.Power.Libvirt = "running", "running"
		machine.Network.SSHState = "reachable"
		machine.Kubernetes.Present, machine.Kubernetes.Ready, machine.Kubernetes.State = true, true, "ready"
		machine.Kubernetes.UID = "node-uid-" + strings.TrimPrefix(machine.Name, "k8s-")
		machine.Kubernetes.InternalIP = fmt.Sprintf("192.168.100.%d", 100+machine.Index)
		machine.Kubernetes.BootID = "boot-" + machine.Name
		if suffix != "" {
			machine.Kubernetes.BootID += "-" + suffix
		}
		machine.Identity.KubernetesNode = machine.Name
		machine.Identity.KubernetesNodeUID = machine.Kubernetes.UID
		machine.Network.InternalIP = machine.Kubernetes.InternalIP
	}
	if len(running) == len(result.Machines) {
		// Stopped baselines intentionally contain negative API/SSH findings;
		// clear those stale witnesses once the complete running observation is
		// restored so postconditions evaluate the current state only.
		result.Findings = nil
		for index := range result.Machines {
			result.Machines[index].Findings = nil
		}
	}
	if len(running) == len(result.Machines) {
		result.Sources.Kubernetes = "observed"
		result.Sources.KubernetesAPI = "reachable"
		result.Sources.Vagrant, result.Sources.Libvirt = "observed", "observed"
	} else if len(running) > 0 {
		result.Sources.Kubernetes = "observed"
		result.Sources.KubernetesAPI = "reachable"
	}
	_ = base
	return result
}

func clusterVagrantCommand(executable, workspace, action, target string) runner.Command {
	args := []string{action, target}
	if action == "up" {
		args = []string{"up", target, "--provider=libvirt", "--no-provision"}
	}
	return runner.Command{Executable: executable, Args: args, Dir: workspace, Env: nil, CleanEnv: true, RequireAbsoluteExecutable: true, MaxOutputBytes: runner.DefaultMutationMaxOutputBytes}
}

func clusterStoppedList(value vm.List, names ...string) vm.List {
	result := cloneVMList(value)
	stopped := make(map[string]struct{}, len(names))
	for _, name := range names {
		stopped[name] = struct{}{}
	}
	for index := range result.Machines {
		machine := &result.Machines[index]
		if _, ok := stopped[machine.Name]; !ok {
			continue
		}
		machine.Health, machine.Consistency = "STOPPED", "consistent"
		machine.VagrantState, machine.LibvirtState, machine.KubernetesState = "poweroff", "shut off", "unavailable"
		machine.Power.Vagrant, machine.Power.Libvirt = "poweroff", "shut off"
		machine.Network.SSHState = "unavailable"
		machine.Kubernetes.Ready, machine.Kubernetes.State = false, "not-ready"
	}
	if len(stopped) == len(result.Machines) {
		result.Sources.KubernetesAPI = "unavailable"
		result.Sources.Kubernetes = "unavailable"
	}
	return result
}
