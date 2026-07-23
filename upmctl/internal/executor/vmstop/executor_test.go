package vmstop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
)

func TestExecuteUsesExactGracefulHaltCommand(t *testing.T) {
	workspace := canonicalTempDir(t)
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(workspace, "k8s-3"),
		testkit.Respond(runner.Result{Started: true, ExitCode: 0, Stdout: "halted\n"}, nil)))
	executor := mustExecutor(t, script)

	result, err := executor.Execute(context.Background(), validRequest(workspace, "k8s-3"))
	if err != nil || !result.SuccessfulExit() || result.Stdout != "halted\n" {
		t.Fatalf("Execute() = %#v, %v", result, err)
	}
	script.AssertDone(t)
}

func TestExecutePermitsRestartHaltForR2OrdinaryWorkerOnly(t *testing.T) {
	workspace := canonicalTempDir(t)
	request := validRequest(workspace, "k8s-3")
	request.Action = ActionVMRestart
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(workspace, "k8s-3"),
		testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))

	result, err := mustExecutor(t, script).Execute(context.Background(), request)
	if err != nil || !result.SuccessfulExit() {
		t.Fatalf("Execute(vm.restart halt) = %#v, %v", result, err)
	}
	script.AssertDone(t)
}

func TestSupportedTargetsHaveFixedRoleAndRisk(t *testing.T) {
	tests := []struct{ target, role, risk string }{
		{"k8s-2", RoleService, RiskR3}, {"k8s-3", RoleWorker, RiskR2},
		{"k8s-4", RoleWorker, RiskR2}, {"k8s-5", RoleWorker, RiskR2},
		{"k8s-6", RoleWorker, RiskR2}, {"k8s-7", RoleWorker, RiskR2},
		{"k8s-8", RoleWorker, RiskR2},
	}
	for _, test := range tests {
		t.Run(test.target, func(t *testing.T) {
			workspace := canonicalTempDir(t)
			request := validRequest(workspace, test.target)
			request.TargetRole, request.RiskLevel = test.role, test.risk
			script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(workspace, test.target),
				testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if err != nil || !result.SuccessfulExit() {
				t.Fatalf("Execute() = %#v, %v", result, err)
			}
			script.AssertDone(t)
		})
	}
}

func TestRejectedCapabilityNeverCallsRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{"wrong action", func(r *Request) { r.Action = "vm.destroy" }, ErrUnsupportedAction},
		{"restart service target", func(r *Request) {
			r.Action, r.Target, r.TargetRole, r.RiskLevel = ActionVMRestart, "k8s-2", RoleService, RiskR3
		}, ErrUnsupportedTarget},
		{"restart worker wrong risk", func(r *Request) { r.Action, r.RiskLevel = ActionVMRestart, RiskR3 }, ErrUnsupportedRisk},
		{"primary node", func(r *Request) { r.Target = "k8s-1" }, ErrUnsupportedTarget},
		{"argument target", func(r *Request) { r.Target = "k8s-3 -f" }, ErrUnsupportedTarget},
		{"worker wrong risk", func(r *Request) { r.RiskLevel = RiskR3 }, ErrUnsupportedRisk},
		{"service wrong risk", func(r *Request) { r.Target = "k8s-2"; r.TargetRole = RoleService }, ErrUnsupportedRisk},
		{"role mismatch", func(r *Request) { r.TargetRole = RoleService }, ErrTargetRoleMismatch},
		{"provider", func(r *Request) { r.Provider = "virtualbox" }, ErrUnsupportedProvider},
		{"missing", func(r *Request) { r.TargetExists = false }, ErrTargetNotExisting},
		{"not healthy", func(r *Request) { r.InitialState = "RUNNING_DEGRADED" }, ErrTargetNotHealthy},
		{"not cordoned", func(r *Request) { r.Cordoned = false }, ErrTargetNotCordoned},
		{"not drained", func(r *Request) { r.WorkloadsDrained = false }, ErrWorkloadsNotDrained},
		{"timeout changed", func(r *Request) { r.Timeout = ExecutionTimeout + time.Second }, ErrInvalidTimeout},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validRequest(workspace, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if !errors.Is(err, test.want) || result.Started || result.Outcome != OutcomeStartError || script.CallCount() != 0 {
				t.Fatalf("Execute() = %#v, %v; want %v and zero calls", result, err, test.want)
			}
		})
	}
}

func TestInvalidFilesystemAndEnvironmentBoundariesFailClosed(t *testing.T) {
	workspace := canonicalTempDir(t)
	parent := canonicalTempDir(t)
	link := filepath.Join(parent, "workspace-link")
	vagrantLink := filepath.Join(parent, "vagrant-link")
	vagrantParentLink := filepath.Join(parent, "vagrant-parent-link")
	nonExecutable := filepath.Join(parent, "not-executable")
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(workspace, "vagrant"), vagrantLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(workspace, vagrantParentLink); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonExecutable, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		edit func(*Request)
	}{
		{"relative executable", func(r *Request) { r.VagrantExecutable = "vagrant" }},
		{"unclean executable", func(r *Request) { r.VagrantExecutable = "/opt/vagrant/../bin/vagrant" }},
		{"missing executable", func(r *Request) { r.VagrantExecutable = filepath.Join(parent, "missing-vagrant") }},
		{"vagrant symlink", func(r *Request) { r.VagrantExecutable = vagrantLink }},
		{"vagrant parent symlink", func(r *Request) { r.VagrantExecutable = filepath.Join(vagrantParentLink, "vagrant") }},
		{"vagrant not executable", func(r *Request) { r.VagrantExecutable = nonExecutable }},
		{"vagrant control character", func(r *Request) { r.VagrantExecutable = filepath.Join(workspace, "vagrant") + "\nattacker" }},
		{"relative workspace", func(r *Request) { r.Workspace = "workspace" }},
		{"symlink workspace", func(r *Request) { r.Workspace = link }},
		{"unsafe environment", func(r *Request) { r.Environment = []string{"PATH=/attacker"} }},
		{"duplicate environment", func(r *Request) { r.Environment = []string{"HOME=/a", "HOME=/b"} }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validRequest(workspace, "k8s-3")
			test.edit(&request)
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if err == nil || result.Started || script.CallCount() != 0 {
				t.Fatalf("Execute() = %#v, %v; expected fail-closed", result, err)
			}
		})
	}
}

func TestOutcomeClassificationRequiresFreshObservation(t *testing.T) {
	workspace := canonicalTempDir(t)
	tests := []struct {
		name     string
		value    runner.Result
		err      error
		want     Outcome
		wantExit *int
	}{
		{"nonzero", runner.Result{Started: true, ExitCode: 9}, errors.New("exit 9"), OutcomeExited, intPointer(9)},
		{"timeout", runner.Result{Started: true, ExitCode: -1}, context.DeadlineExceeded, OutcomeTimedOut, nil},
		{"cancel", runner.Result{Started: true, ExitCode: -1}, context.Canceled, OutcomeSignaled, nil},
		{"start error", runner.Result{Started: false, ExitCode: -1}, errors.New("start"), OutcomeStartError, nil},
		{"unknown", runner.Result{Started: true, ExitCode: -1}, errors.New("wait"), OutcomeUnknown, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(workspace, "k8s-3"), testkit.Respond(test.value, test.err)))
			result, _ := mustExecutor(t, script).Execute(context.Background(), validRequest(workspace, "k8s-3"))
			if result.Outcome != test.want || !reflect.DeepEqual(result.ExitCode, test.wantExit) {
				t.Fatalf("result = %#v, want %s/%v", result, test.want, test.wantExit)
			}
			script.AssertDone(t)
		})
	}
}

func TestCanceledContextNeverCallsRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	script := testkit.NewScriptedRunner()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := mustExecutor(t, script).Execute(ctx, validRequest(workspace, "k8s-3"))
	if !errors.Is(err, context.Canceled) || result.Outcome != OutcomeSignaled || result.Started || script.CallCount() != 0 {
		t.Fatalf("Execute() = %#v, %v; calls=%d", result, err, script.CallCount())
	}
}

func validRequest(workspace, target string) Request {
	return Request{Action: ActionVMStop, RiskLevel: RiskR2, Provider: Provider,
		Target: target, TargetRole: RoleWorker, TargetExists: true,
		InitialState: StateRunningHealthy, Cordoned: true, WorkloadsDrained: true,
		VagrantExecutable: filepath.Join(workspace, "vagrant"), Workspace: workspace,
		Environment: []string{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system"},
		Timeout:     ExecutionTimeout}
}

func expectedCommand(workspace, target string) runner.Command {
	request := validRequest(workspace, target)
	return runner.Command{Executable: request.VagrantExecutable, Args: []string{"halt", target}, Dir: workspace,
		Env: append([]string(nil), request.Environment...), CleanEnv: true,
		RequireAbsoluteExecutable: true, MaxOutputBytes: runner.DefaultMutationMaxOutputBytes}
}

func mustExecutor(t *testing.T, value runner.Runner) *Executor {
	t.Helper()
	executor, err := New(value)
	if err != nil {
		t.Fatal(err)
	}
	return executor
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vagrant"), []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func intPointer(value int) *int { return &value }
