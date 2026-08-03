package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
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
	service.observe = sequenceObserver(t, pre, pre, pre, started1Converging, started1, started1, started12, started12, started123, started123)

	result, appErr := service.ApplyPlan(context.Background(), workspace, workspace, candidate.PlanID, ApplyRequest{RequestID: "req-cluster-start", CLIVersion: "test"}, fixedClock(now.Add(2*time.Minute)))
	if appErr != nil {
		t.Fatalf("ApplyPlan() error = %#v", appErr)
	}
	if result.Operation.Status != "SUCCEEDED" || result.Operation.LastCompletedStep != "cluster-03-start" {
		t.Fatalf("cluster start result = %#v", result.Operation)
	}
	if healthCalls != 4 {
		t.Fatalf("cluster node health calls = %d, want one initial convergence retry plus one per remaining start step", healthCalls)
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
		fixture.results["virsh [domstate "+uuid+"]"] = runner.Result{Stdout: "shut off\n"}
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
