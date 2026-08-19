package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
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
	"github.com/upmio/kubespray-upm/upmctl/internal/readiness"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

func TestApplyPlanWorkerStartSucceedsAndRepeatedApplyDoesNotReplay(t *testing.T) {
	workspace, candidate, approved, pre := eligibleApplyFixture(t, "k8s-3")
	post := cloneVMList(pre)
	for index := range post.Machines {
		machine := &post.Machines[index]
		if machine.Name != "k8s-3" {
			continue
		}
		machine.Health, machine.Consistency = "RUNNING_HEALTHY", "consistent"
		machine.VagrantState, machine.LibvirtState, machine.KubernetesState = "running", "running", "ready"
		machine.Power.Vagrant, machine.Power.Libvirt = "running", "running"
		machine.Network.SSHState = "reachable"
		machine.Kubernetes.Ready, machine.Kubernetes.State = true, "ready"
	}
	vagrantPath := filepath.Join(workspace, "bin", "vagrant")
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(runner.Command{
		Executable:                vagrantPath,
		Args:                      []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"},
		Dir:                       canonicalWorkspace,
		Env:                       nil,
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            runner.DefaultMutationMaxOutputBytes,
	}, testkit.Respond(runner.Result{Started: true, ExitCode: 0, Stdout: "secret external output", Stderr: "bounded warning"}, nil)))
	service := New(commandRunner)
	service.vagrantExecutable = vagrantPath
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.observe = sequenceObserver(t, pre, pre, post)
	healthy := true
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	request := ApplyRequest{RequestID: "req-apply-success", CLIVersion: "0.1.0-test"}

	first, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, request, fixedClock(now))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if first.Disposition != applyCreated || first.Operation.Status != "SUCCEEDED" || first.Operation.Claim == nil || first.Replayed {
		t.Fatalf("first ApplyResult = %#v", first)
	}
	if first.Operation.Operation.ApprovalBinding.ApprovalID != approved.ApprovalID {
		t.Fatalf("Approval binding = %#v", first.Operation.Operation.ApprovalBinding)
	}
	commandRunner.AssertDone(t)

	second, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-apply-repeat", CLIVersion: "0.1.0-test"}, fixedClock(now.Add(time.Minute)))
	if appErr != nil {
		t.Fatalf("repeated ApplyPlan() error = %#v", appErr)
	}
	if second.Disposition != applyReusedTerminal || second.Operation.Operation.OperationID != first.Operation.Operation.OperationID || second.Operation.Status != "SUCCEEDED" || commandRunner.CallCount() != 1 {
		t.Fatalf("repeated ApplyResult/calls = %#v/%d", second, commandRunner.CallCount())
	}
	approvalInspection, approvalErr := service.GetApproval(workspace, workspace, approved.ApprovalID, now.Add(time.Minute))
	if approvalErr != nil || approvalInspection.Status != readiness.ApprovalClaimed || approvalInspection.Claim == nil {
		t.Fatalf("claimed Approval inspection = %#v, %#v", approvalInspection, approvalErr)
	}
	offline, operationErr := service.GetOperation(workspace, workspace, first.Operation.Operation.OperationID, now.Add(2*time.Minute))
	if operationErr != nil || offline.Status != "SUCCEEDED" || commandRunner.CallCount() != 1 {
		t.Fatalf("GetOperation() = %#v, %#v, calls=%d", offline, operationErr, commandRunner.CallCount())
	}
	contents := readOperationTree(t, workspace)
	if strings.Contains(contents, "secret external output") || strings.Contains(contents, "bounded warning") {
		t.Fatal("Operation store persisted raw stdout or stderr")
	}
}

func TestRequiredCriticalDaemonSetsFollowClosedNetworkConfiguration(t *testing.T) {
	tests := []struct {
		name   string
		config upmconfig.Config
		want   []string
	}{
		{name: "calico", config: upmconfig.Config{NetworkPlugin: "calico"}, want: []string{"calico-node", "kube-proxy"}},
		{name: "cilium with kube proxy", config: upmconfig.Config{NetworkPlugin: "cilium"}, want: []string{"cilium", "kube-proxy"}},
		{name: "cilium replacement", config: upmconfig.Config{NetworkPlugin: "cilium", Cilium: upmconfig.Cilium{KubeProxyReplacement: true}}, want: []string{"cilium"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := requiredCriticalDaemonSets(test.config); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("requiredCriticalDaemonSets() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestAllowedVMStartDeltaAllowsStoppedSSHEndpointToAppear(t *testing.T) {
	before := vm.List{
		Workspace: "/workspace",
		Sources:   vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed"},
		Machines: []vm.Machine{{
			Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: "worker",
			Identity:   vm.Identity{VagrantMachine: "k8s-3", LibvirtUUID: "11111111-1111-1111-1111-111111111111", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-uid-3"},
			Network:    vm.Network{InternalIP: "192.168.25.53"},
			Kubernetes: vm.Kubernetes{UID: "node-uid-3", InternalIP: "192.168.25.53"},
		}},
	}
	after := cloneVMList(before)
	target, ok := machineByName(&after, "k8s-3")
	if !ok {
		t.Fatal("target machine missing")
	}
	target.Network.SSHHost, target.Network.SSHPort = "192.168.121.167", 22

	if !allowedVMStartDelta(before, after, "k8s-3") {
		t.Fatal("stopped VM with a newly observed SSH endpoint should be an allowed start delta")
	}
}

func TestAllowedVMStartDeltaRejectsConfiguredSSHEndpointDrift(t *testing.T) {
	before := vm.List{Machines: []vm.Machine{{Name: "k8s-3", Network: vm.Network{SSHHost: "192.168.121.167", SSHPort: 22}}}}
	after := cloneVMList(before)
	target, ok := machineByName(&after, "k8s-3")
	if !ok {
		t.Fatal("target machine missing")
	}
	target.Network.SSHHost = "192.168.121.168"

	if allowedVMStartDelta(before, after, "k8s-3") {
		t.Fatal("configured SSH endpoint drift must remain blocked")
	}
}

func TestApplyPlanRejectsPlanningOnlyR3LifecycleBeforeRunner(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	plannerFixture := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	planner := New(plannerFixture)
	planner.kubectlExecutable = kubectlExecutable
	candidate, planErr := planner.PlanVMStop(context.Background(), workspace, workspace, "k8s-2", time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC))
	if planErr != nil || candidate.Disposition != upmplan.DispositionActionRequired || candidate.RiskLevel != "R3" {
		t.Fatalf("PlanVMStop(k8s-2) = %#v, %#v", candidate, planErr)
	}
	commandRunner := testkit.NewScriptedRunner()
	service := New(commandRunner)
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-r2", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr == nil || appErr.Code != readiness.CodePlanOnlyCapability {
		t.Fatalf("ApplyPlan(planning-only R3 lifecycle) error = %#v", appErr)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("runner calls = %d, want 0", commandRunner.CallCount())
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "operations")); !os.IsNotExist(err) {
		t.Fatalf("planning-only R3 Apply created Operation state: %v", err)
	}
}

func TestApplyPlanFailsClosedWhenClusterMutationEnvironmentIsUnavailable(t *testing.T) {
	workspace, kubeconfig := managedLifecyclePlanWorkspace(t)
	now := time.Date(2026, 7, 22, 2, 0, 0, 0, time.UTC)
	kubectlExecutable := lifecycleKubectlExecutable(t)
	created, appErr := New(newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)).PlanClusterLifecycle(context.Background(), workspace, workspace, upmplan.ActionClusterStop, now)
	if appErr != nil {
		t.Fatalf("PlanClusterLifecycle() error = %#v", appErr)
	}
	granted, appErr := New(newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)).GrantApproval(context.Background(), workspace, workspace, created.PlanID, approvalEvidence(t, "cluster approval-only evidence"), fixedClock(now.Add(time.Minute)))
	if appErr != nil {
		t.Fatalf("GrantApproval(cluster) error = %#v", appErr)
	}
	if granted.PlanID != created.PlanID {
		t.Fatalf("Approval plan binding = %q, want %q", granted.PlanID, created.PlanID)
	}

	commandRunner := newLifecyclePlanFixtureRunner(kubeconfig, kubectlExecutable)
	service := New(commandRunner)
	service.vagrantExecutable = lifecycleVagrantExecutable(t)
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, created.PlanID, ApplyRequest{RequestID: "req-cluster-admission", CLIVersion: "0.1.0-test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan(cluster admission) error = %#v", appErr)
	}
	if result.Operation.Status != "FAILED" || result.Operation.SideEffectState != "NOT_STARTED" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "MUTATION_ENVIRONMENT_INVALID" {
		t.Fatalf("cluster admission result = %#v", result)
	}
	if len(commandRunner.commands) == 0 {
		t.Fatal("Apply did not perform the expected read-only observation")
	}
	for _, path := range []string{"locks", "operations", "admissions"} {
		if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", path)); err != nil {
			t.Fatalf("cluster Apply did not create %s state: %v", path, err)
		}
	}
	if _, err := admission.NewStore(workspace).Read(created.PlanID); err != nil {
		t.Fatalf("cluster Claim readback = %v", err)
	}
}

func TestApplyPlanRejectsRevokedApprovalBeforeRunner(t *testing.T) {
	workspace, candidate, approved, _ := eligibleApplyFixture(t, "k8s-3")
	revokedAt := time.Date(2026, 7, 17, 8, 2, 0, 0, time.UTC)
	revocation, err := admission.NewApprovalRevocation(approved, candidate, approval.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host"}, approval.Presence{Terminal: "/dev/tty", ChallengeDigest: testChallengeDigest(t)}, "test revocation", revokedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admission.NewStore(workspace).Save(admission.RevocationArtifact(revocation)); err != nil {
		t.Fatal(err)
	}
	commandRunner := testkit.NewScriptedRunner()
	service := New(commandRunner)
	service.vagrantExecutable = filepath.Join(workspace, "vagrant")
	_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-revoked", CLIVersion: "0.1.0-test"}, fixedClock(revokedAt.Add(time.Minute)))
	if appErr == nil || appErr.Code != "UPMCTL_APPROVAL_REVOKED" {
		t.Fatalf("ApplyPlan(revoked) error = %#v", appErr)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("runner calls = %d, want 0", commandRunner.CallCount())
	}
}

func TestApplyPlanSamePlanThirtyTwoConcurrentCallsMutateOnce(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	post := healthyRunningList(pre, "k8s-3")
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	blocker := testkit.NewBlocker()
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command,
		testkit.RespondAfter(blocker, runner.Result{Started: true, ExitCode: 0}, nil)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, post))
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)

	type outcome struct {
		result ApplyResult
		err    *Error
	}
	outcomes := make(chan outcome, 32)
	go func() {
		result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
			ApplyRequest{RequestID: "req-concurrent-00", CLIVersion: "0.1.0-test"}, fixedClock(now))
		outcomes <- outcome{result: result, err: appErr}
	}()
	// The race detector serializes substantially more filesystem and journal
	// work than an ordinary run. Keep the assertion bounded without turning a
	// loaded full-suite run into a false concurrency failure.
	waitContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := blocker.WaitStarted(waitContext); err != nil {
		t.Fatal(err)
	}
	for index := 1; index < 32; index++ {
		index := index
		go func() {
			result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
				ApplyRequest{RequestID: "req-concurrent-" + twoDigits(index), CLIVersion: "0.1.0-test"}, fixedClock(now))
			outcomes <- outcome{result: result, err: appErr}
		}()
	}
	blocker.Release()

	operationID := ""
	created := 0
	for index := 0; index < 32; index++ {
		select {
		case got := <-outcomes:
			if got.err != nil {
				t.Fatalf("concurrent ApplyPlan() error = %#v", got.err)
			}
			if got.result.Operation.Status != "SUCCEEDED" {
				t.Fatalf("concurrent ApplyPlan() status = %q", got.result.Operation.Status)
			}
			if operationID == "" {
				operationID = got.result.Operation.Operation.OperationID
			} else if got.result.Operation.Operation.OperationID != operationID {
				t.Fatalf("operationId = %q, want %q", got.result.Operation.Operation.OperationID, operationID)
			}
			if got.result.Disposition == applyCreated {
				created++
			}
		case <-waitContext.Done():
			t.Fatal(waitContext.Err())
		}
	}
	if created != 1 || commandRunner.CallCount() != 1 {
		t.Fatalf("created=%d mutation calls=%d, want 1/1", created, commandRunner.CallCount())
	}
	commandRunner.AssertDone(t)
}

func TestApplyPlanSameEnvironmentDifferentPlansAreMutuallyExclusive(t *testing.T) {
	workspace, firstPlan, _, pre := eligibleApplyFixture(t, "k8s-3")
	secondPlan, err := upmplan.NewVMStart(upmplan.VMStartInput{
		EnvironmentID: firstPlan.EnvironmentID, ConfigDigest: firstPlan.Basis.ConfigDigest,
		ManagedStateDigest: firstPlan.Basis.ManagedStateDigest, ObservedStateDigest: firstPlan.Basis.ObservedStateDigest,
		Observed: pre, Node: "k8s-3", Now: time.Date(2026, 7, 17, 8, 0, 1, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	bindTestPlanEnvironmentConfig(t, workspace, &secondPlan)
	if _, err := upmplan.NewStore(workspace).Save(secondPlan); err != nil {
		t.Fatal(err)
	}
	secondApproval, err := approval.New(secondPlan,
		approval.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host"},
		approval.Presence{Terminal: "/dev/tty", ChallengeDigest: testChallengeDigest(t)},
		"approve second plan", "req-approval-second", "0.1.0-test", time.Date(2026, 7, 17, 8, 1, 1, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := approval.NewStore(workspace).Save(secondApproval); err != nil {
		t.Fatal(err)
	}

	post := healthyRunningList(pre, "k8s-3")
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	blocker := testkit.NewBlocker()
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command,
		testkit.RespondAfter(blocker, runner.Result{Started: true, ExitCode: 0}, nil)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, post))
	firstDone := make(chan *Error, 1)
	go func() {
		_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, firstPlan.PlanID,
			ApplyRequest{RequestID: "req-env-lock-first", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
		firstDone <- appErr
	}()
	waitContext, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	if err := blocker.WaitStarted(waitContext); err != nil {
		t.Fatal(err)
	}

	secondContext, cancelSecond := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelSecond()
	_, secondErr := service.ApplyPlan(secondContext, workspace, workspace, secondPlan.PlanID,
		ApplyRequest{RequestID: "req-env-lock-second", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 1, 0, time.UTC)))
	if secondErr == nil || secondErr.Code != "UPMCTL_ENVIRONMENT_BUSY" {
		t.Fatalf("second ApplyPlan() while first mutates = %#v", secondErr)
	}
	if commandRunner.CallCount() != 1 {
		t.Fatalf("mutation calls while lock held = %d, want 1", commandRunner.CallCount())
	}
	blocker.Release()
	if appErr := <-firstDone; appErr != nil {
		t.Fatalf("first ApplyPlan() error = %#v", appErr)
	}
	commandRunner.AssertDone(t)
}

func TestAdmissionClaimAndRevocationRaceHasExactlyOneWinner(t *testing.T) {
	workspace, candidate, approved, _ := eligibleApplyFixture(t, "k8s-3")
	now := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	claim, err := admission.NewPlanClaim(candidate, approved, admission.ActorObservation{
		Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host",
		Source: "application-service", AuthMethod: "internal-admission",
	}, admission.AdmissionBasis{
		PlanValidation: admission.AdmissionPlanValid, ApprovalValidation: admission.AdmissionApprovalApproved,
		EnvironmentValidation: admission.AdmissionEnvironmentMatch, DriftValidation: admission.AdmissionDriftMatch,
		CheckedAt: now.Format(time.RFC3339Nano),
	}, &admission.LockFencing{LockID: "lock-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Token: 1}, now)
	if err != nil {
		t.Fatal(err)
	}
	revocation, err := admission.NewApprovalRevocation(approved, candidate,
		approval.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host"},
		approval.Presence{Terminal: "/dev/tty", ChallengeDigest: testChallengeDigest(t)}, "operator revoked", now)
	if err != nil {
		t.Fatal(err)
	}

	store := admission.NewStore(workspace)
	start := make(chan struct{})
	errorsByWriter := make(chan error, 2)
	for _, artifact := range []admission.Artifact{admission.ClaimArtifact(claim), admission.RevocationArtifact(revocation)} {
		artifact := artifact
		go func() {
			<-start
			_, saveErr := store.Save(artifact)
			errorsByWriter <- saveErr
		}()
	}
	close(start)
	wins, conflicts := 0, 0
	for index := 0; index < 2; index++ {
		saveErr := <-errorsByWriter
		switch {
		case saveErr == nil:
			wins++
		case errors.Is(saveErr, admission.ErrAdmissionExists):
			conflicts++
		default:
			t.Fatalf("Admission Save() error = %v", saveErr)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("wins/conflicts = %d/%d, want 1/1", wins, conflicts)
	}
	artifact, err := store.Read(candidate.PlanID)
	if err != nil || (artifact.Claim == nil) == (artifact.Revocation == nil) {
		t.Fatalf("winning Admission = %#v, %v", artifact, err)
	}
}

func TestApplyPlanBasisDriftNeverMutates(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
		configPath := filepath.Join(workspace, "vagrant", "config.rb")
		contents, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		oldFileDigest := digest(contents)
		contents = append(contents, []byte("\n# config drift\n")...)
		if err := os.WriteFile(configPath, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		statePath := filepath.Join(workspace, ".upmctl", "state.json")
		state, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		state = []byte(strings.Replace(string(state), oldFileDigest, digest(contents), 1))
		if err := os.WriteFile(statePath, state, 0o600); err != nil {
			t.Fatal(err)
		}
		managedDigest, err := managedStateDigest(statePath)
		if err != nil {
			t.Fatal(err)
		}
		driftPlan := reidentifyPlan(t, candidate, func(plan *upmplan.Plan) { plan.Basis.ManagedStateDigest = managedDigest })
		if _, err := upmplan.NewStore(workspace).Save(driftPlan); err != nil {
			t.Fatal(err)
		}
		grantTestApproval(t, workspace, driftPlan, "req-config-drift")
		assertApplyRejectedWithoutMutation(t, workspace, driftPlan, sequenceObserver(t, pre))
	})

	t.Run("managed state", func(t *testing.T) {
		workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
		statePath := filepath.Join(workspace, ".upmctl", "state.json")
		state, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		state = []byte(strings.Replace(string(state), "test fixture adoption", "test fixture adoption drift", 1))
		if err := os.WriteFile(statePath, state, 0o600); err != nil {
			t.Fatal(err)
		}
		assertApplyRejectedWithoutMutation(t, workspace, candidate, sequenceObserver(t, pre))
	})

	t.Run("observed state", func(t *testing.T) {
		workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
		drifted := cloneVMList(pre)
		machine, _ := machineByName(&drifted, "k8s-3")
		machine.Network.SSHHost = "192.168.100.250"
		assertApplyRejectedWithoutMutation(t, workspace, candidate, sequenceObserver(t, drifted))
	})
}

func TestApplyPlanIntentStoreFailureNeverMutates(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	commandRunner := testkit.NewScriptedRunner()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, pre))
	base := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		if clockCalls == 5 {
			if err := os.WriteFile(filepath.Join(workspace, ".upmctl", "operations"), []byte("not-a-directory"), 0o600); err != nil {
				t.Fatalf("inject Operation store fault: %v", err)
			}
		}
		return base.Add(time.Duration(clockCalls) * time.Millisecond)
	}
	_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-intent-failure", CLIVersion: "0.1.0-test"}, clock)
	if appErr == nil || appErr.Code != "UPMCTL_OPERATION_STORE_FAILED" {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("mutation calls = %d, want 0", commandRunner.CallCount())
	}
}

func TestApplyPlanClaimStoreFailureNeverMutates(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	commandRunner := testkit.NewScriptedRunner()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), sequenceObserver(t, pre))
	base := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		// requestedAt, existing-operation check, Plan timing, Approval timing,
		// then the final Claim boundary. The last point is after the strict
		// admission reread and before durable intent/Claim publication.
		if clockCalls == 5 {
			if err := os.WriteFile(filepath.Join(workspace, ".upmctl", "admissions"), []byte("fault"), 0o600); err != nil {
				t.Fatalf("inject Claim store fault: %v", err)
			}
		}
		return base.Add(time.Duration(clockCalls) * time.Millisecond)
	}
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-claim-failure", CLIVersion: "0.1.0-test"}, clock)
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "BLOCKED" || result.Operation.SideEffectState != "NOT_STARTED" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "ADMISSION_CLAIM_FAILED" {
		t.Fatalf("ApplyPlan() result = %#v", result)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("mutation calls = %d, want 0", commandRunner.CallCount())
	}
}

func TestOrphanIntentPermanentlyBlocksOrdinaryApplyWithoutClaimingApproval(t *testing.T) {
	workspace, candidate, approved, pre := eligibleApplyFixture(t, "k8s-3")
	vagrantPath := filepath.Join(workspace, "bin", "vagrant")
	commandRunner := testkit.NewScriptedRunner()
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre))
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
	deployment, appErr := service.DiscoverContext(workspace, workspace)
	if appErr != nil {
		t.Fatal(appErr)
	}
	target, ok := findMachine(pre, "k8s-3")
	if !ok {
		t.Fatal("fixture target is missing")
	}
	intent, err := service.buildOperationIntent(deployment, candidate, approved, claim, pre, target,
		ApplyRequest{RequestID: "req-orphan-intent", CLIVersion: "0.1.0-test"},
		&envlock.Lease{LockID: claim.LockFencing.LockID, Token: claim.LockFencing.Token}, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := operation.NewStore(workspace).Save(intent); err != nil {
		t.Fatal(err)
	}

	admissionStatus, operationStatus, stateErr := preflightOperationState(workspace, candidate, readiness.ApprovalApproved, nil, createdAt.Add(time.Second))
	if stateErr != nil || admissionStatus != "OPEN" || operationStatus != "CREATED" {
		t.Fatalf("preflightOperationState() = %q, %q, %#v", admissionStatus, operationStatus, stateErr)
	}
	inspection, err := operation.NewStore(workspace).Inspect(intent.OperationID, createdAt.Add(time.Second))
	if err != nil || inspection.Recovery.OrdinaryApplyAllowed || inspection.Recovery.ResumeRequired || inspection.Recovery.ResumeAvailable || inspection.Recovery.AutomaticReplay {
		t.Fatalf("orphan recovery projection = %#v, %v", inspection.Recovery, err)
	}

	result, applyErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-orphan-retry", CLIVersion: "0.1.0-test"}, fixedClock(createdAt.Add(2*time.Second)))
	if applyErr != nil {
		t.Fatalf("repeated ApplyPlan() error = %#v", applyErr)
	}
	if result.Disposition != applyInProgress || result.Operation.Status != "CREATED" || result.Operation.Recovery.OrdinaryApplyAllowed || commandRunner.CallCount() != 0 {
		t.Fatalf("orphan Apply result/calls = %#v/%d", result, commandRunner.CallCount())
	}
	artifact, err := admission.NewStore(workspace).Read(candidate.PlanID)
	if !errors.Is(err, admission.ErrAdmissionNotFound) || artifact.Claim != nil {
		t.Fatalf("ordinary Apply published orphan Claim: %#v, %v", artifact, err)
	}
}

func TestApplyPlanNonzeroVagrantWithRunningTargetIsPartial(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	post := healthyRunningList(pre, "k8s-3")
	machine, _ := machineByName(&post, "k8s-3")
	machine.Health, machine.Kubernetes.Ready, machine.Kubernetes.State, machine.KubernetesState = "RUNNING_DEGRADED", false, "not-ready", "not-ready"
	result, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, post,
		runner.Result{Started: true, ExitCode: 1}, errors.New("vagrant exited 1"), "req-nonzero-running")
	if result.Operation.Status != "PARTIAL" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "VM_START_COMMAND_PARTIAL" {
		t.Fatalf("Operation = %#v", result.Operation)
	}
	if commandRunner.CallCount() != 1 {
		t.Fatalf("mutation calls = %d", commandRunner.CallCount())
	}
}

func TestApplyPlanPollsBoundedlyUntilWorkerHealthConverges(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	healthy := healthyRunningList(pre, "k8s-3")
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, degraded, healthy))
	fakeClock := testkit.NewFakeClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC))
	waiter := testkit.NewFakeWaiter(fakeClock, testkit.ExpectedWait(5*time.Second, nil))
	service.postconditionNow = fakeClock.Now
	service.postconditionWait = waiter.Wait
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = 5 * time.Second

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-poll-converge", CLIVersion: "0.1.0-test"}, fixedClock(fakeClock.Peek()))
	if appErr != nil || result.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyPlan() = %#v, %#v", result, appErr)
	}
	waiter.AssertDone(t)
	commandRunner.AssertDone(t)
}

func TestApplyPlanPostconditionPollingStopsAtFixedDeadline(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, degraded, degraded, degraded))
	fakeClock := testkit.NewFakeClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC))
	waiter := testkit.NewFakeWaiter(fakeClock,
		testkit.ExpectedWait(5*time.Second, nil),
		testkit.ExpectedWait(5*time.Second, nil),
	)
	service.postconditionNow = fakeClock.Now
	service.postconditionWait = waiter.Wait
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = 5 * time.Second

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-poll-timeout", CLIVersion: "0.1.0-test"}, fixedClock(fakeClock.Peek()))
	if appErr != nil || result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "VM_START_POSTCONDITION_FAILED" {
		t.Fatalf("ApplyPlan() = %#v, %#v", result, appErr)
	}
	if !strings.Contains(strings.Join(result.Operation.Terminal.Evidence, " "), "UPMCTL_POSTCONDITION_TIMEOUT") {
		t.Fatalf("terminal evidence = %#v", result.Operation.Terminal.Evidence)
	}
	waiter.AssertDone(t)
	commandRunner.AssertDone(t)
}

func TestApplyPlanInternalPostconditionDeadlineIsPartial(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	degraded := healthyRunningList(pre, "k8s-3")
	degradedTarget, _ := machineByName(&degraded, "k8s-3")
	degradedTarget.Health, degradedTarget.Kubernetes.Ready, degradedTarget.Kubernetes.State = "RUNNING_DEGRADED", false, "not-ready"
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	observations := []vm.List{pre, pre}
	for i := 0; i < 16; i++ {
		observations = append(observations, degraded)
	}
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, observations...))
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		return postconditionEvidence{Complete: false, Codes: []string{"CLUSTER_HEALTH_NOT_READY"}}
	}
	service.postconditionNow = time.Now
	service.postconditionTimeout = 20 * time.Millisecond
	service.postconditionInterval = 5 * time.Millisecond

	createdAt := time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-internal-postcondition-deadline", CLIVersion: "0.1.0-test"}, fixedClock(createdAt))
	if appErr != nil || result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "VM_START_POSTCONDITION_FAILED" {
		t.Fatalf("ApplyPlan() = %#v, %#v", result, appErr)
	}
	if !strings.Contains(strings.Join(result.Operation.Terminal.Evidence, " "), "UPMCTL_POSTCONDITION_TIMEOUT") {
		t.Fatalf("terminal evidence = %#v", result.Operation.Terminal.Evidence)
	}
	commandRunner.AssertDone(t)
}

func TestApplyPlanPostconditionPollingStopsImmediatelyOnIdentityDrift(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	drifted := healthyRunningList(pre, "k8s-3")
	driftedTarget, _ := machineByName(&drifted, "k8s-3")
	driftedTarget.Identity.KubernetesNodeUID = "node-uid-replaced"
	vagrantPath, command := expectedApplyCommand(t, workspace, "k8s-3")
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, drifted))
	fakeClock := testkit.NewFakeClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC))
	waiter := testkit.NewFakeWaiter(fakeClock)
	service.postconditionNow = fakeClock.Now
	service.postconditionWait = waiter.Wait
	service.postconditionTimeout = 10 * time.Second
	service.postconditionInterval = 5 * time.Second
	postconditionCalls := 0
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		postconditionCalls++
		return postconditionEvidence{}
	}

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-poll-identity-drift", CLIVersion: "0.1.0-test"}, fixedClock(fakeClock.Peek()))
	if appErr != nil || result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != "TARGET_IDENTITY_DRIFT" {
		t.Fatalf("ApplyPlan() = %#v, %#v", result, appErr)
	}
	if waiter.CallCount() != 0 || postconditionCalls != 0 {
		t.Fatalf("wait/postcondition calls = %d/%d, want 0/0", waiter.CallCount(), postconditionCalls)
	}
	commandRunner.AssertDone(t)
}

func TestApplyPlanTimeoutIsInterruptedAndRepeatedApplyDoesNotReplayOrStop(t *testing.T) {
	workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
	post := healthyRunningList(pre, "k8s-3")
	machine, _ := machineByName(&post, "k8s-3")
	machine.Health, machine.Kubernetes.Ready = "RUNNING_DEGRADED", false
	result, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, post,
		runner.Result{Started: true, ExitCode: -1}, context.DeadlineExceeded, "req-timeout")
	if result.Operation.Status != "INTERRUPTED" || result.Operation.SideEffectState != "MAY_HAVE_STARTED" {
		t.Fatalf("Operation = %#v", result.Operation)
	}
	repeated, appErr := repeatApplyFromDurableState(commandRunner, workspace, result, candidate)
	if appErr != nil || repeated.Operation.Status != "INTERRUPTED" || repeated.Disposition != applyReusedTerminal {
		t.Fatalf("repeated ApplyPlan() = %#v, %#v", repeated, appErr)
	}
	assertOnlyStartCommand(t, commandRunner, "k8s-3")
}

func TestApplyPlanPostStartIdentityDriftIsPartialAndNeverReplayed(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*vm.Machine)
		reason string
	}{
		{name: "node UID", mutate: func(machine *vm.Machine) { machine.Identity.KubernetesNodeUID = "node-uid-replaced" }, reason: "TARGET_IDENTITY_DRIFT"},
		{name: "InternalIP", mutate: func(machine *vm.Machine) { machine.Network.InternalIP = "192.168.100.250" }, reason: "TARGET_NETWORK_IDENTITY_DRIFT"},
		{name: "cordon", mutate: func(machine *vm.Machine) { machine.Kubernetes.Unschedulable = !machine.Kubernetes.Unschedulable }, reason: "CORDON_STATE_DRIFT"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace, candidate, _, pre := eligibleApplyFixture(t, "k8s-3")
			post := healthyRunningList(pre, "k8s-3")
			machine, _ := machineByName(&post, "k8s-3")
			test.mutate(machine)
			result, commandRunner := runApplyTerminalFixture(t, workspace, candidate, pre, post,
				runner.Result{Started: true, ExitCode: 0}, nil, "req-drift-"+strings.ReplaceAll(test.name, " ", "-"))
			if result.Operation.Status != "PARTIAL" || result.Operation.Terminal == nil || result.Operation.Terminal.ReasonCode != test.reason {
				t.Fatalf("Operation = %#v", result.Operation)
			}
			repeated, appErr := repeatApplyFromDurableState(commandRunner, workspace, result, candidate)
			if appErr != nil || repeated.Operation.Status != "PARTIAL" || repeated.Disposition != applyReusedTerminal {
				t.Fatalf("repeated ApplyPlan() = %#v, %#v", repeated, appErr)
			}
			assertOnlyStartCommand(t, commandRunner, "k8s-3")
		})
	}
}

func expectedApplyCommand(t *testing.T, workspace, target string) (string, runner.Command) {
	t.Helper()
	vagrantPath := filepath.Join(workspace, "bin", "vagrant")
	canonicalWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	return vagrantPath, runner.Command{
		Executable: vagrantPath, Args: []string{"up", target, "--provider=libvirt", "--no-provision"},
		Dir: canonicalWorkspace, Env: nil, CleanEnv: true, RequireAbsoluteExecutable: true,
		MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	}
}

func applyTestService(commandRunner runner.Runner, vagrantPath string, observe func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error)) *Service {
	service := New(commandRunner)
	service.vagrantExecutable = vagrantPath
	service.mutationEnv = func() (vmstart.Environment, error) { return nil, nil }
	service.observe = observe
	// Existing unit fixtures exercise one-shot classification. Dedicated
	// polling tests install FakeClock/FakeWaiter and a positive timeout.
	service.postconditionTimeout = 0
	healthy := true
	service.postcondition = func(context.Context, upmcontext.Deployment, upmconfig.Config, vm.Machine) postconditionEvidence {
		return postconditionEvidence{CNIHealthy: &healthy, CriticalDaemonSetsHealthy: &healthy, Complete: true}
	}
	return service
}

func healthyRunningList(pre vm.List, target string) vm.List {
	post := cloneVMList(pre)
	machine, ok := machineByName(&post, target)
	if !ok {
		return post
	}
	machine.Health, machine.Consistency = "RUNNING_HEALTHY", "consistent"
	machine.VagrantState, machine.LibvirtState, machine.KubernetesState = "running", "running", "ready"
	machine.Power.Vagrant, machine.Power.Libvirt = "running", "running"
	machine.Network.SSHState = "reachable"
	machine.Kubernetes.Present, machine.Kubernetes.Ready, machine.Kubernetes.State = true, true, "ready"
	return post
}

func machineByName(list *vm.List, target string) (*vm.Machine, bool) {
	for index := range list.Machines {
		if list.Machines[index].Name == target {
			return &list.Machines[index], true
		}
	}
	return nil, false
}

func twoDigits(value int) string { return fmt.Sprintf("%02d", value) }

func grantTestApproval(t *testing.T, workspace string, candidate upmplan.Plan, requestID string) approval.Approval {
	t.Helper()
	approved, err := approval.New(candidate,
		approval.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host"},
		approval.Presence{Terminal: "/dev/tty", ChallengeDigest: testChallengeDigest(t)},
		"approve drift fixture", requestID, "0.1.0-test", time.Date(2026, 7, 17, 8, 1, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := approval.NewStore(workspace).Save(approved); err != nil {
		t.Fatal(err)
	}
	return approved
}

func assertApplyRejectedWithoutMutation(t *testing.T, workspace string, candidate upmplan.Plan, observe func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error)) {
	t.Helper()
	commandRunner := testkit.NewScriptedRunner()
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"), observe)
	_, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-basis-drift", CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr == nil || appErr.Code != "UPMCTL_PLAN_BASIS_DRIFT" {
		t.Fatalf("ApplyPlan() basis drift error = %#v", appErr)
	}
	if commandRunner.CallCount() != 0 {
		t.Fatalf("mutation calls = %d, want 0", commandRunner.CallCount())
	}
}

func runApplyTerminalFixture(t *testing.T, workspace string, candidate upmplan.Plan, pre, post vm.List, commandResult runner.Result, commandErr error, requestID string) (ApplyResult, *testkit.ScriptedRunner) {
	t.Helper()
	vagrantPath, command := expectedApplyCommand(t, workspace, candidate.Target.Name)
	commandRunner := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(commandResult, commandErr)))
	service := applyTestService(commandRunner, vagrantPath, sequenceObserver(t, pre, pre, post))
	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: requestID, CLIVersion: "0.1.0-test"}, fixedClock(time.Date(2026, 7, 17, 8, 3, 0, 0, time.UTC)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	commandRunner.AssertDone(t)
	return result, commandRunner
}

// repeatApplyFromDurableState constructs a fresh process view over the
// same durable stores. Any accidental observation proves ordinary Apply tried
// to replay a PARTIAL or INTERRUPTED operation.
func repeatApplyFromDurableState(commandRunner *testkit.ScriptedRunner, workspace string, previous ApplyResult, candidate upmplan.Plan) (ApplyResult, *Error) {
	service := applyTestService(commandRunner, filepath.Join(workspace, "bin", "vagrant"),
		func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
			return vm.List{}, errors.New("repeated Apply must not observe or execute")
		})
	return service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID,
		ApplyRequest{RequestID: "req-repeat-" + previous.Operation.Status, CLIVersion: "0.1.0-test"},
		fixedClock(time.Date(2026, 7, 17, 8, 4, 0, 0, time.UTC)))
}

func assertOnlyStartCommand(t *testing.T, commandRunner *testkit.ScriptedRunner, target string) {
	t.Helper()
	calls := commandRunner.Calls()
	if len(calls) != 1 || len(calls[0].Args) != 4 || calls[0].Args[0] != "up" || calls[0].Args[1] != target || calls[0].Args[2] != "--provider=libvirt" || calls[0].Args[3] != "--no-provision" {
		t.Fatalf("mutation calls = %#v, want only closed vagrant up", calls)
	}
	for _, arg := range calls[0].Args {
		if arg == "stop" || arg == "halt" || arg == "destroy" || arg == "provision" {
			t.Fatalf("compensating mutation was attempted: %#v", calls[0])
		}
	}
}

func eligibleApplyFixture(t *testing.T, target string) (string, upmplan.Plan, approval.Approval, vm.List) {
	t.Helper()
	workspace, kubeconfig := managedPlanWorkspace(t)
	fixture := newPlanFixtureRunner(kubeconfig)
	if target == "k8s-1" {
		fixture.results["vagrant [status --machine-readable]"] = runner.Result{Stdout: "1,k8s-1,state,poweroff\n2,k8s-2,state,running\n3,k8s-3,state,running\n"}
		fixture.results["virsh [--connect qemu:///system domstate 11111111-1111-4111-8111-111111111111]"] = runner.Result{Stdout: "shut off\n"}
	}
	fixture.results["kubectl [--kubeconfig "+kubeconfig+" get nodes -o json]"] = runner.Result{Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"` + readyFor(target, "k8s-1") + `"}],"addresses":[{"type":"InternalIP","address":"192.168.100.101"}]}},{"metadata":{"name":"k8s-2","uid":"node-uid-2"},"spec":{"unschedulable":false},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.102"}]}},{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"` + readyFor(target, "k8s-3") + `"}],"addresses":[{"type":"InternalIP","address":"192.168.100.103"}]}}]}`}
	createdAt := time.Date(2026, 7, 17, 8, 0, 0, 0, time.UTC)
	service := New(fixture)
	candidate, appErr := service.PlanVMStart(context.Background(), workspace, workspace, target, createdAt)
	if appErr != nil {
		t.Fatalf("PlanVMStart(%s) error = %#v", target, appErr)
	}
	observed, appErr := service.ListVMs(context.Background(), workspace, workspace)
	if appErr != nil {
		t.Fatalf("ListVMs() error = %#v", appErr)
	}
	approved, err := approval.New(candidate, approval.Actor{Subject: "os-user:1000", UID: "1000", Username: "operator", Hostname: "test-host"}, approval.Presence{Terminal: "/dev/tty", ChallengeDigest: testChallengeDigest(t)}, "approve fixture apply", "req-approval", "0.1.0-test", createdAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := approval.NewStore(workspace).Save(approved); err != nil {
		t.Fatal(err)
	}
	return workspace, candidate, approved, observed
}

func readyFor(stoppedTarget, node string) string {
	if stoppedTarget == node {
		return "False"
	}
	return "True"
}

func testChallengeDigest(t *testing.T) string {
	t.Helper()
	value, err := upmdigest.Sum("CONFIRM-APPLY-TEST")
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func cloneVMList(value vm.List) vm.List {
	copy := value
	copy.Machines = append([]vm.Machine(nil), value.Machines...)
	copy.Findings = append([]vm.Finding(nil), value.Findings...)
	return copy
}

func sequenceObserver(t *testing.T, values ...vm.List) func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
	t.Helper()
	var mutex sync.Mutex
	next := 0
	return func(context.Context, upmcontext.Deployment, upmconfig.Config) (vm.List, error) {
		mutex.Lock()
		defer mutex.Unlock()
		if next >= len(values) {
			t.Fatalf("unexpected observation %d", next+1)
		}
		value := cloneVMList(values[next])
		next++
		return value, nil
	}
}

func readOperationTree(t *testing.T, workspace string) string {
	t.Helper()
	var result strings.Builder
	root := filepath.Join(workspace, ".upmctl", "operations")
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result.Write(contents)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return result.String()
}
