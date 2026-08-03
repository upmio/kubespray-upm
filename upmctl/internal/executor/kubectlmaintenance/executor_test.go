package kubectlmaintenance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
	"github.com/upmio/kubespray-upm/upmctl/internal/topology"
)

const fixtureDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestNewAndNilExecutorRequireRunner(t *testing.T) {
	if _, err := New(nil); !errors.Is(err, ErrRunnerRequired) {
		t.Fatalf("New(nil) error = %v, want %v", err, ErrRunnerRequired)
	}
	var executor *Executor
	result, err := executor.Cordon(context.Background(), CordonRequest{})
	if !errors.Is(err, ErrRunnerRequired) || result.Action != ActionCordon || result.Outcome != OutcomeStartError || result.Started {
		t.Fatalf("nil Cordon() = %#v, %v", result, err)
	}
}

func TestCordonUsesExactClosedArgvBoundWorkspaceAndCleanEnvironment(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	request := validCordonRequest(kubectl, kubeconfig, "k8s-3")
	if request.Workspace == filepath.Dir(kubeconfig) {
		t.Fatal("test fixture must prove that kubectl CWD comes from the bound workspace, not kubeconfig's directory")
	}
	want := expectedCommand(kubectl, kubeconfig, []string{"--kubeconfig", kubeconfig, "cordon", "k8s-3"}, request.Environment)
	script := testkit.NewScriptedRunner(testkit.Expect(want, testkit.Respond(runner.Result{
		Started: true, ExitCode: 0, Stdout: "node/k8s-3 cordoned\n", Stderr: "notice\n", StdoutTruncated: true,
	}, nil)))

	result, err := mustExecutor(t, script).Cordon(context.Background(), request)
	if err != nil {
		t.Fatalf("Cordon() error = %v", err)
	}
	if result.Action != ActionCordon || result.Outcome != OutcomeExited || result.ExitCode == nil || *result.ExitCode != 0 || !result.Started {
		t.Fatalf("Cordon() result = %#v", result)
	}
	if !result.RequiresFreshObservation() {
		t.Fatal("zero-exit cordon was incorrectly treated as semantic success")
	}
	if result.Stdout != "node/k8s-3 cordoned\n" || result.Stderr != "notice\n" || !result.StdoutTruncated || result.StderrTruncated {
		t.Fatalf("Cordon() evidence = %#v", result)
	}
	script.AssertDone(t)
}

func TestDrainAndUncordonUseExactClosedArgv(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	drain := validDrainRequest(kubectl, kubeconfig, "k8s-3")
	uncordon := validUncordonRequest(kubectl, kubeconfig, "k8s-3")
	drainCommand := expectedCommand(kubectl, kubeconfig, []string{
		"--kubeconfig", kubeconfig,
		"drain", "k8s-3",
		"--ignore-daemonsets",
		"--delete-emptydir-data",
		"--timeout=10m",
	}, drain.Environment)
	uncordonCommand := expectedCommand(kubectl, kubeconfig, []string{"--kubeconfig", kubeconfig, "uncordon", "k8s-3"}, uncordon.Environment)
	script := testkit.NewScriptedRunner(
		testkit.Expect(drainCommand, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(uncordonCommand, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	executor := mustExecutor(t, script)

	drainResult, err := executor.Drain(context.Background(), drain)
	if err != nil || drainResult.Action != ActionDrain || drainResult.Outcome != OutcomeExited || drainResult.ExitCode == nil || *drainResult.ExitCode != 0 {
		t.Fatalf("Drain() = %#v, %v", drainResult, err)
	}
	uncordonResult, err := executor.Uncordon(context.Background(), uncordon)
	if err != nil || uncordonResult.Action != ActionUncordon || uncordonResult.Outcome != OutcomeExited || uncordonResult.ExitCode == nil || *uncordonResult.ExitCode != 0 {
		t.Fatalf("Uncordon() = %#v, %v", uncordonResult, err)
	}
	script.AssertDone(t)
}

func TestDrainForRemovalAllowsInitialSchedulableNodeAndUsesExactClosedArgv(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	request := validNodeRemovalDrainRequest(kubectl, kubeconfig, "k8s-3")
	want := expectedCommand(kubectl, kubeconfig, []string{
		"--kubeconfig", kubeconfig,
		"drain", "k8s-3",
		"--ignore-daemonsets",
		"--delete-emptydir-data",
		"--timeout=10m",
	}, request.Environment)
	script := testkit.NewScriptedRunner(testkit.Expect(want, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	result, err := mustExecutor(t, script).DrainForRemoval(context.Background(), request)
	if err != nil || result.Action != ActionDrain || result.Outcome != OutcomeExited || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("DrainForRemoval() = %#v, %v", result, err)
	}
	script.AssertDone(t)
}

func TestDrainForRemovalRejectsAlreadyUnschedulableOrUnsafeNodeBeforeKubectl(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	for _, test := range []struct {
		name string
		edit func(*NodeRemovalDrainRequest)
		want error
	}{
		{"already unschedulable", func(r *NodeRemovalDrainRequest) { r.NodeSchedulable = false }, ErrNodeNotSchedulable},
		{"VM not healthy", func(r *NodeRemovalDrainRequest) { r.VMHealth = "STOPPED" }, ErrVMNotRunningHealthy},
		{"Node not ready", func(r *NodeRemovalDrainRequest) { r.NodeReady = false }, ErrNodeNotReady},
		{"unsafe disruption", func(r *NodeRemovalDrainRequest) { r.DisruptionSafe = false }, ErrDrainNotSafe},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validNodeRemovalDrainRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).DrainForRemoval(context.Background(), request)
			if !errors.Is(err, test.want) || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("DrainForRemoval() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestOnlyM1TargetsWithFixedTopologyRolesAndRisksReachKubectl(t *testing.T) {
	tests := []struct {
		target string
		risk   string
		role   string
	}{
		{"k8s-2", RiskR3, RoleService},
		{"k8s-3", RiskR2, RoleWorker},
		{"k8s-4", RiskR2, RoleWorker},
		{"k8s-5", RiskR2, RoleWorker},
		{"k8s-6", RiskR2, RoleWorker},
		{"k8s-7", RiskR2, RoleWorker},
		{"k8s-8", RiskR2, RoleWorker},
	}
	for _, test := range tests {
		t.Run(test.target, func(t *testing.T) {
			kubectl, kubeconfig := fixturePaths(t)
			request := validCordonRequest(kubectl, kubeconfig, test.target)
			if request.RiskLevel != test.risk {
				t.Fatalf("risk = %q, want %q", request.RiskLevel, test.risk)
			}
			role, found := request.Topology.Role(test.target)
			if !found || role != test.role {
				t.Fatalf("topology role = %q/%t, want %q/true", role, found, test.role)
			}
			command := expectedCommand(kubectl, kubeconfig, []string{"--kubeconfig", kubeconfig, "cordon", test.target}, request.Environment)
			script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
			result, err := mustExecutor(t, script).Cordon(context.Background(), request)
			if err != nil || result.Outcome != OutcomeExited {
				t.Fatalf("Cordon(%s) = %#v, %v", test.target, result, err)
			}
			script.AssertDone(t)
		})
	}
}

func TestCordonRejectsUnsafeBaseFactsBeforeCallingKubectl(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	for _, test := range []struct {
		name string
		edit func(*CordonRequest)
		want error
	}{
		{"control plane", func(r *CordonRequest) { r.Target = "k8s-1" }, ErrUnsupportedTarget},
		{"out of range", func(r *CordonRequest) { r.Target = "k8s-9" }, ErrUnsupportedTarget},
		{"argument injection", func(r *CordonRequest) { r.Target = "k8s-3 --force" }, ErrUnsupportedTarget},
		{"worker risk drift", func(r *CordonRequest) { r.RiskLevel = RiskR3 }, ErrUnsupportedRisk},
		{"service risk drift", func(r *CordonRequest) {
			r.Target, r.RiskLevel = "k8s-2", RiskR2
			r.NodeIdentity = validIdentity("k8s-2")
		}, ErrUnsupportedRisk},
		{"target absent from topology", func(r *CordonRequest) {
			r.Target, r.RiskLevel = "k8s-4", RiskR2
			r.NodeIdentity = validIdentity("k8s-4")
			r.Topology = validTopology(3)
		}, ErrTargetNotBound},
		{"topology role drift", func(r *CordonRequest) { r.Topology.Nodes[2].Role = RoleService }, ErrTopologyNotBound},
		{"baseline name drift", func(r *CordonRequest) { r.NodeIdentity.BaselineName = "k8s-4" }, ErrNodeIdentityMismatch},
		{"fresh name drift", func(r *CordonRequest) { r.NodeIdentity.ObservedName = "k8s-4" }, ErrNodeIdentityMismatch},
		{"UID drift", func(r *CordonRequest) { r.NodeIdentity.ObservedUID = "replacement-uid" }, ErrNodeIdentityMismatch},
		{"InternalIP drift", func(r *CordonRequest) { r.NodeIdentity.ObservedInternalIP = "10.0.0.44" }, ErrNodeIdentityMismatch},
		{"missing identity", func(r *CordonRequest) { r.NodeIdentity.BaselineUID = "" }, ErrNodeIdentityIncomplete},
		{"invalid identity IP", func(r *CordonRequest) { r.NodeIdentity.BaselineInternalIP = "not-an-ip" }, ErrNodeIdentityIncomplete},
		{"VM not healthy", func(r *CordonRequest) { r.VMHealth = "RUNNING_DEGRADED" }, ErrVMNotRunningHealthy},
		{"Node not ready", func(r *CordonRequest) { r.NodeReady = false }, ErrNodeNotReady},
		{"already cordoned", func(r *CordonRequest) { r.NodeSchedulable = false }, ErrNodeNotSchedulable},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validCordonRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Cordon(context.Background(), request)
			if !errors.Is(err, test.want) || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("Cordon() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestDrainRequiresCordonReceiptAndSafePreflightBeforeCallingKubectl(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	for _, test := range []struct {
		name string
		edit func(*DrainRequest)
		want error
	}{
		{"VM not healthy", func(r *DrainRequest) { r.VMHealth = "STOPPED" }, ErrVMNotRunningHealthy},
		{"Node not ready", func(r *DrainRequest) { r.NodeReady = false }, ErrNodeNotReady},
		{"not cordoned", func(r *DrainRequest) { r.NodeCordoned = false }, ErrNodeNotCordoned},
		{"missing cordon receipt", func(r *DrainRequest) { r.CordonReceipt = false }, ErrCordonReceiptRequired},
		{"unsafe disruption", func(r *DrainRequest) { r.DisruptionSafe = false }, ErrDrainNotSafe},
		{"invalid disruption digest", func(r *DrainRequest) { r.DisruptionDigest = "sha256:not-a-digest" }, ErrInvalidDisruptionDigest},
		{"identity replaced", func(r *DrainRequest) { r.NodeIdentity.ObservedUID = "new-uid" }, ErrNodeIdentityMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validDrainRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Drain(context.Background(), request)
			if !errors.Is(err, test.want) || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("Drain() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestUncordonRequiresOriginalSchedulingReceiptsAndFreshRestartHealth(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	for _, test := range []struct {
		name string
		edit func(*UncordonRequest)
		want error
	}{
		{"VM not healthy", func(r *UncordonRequest) { r.VMHealth = "RUNNING_DEGRADED" }, ErrVMNotRunningHealthy},
		{"previously cordoned", func(r *UncordonRequest) { r.PreOperationSchedulable = false }, ErrUncordonNotPermitted},
		{"not currently cordoned", func(r *UncordonRequest) { r.NodeCordoned = false }, ErrNodeNotCordoned},
		{"missing cordon receipt", func(r *UncordonRequest) { r.CordonReceipt = false }, ErrCordonReceiptRequired},
		{"missing drain receipt", func(r *UncordonRequest) { r.DrainReceipt = false }, ErrDrainReceiptRequired},
		{"fresh restart health not verified", func(r *UncordonRequest) { r.FreshRestartHealthVerified = false }, ErrRestartHealthRequired},
		{"Node not ready", func(r *UncordonRequest) { r.NodeReady = false }, ErrRestartHealthRequired},
		{"CNI not healthy", func(r *UncordonRequest) { r.CNIHealthy = false }, ErrRestartHealthRequired},
		{"daemon sets not healthy", func(r *UncordonRequest) { r.CriticalDaemonSetsHealthy = false }, ErrRestartHealthRequired},
		{"same boot ID", func(r *UncordonRequest) { r.BootIDAfter = r.BootIDBefore }, ErrBootIDNotChanged},
		{"missing boot ID", func(r *UncordonRequest) { r.BootIDAfter = "" }, ErrBootIDNotChanged},
		{"identity IP drift", func(r *UncordonRequest) { r.NodeIdentity.ObservedInternalIP = "10.0.0.77" }, ErrNodeIdentityMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validUncordonRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Uncordon(context.Background(), request)
			if !errors.Is(err, test.want) || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("Uncordon() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestCanonicalExecutableKubeconfigAndEnvironmentBoundariesFailClosed(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	linkRoot := canonicalTempDir(t)
	kubectlLink := filepath.Join(linkRoot, "kubectl-link")
	kubeconfigLink := filepath.Join(linkRoot, "config-link")
	workspaceLink := filepath.Join(linkRoot, "workspace-link")
	if err := os.Symlink(kubectl, kubectlLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(kubeconfig, kubeconfigLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixtureWorkspace(kubeconfig), workspaceLink); err != nil {
		t.Fatal(err)
	}
	nonExecutable := filepath.Join(linkRoot, "not-executable")
	if err := os.WriteFile(nonExecutable, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(linkRoot, "oversized.conf")
	if err := os.WriteFile(oversized, make([]byte, maxKubeconfigBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	workspaceFile := filepath.Join(linkRoot, "workspace-file")
	if err := os.WriteFile(workspaceFile, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name string
		edit func(*CordonRequest)
		want error
	}{
		{"relative kubectl", func(r *CordonRequest) { r.KubectlExecutable = "kubectl" }, ErrInvalidKubectlPath},
		{"unclean kubectl", func(r *CordonRequest) { r.KubectlExecutable = filepath.Dir(kubectl) + "/subdir/../kubectl" }, ErrInvalidKubectlPath},
		{"kubectl symlink", func(r *CordonRequest) { r.KubectlExecutable = kubectlLink }, ErrInvalidKubectlPath},
		{"kubectl not executable", func(r *CordonRequest) { r.KubectlExecutable = nonExecutable }, ErrInvalidKubectlPath},
		{"relative kubeconfig", func(r *CordonRequest) { r.Kubeconfig = "admin.conf" }, ErrInvalidKubeconfigPath},
		{"kubeconfig control character", func(r *CordonRequest) { r.Kubeconfig = kubeconfig + "\n--token=attacker" }, ErrInvalidKubeconfigPath},
		{"kubeconfig symlink", func(r *CordonRequest) { r.Kubeconfig = kubeconfigLink }, ErrInvalidKubeconfigPath},
		{"oversized kubeconfig", func(r *CordonRequest) { r.Kubeconfig = oversized }, ErrInvalidKubeconfigPath},
		{"relative workspace", func(r *CordonRequest) { r.Workspace = "workspace" }, ErrInvalidWorkspace},
		{"unclean workspace", func(r *CordonRequest) { r.Workspace = fixtureWorkspace(kubeconfig) + "/nested/.." }, ErrInvalidWorkspace},
		{"workspace control character", func(r *CordonRequest) { r.Workspace = fixtureWorkspace(kubeconfig) + "\nattacker" }, ErrInvalidWorkspace},
		{"workspace symlink", func(r *CordonRequest) { r.Workspace = workspaceLink }, ErrInvalidWorkspace},
		{"workspace regular file", func(r *CordonRequest) { r.Workspace = workspaceFile }, ErrInvalidWorkspace},
		{"PATH environment", func(r *CordonRequest) { r.Environment = Environment{"PATH=/attacker/bin"} }, ErrInvalidEnvironment},
		{"KUBECONFIG environment", func(r *CordonRequest) { r.Environment = Environment{"KUBECONFIG=/attacker"} }, ErrInvalidEnvironment},
		{"proxy environment", func(r *CordonRequest) { r.Environment = Environment{"HTTPS_PROXY=http://attacker"} }, ErrInvalidEnvironment},
		{"duplicate environment", func(r *CordonRequest) { r.Environment = Environment{"HOME=/safe", "HOME=/replacement"} }, ErrInvalidEnvironment},
		{"malformed environment", func(r *CordonRequest) { r.Environment = Environment{"LANG"} }, ErrInvalidEnvironment},
		{"environment control character", func(r *CordonRequest) { r.Environment = Environment{"LANG=C\nmalicious"} }, ErrInvalidEnvironment},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validCordonRequest(kubectl, kubeconfig, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Cordon(context.Background(), request)
			if !errors.Is(err, test.want) || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("Cordon() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestProcessOutcomesNeverDeclareMaintenanceSuccess(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	wantCommand := expectedCommand(kubectl, kubeconfig, []string{"--kubeconfig", kubeconfig, "cordon", "k8s-3"}, validEnvironment())
	tests := []struct {
		name        string
		response    testkit.RunnerResponse
		wantOutcome Outcome
		wantExit    *int
		wantError   error
		started     bool
	}{
		{"nonzero exit", testkit.Respond(runner.Result{Started: true, ExitCode: 23, Stderr: "failed"}, errors.New("exit status 23")), OutcomeExited, integer(23), nil, true},
		{"timeout", testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.DeadlineExceeded), OutcomeTimedOut, nil, context.DeadlineExceeded, true},
		{"cancel", testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.Canceled), OutcomeSignaled, nil, context.Canceled, true},
		{"start failure", testkit.Respond(runner.Result{Started: false, ExitCode: -1}, errors.New("exec format error")), OutcomeStartError, nil, nil, false},
		{"unknown after start", testkit.Respond(runner.Result{Started: true, ExitCode: -1}, errors.New("unknown wait boundary")), OutcomeUnknown, nil, nil, true},
		{"incomplete nil result", testkit.Respond(runner.Result{Started: false, ExitCode: -1}, nil), OutcomeStartError, nil, nil, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner(testkit.Expect(wantCommand, test.response))
			result, err := mustExecutor(t, script).Cordon(context.Background(), validCordonRequest(kubectl, kubeconfig, "k8s-3"))
			if result.Outcome != test.wantOutcome || result.Started != test.started || !reflect.DeepEqual(result.ExitCode, test.wantExit) || !result.RequiresFreshObservation() {
				t.Fatalf("Cordon() = %#v, %v", result, err)
			}
			if test.wantError != nil && !errors.Is(err, test.wantError) {
				t.Fatalf("Cordon() error = %v, want %v", err, test.wantError)
			}
			if test.wantError == nil && err == nil && test.wantOutcome != OutcomeExited {
				t.Fatalf("Cordon() unexpectedly returned nil error for %s", test.wantOutcome)
			}
			script.AssertDone(t)
		})
	}
}

func TestCanceledContextNeverInvokesKubectl(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	script := testkit.NewScriptedRunner()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := mustExecutor(t, script).Cordon(ctx, validCordonRequest(kubectl, kubeconfig, "k8s-3"))
	if !errors.Is(err, context.Canceled) || result.Outcome != OutcomeSignaled || result.Started || script.CallCount() != 0 {
		t.Fatalf("Cordon() = %#v, %v; calls=%d", result, err, script.CallCount())
	}
}

func TestProductTimeoutConstantsAndDrainArgvCannotBeOverridden(t *testing.T) {
	if CordonExecutionTimeout != 2*time.Minute || DrainExecutionTimeout != 10*time.Minute || UncordonExecutionTimeout != 2*time.Minute || DrainArgumentTimeout != "10m" {
		t.Fatalf("product timeouts changed: cordon=%s drain=%s uncordon=%s argument=%q", CordonExecutionTimeout, DrainExecutionTimeout, UncordonExecutionTimeout, DrainArgumentTimeout)
	}
	kubectl, kubeconfig := fixturePaths(t)
	request := validDrainRequest(kubectl, kubeconfig, "k8s-3")
	request.DisruptionDigest = fixtureDigest
	command := expectedCommand(kubectl, kubeconfig, []string{
		"--kubeconfig", kubeconfig, "drain", "k8s-3", "--ignore-daemonsets", "--delete-emptydir-data", "--timeout=10m",
	}, request.Environment)
	script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	if _, err := mustExecutor(t, script).Drain(context.Background(), request); err != nil {
		t.Fatalf("Drain() error = %v", err)
	}
	script.AssertDone(t)
}

func TestExecutorIsRaceSafeForConcurrentClosedCommands(t *testing.T) {
	const calls = 32
	kubectl, kubeconfig := fixturePaths(t)
	request := validCordonRequest(kubectl, kubeconfig, "k8s-3")
	command := expectedCommand(kubectl, kubeconfig, []string{"--kubeconfig", kubeconfig, "cordon", "k8s-3"}, request.Environment)
	responses := make([]testkit.RunnerResponse, calls)
	for index := range responses {
		responses[index] = testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)
	}
	script := testkit.NewScriptedRunner(testkit.Expect(command, responses...))
	executor := mustExecutor(t, script)
	var group sync.WaitGroup
	group.Add(calls)
	for range calls {
		go func() {
			defer group.Done()
			result, err := executor.Cordon(context.Background(), request)
			if err != nil || result.Outcome != OutcomeExited || result.ExitCode == nil || *result.ExitCode != 0 {
				t.Errorf("Cordon() = %#v, %v", result, err)
			}
		}()
	}
	group.Wait()
	if script.CallCount() != calls {
		t.Fatalf("kubectl calls = %d, want %d", script.CallCount(), calls)
	}
	script.AssertDone(t)
}

func fixturePaths(t *testing.T) (string, string) {
	t.Helper()
	directory := canonicalTempDir(t)
	workspace := filepath.Join(directory, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatalf("Mkdir(workspace): %v", err)
	}
	kubectl := filepath.Join(directory, "kubectl")
	if err := os.WriteFile(kubectl, []byte("fixture"), 0o700); err != nil {
		t.Fatalf("WriteFile(kubectl): %v", err)
	}
	kubeconfig := filepath.Join(directory, "admin.conf")
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatalf("WriteFile(kubeconfig): %v", err)
	}
	return kubectl, kubeconfig
}

func validCordonRequest(kubectl, kubeconfig, target string) CordonRequest {
	return CordonRequest{
		Request: Request{
			Target: target, RiskLevel: expectedRisk(target), Topology: validTopology(8), NodeIdentity: validIdentity(target),
			KubectlExecutable: kubectl, Kubeconfig: kubeconfig, Workspace: fixtureWorkspace(kubeconfig), Environment: validEnvironment(),
		},
		VMHealth: StateRunningHealthy, NodeReady: true, NodeSchedulable: true,
	}
}

func fixtureWorkspace(kubeconfig string) string {
	return filepath.Join(filepath.Dir(kubeconfig), "workspace")
}

func validDrainRequest(kubectl, kubeconfig, target string) DrainRequest {
	return DrainRequest{
		Request:          validCordonRequest(kubectl, kubeconfig, target).Request,
		VMHealth:         StateRunningHealthy,
		NodeReady:        true,
		NodeCordoned:     true,
		CordonReceipt:    true,
		DisruptionSafe:   true,
		DisruptionDigest: fixtureDigest,
	}
}

func validNodeRemovalDrainRequest(kubectl, kubeconfig, target string) NodeRemovalDrainRequest {
	return NodeRemovalDrainRequest{
		Request:          validCordonRequest(kubectl, kubeconfig, target).Request,
		VMHealth:         StateRunningHealthy,
		NodeReady:        true,
		NodeSchedulable:  true,
		DisruptionSafe:   true,
		DisruptionDigest: fixtureDigest,
	}
}

func validUncordonRequest(kubectl, kubeconfig, target string) UncordonRequest {
	return UncordonRequest{
		Request:                    validCordonRequest(kubectl, kubeconfig, target).Request,
		VMHealth:                   StateRunningHealthy,
		NodeReady:                  true,
		NodeCordoned:               true,
		CordonReceipt:              true,
		DrainReceipt:               true,
		PreOperationSchedulable:    true,
		FreshRestartHealthVerified: true,
		CNIHealthy:                 true,
		CriticalDaemonSetsHealthy:  true,
		BootIDBefore:               "boot-before-1234",
		BootIDAfter:                "boot-after-5678",
	}
}

func validIdentity(target string) NodeIdentity {
	return NodeIdentity{
		BaselineName:       target,
		BaselineUID:        "uid-" + target,
		BaselineInternalIP: "10.0.0." + target[4:],
		ObservedName:       target,
		ObservedUID:        "uid-" + target,
		ObservedInternalIP: "10.0.0." + target[4:],
	}
}

func validTopology(count int) topology.Binding {
	nodes := make([]topology.Node, 0, count)
	for index := 1; index <= count; index++ {
		role := RoleWorker
		switch index {
		case 1:
			role = topology.RolePrimary
		case 2:
			role = RoleService
		}
		nodes = append(nodes, topology.Node{Name: fmt.Sprintf("k8s-%d", index), Role: role})
	}
	return topology.Binding{InventoryDigest: fixtureDigest, Nodes: nodes}
}

func validEnvironment() Environment {
	return Environment{
		"USER=root",
		"LANG=C.UTF-8",
		"HOME=/var/lib/upmctl",
		"TMPDIR=/tmp",
		"LC_ALL=C.UTF-8",
		"LOGNAME=root",
	}
}

func expectedRisk(target string) string {
	if target == "k8s-2" {
		return RiskR3
	}
	return RiskR2
}

func expectedCommand(kubectl, kubeconfig string, args []string, environment Environment) runner.Command {
	canonicalEnv, err := canonicalEnvironment(environment)
	if err != nil {
		panic(err)
	}
	return runner.Command{
		Executable:                kubectl,
		Args:                      append([]string(nil), args...),
		Dir:                       fixtureWorkspace(kubeconfig),
		Env:                       canonicalEnv,
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            runner.DefaultMutationMaxOutputBytes,
	}
}

func mustExecutor(t *testing.T, commandRunner runner.Runner) *Executor {
	t.Helper()
	executor, err := New(commandRunner)
	if err != nil {
		t.Fatal(err)
	}
	return executor
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func integer(value int) *int { return &value }
