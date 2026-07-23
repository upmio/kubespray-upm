package clustervagrant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
)

func TestExecuteUsesOnlyClosedClusterVagrantCommands(t *testing.T) {
	workspace := canonicalTempDir(t)
	for _, test := range []struct {
		name  string
		phase Phase
		state string
		args  []string
	}{
		{name: "halt", phase: PhaseHalt, state: StateRunningHealthy, args: []string{"halt", "k8s-1"}},
		{name: "start", phase: PhaseStart, state: StateStopped, args: []string{"up", "k8s-1", "--provider=libvirt", "--no-provision"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := validRequest(workspace, test.phase, test.state)
			command := runner.Command{Executable: request.VagrantExecutable, Args: test.args, Dir: workspace, Env: append([]string(nil), request.Environment...), CleanEnv: true, RequireAbsoluteExecutable: true, MaxOutputBytes: runner.DefaultMutationMaxOutputBytes}
			script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if err != nil || !result.SuccessfulExit() {
				t.Fatalf("Execute() = %#v, %v", result, err)
			}
			script.AssertDone(t)
		})
	}
}

func TestRejectedClusterRequestNeverCallsRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{"unsupported action", func(r *Request) { r.Action = "vm.stop" }, ErrUnsupportedAction},
		{"wrong risk", func(r *Request) { r.RiskLevel = "R2" }, ErrUnsupportedRisk},
		{"unknown phase", func(r *Request) { r.Phase = "destroy" }, ErrUnsupportedPhase},
		{"primary injection", func(r *Request) { r.Target = "k8s-1 --force" }, ErrUnsupportedTarget},
		{"outside topology", func(r *Request) { r.Target = "k8s-9" }, ErrUnsupportedTarget},
		{"not topology bound", func(r *Request) { r.TopologyBound = false }, ErrTopologyNotBound},
		{"wrong provider", func(r *Request) { r.Provider = "virtualbox" }, ErrUnsupportedProvider},
		{"missing target", func(r *Request) { r.TargetExists = false }, ErrTargetNotExisting},
		{"halt stopped", func(r *Request) { r.InitialState = StateStopped }, ErrInvalidInitialState},
		{"start running", func(r *Request) { r.Phase = PhaseStart; r.InitialState = StateRunningHealthy }, ErrInvalidInitialState},
		{"changed timeout", func(r *Request) { r.Timeout = HaltExecutionTimeout + time.Second }, ErrInvalidTimeout},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validRequest(workspace, PhaseHalt, StateRunningHealthy)
			test.edit(&request)
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if !errors.Is(err, test.want) || result.Started || result.Outcome != OutcomeStartError || script.CallCount() != 0 {
				t.Fatalf("Execute() = %#v, %v; expected %v with no runner calls", result, err, test.want)
			}
		})
	}
}

func TestClusterExecutorRejectsUnsafeBoundaryAndClassifiesUncertainResult(t *testing.T) {
	workspace := canonicalTempDir(t)
	parent := canonicalTempDir(t)
	link := filepath.Join(parent, "workspace-link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Request){
		"relative executable":   func(r *Request) { r.VagrantExecutable = "vagrant" },
		"symlink workspace":     func(r *Request) { r.Workspace = link },
		"unsafe environment":    func(r *Request) { r.Environment = []string{"PATH=/attacker"} },
		"duplicate environment": func(r *Request) { r.Environment = []string{"HOME=/safe", "HOME=/other"} },
	} {
		t.Run(name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			request := validRequest(workspace, PhaseHalt, StateRunningHealthy)
			edit(&request)
			result, err := mustExecutor(t, script).Execute(context.Background(), request)
			if err == nil || result.Started || script.CallCount() != 0 {
				t.Fatalf("Execute() = %#v, %v", result, err)
			}
		})
	}

	request := validRequest(workspace, PhaseHalt, StateRunningHealthy)
	command := runner.Command{Executable: request.VagrantExecutable, Args: []string{"halt", request.Target}, Dir: workspace, Env: append([]string(nil), request.Environment...), CleanEnv: true, RequireAbsoluteExecutable: true, MaxOutputBytes: runner.DefaultMutationMaxOutputBytes}
	script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: -1}, errors.New("wait state unknown"))))
	result, err := mustExecutor(t, script).Execute(context.Background(), request)
	if err == nil || result.Outcome != OutcomeUnknown || !result.Started {
		t.Fatalf("unknown outcome = %#v, %v", result, err)
	}
	script.AssertDone(t)
}

func validRequest(workspace string, phase Phase, state string) Request {
	return Request{Action: ActionClusterRestart, RiskLevel: RiskR3, Phase: phase, Provider: Provider, Target: "k8s-1", TopologyBound: true, TargetExists: true, InitialState: state, VagrantExecutable: filepath.Join(workspace, "vagrant"), Workspace: workspace, Environment: []string{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system"}, Timeout: timeoutFor(phase)}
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
