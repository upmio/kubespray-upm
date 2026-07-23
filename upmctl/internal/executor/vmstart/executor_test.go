package vmstart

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

func TestExecuteUsesExactClosedMutationCommand(t *testing.T) {
	workspace := canonicalTempDir(t)
	wantCommand := runner.Command{
		Executable:                "/opt/vagrant/bin/vagrant",
		Args:                      []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"},
		Dir:                       workspace,
		Env:                       []string{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system"},
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            runner.DefaultMutationMaxOutputBytes,
	}
	script := testkit.NewScriptedRunner(testkit.Expect(wantCommand, testkit.Respond(runner.Result{
		Started:         true,
		ExitCode:        0,
		Stdout:          "started\n",
		Stderr:          "warning\n",
		StdoutTruncated: true,
	}, nil)))
	executor := mustExecutor(t, script)

	result, err := executor.Execute(context.Background(), validRequest(workspace))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.SuccessfulExit() || result.Outcome != OutcomeExited || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("Execute() result = %#v, want successful EXITED", result)
	}
	if result.Stdout != "started\n" || result.Stderr != "warning\n" || !result.StdoutTruncated || result.StderrTruncated {
		t.Fatalf("Execute() output evidence = %#v", result)
	}
	script.AssertDone(t)
}

func TestExecuteAllowsOnlyClosedRestartStartBoundary(t *testing.T) {
	workspace := canonicalTempDir(t)
	request := validRequest(workspace)
	request.Action, request.RiskLevel = ActionVMRestart, RiskR2
	command := expectedCommand(workspace)
	script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	executor := mustExecutor(t, script)

	result, err := executor.Execute(context.Background(), request)
	if err != nil || !result.SuccessfulExit() {
		t.Fatalf("Execute(restart start) = %#v, %v", result, err)
	}
	script.AssertDone(t)

	request.RiskLevel = RiskR1
	rejected := testkit.NewScriptedRunner()
	result, err = mustExecutor(t, rejected).Execute(context.Background(), request)
	if !errors.Is(err, ErrUnsupportedRisk) || result.Started || rejected.CallCount() != 0 {
		t.Fatalf("restart R1 result = %#v, %v; calls=%d", result, err, rejected.CallCount())
	}
}

func TestUnsupportedCapabilityNeverCallsRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{name: "wrong action", edit: func(r *Request) { r.Action = "vm.stop" }, want: ErrUnsupportedAction},
		{name: "control plane k8s-1", edit: func(r *Request) { r.Target = "k8s-1" }, want: ErrUnsupportedTarget},
		{name: "service node k8s-2", edit: func(r *Request) { r.Target = "k8s-2" }, want: ErrUnsupportedTarget},
		{name: "argument-shaped target", edit: func(r *Request) { r.Target = "k8s-3 --provision" }, want: ErrUnsupportedTarget},
		{name: "R2", edit: func(r *Request) { r.RiskLevel = "R2" }, want: ErrUnsupportedRisk},
		{name: "non-libvirt provider", edit: func(r *Request) { r.Provider = "virtualbox" }, want: ErrUnsupportedProvider},
		{name: "non-worker role", edit: func(r *Request) { r.TargetRole = "upm-service-worker" }, want: ErrTargetNotWorker},
		{name: "missing target", edit: func(r *Request) { r.TargetExists = false }, want: ErrTargetNotExisting},
		{name: "target not stopped", edit: func(r *Request) { r.InitialState = "RUNNING_HEALTHY" }, want: ErrTargetNotStopped},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			executor := mustExecutor(t, script)
			request := validRequest(workspace)
			test.edit(&request)

			result, err := executor.Execute(context.Background(), request)
			if !errors.Is(err, test.want) {
				t.Fatalf("Execute() error = %v, want %v", err, test.want)
			}
			if result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("result=%#v calls=%d, rejected capability reached runner", result, script.CallCount())
			}
			script.AssertDone(t)
		})
	}
}

func TestSupportedWorkerTargetRangeIsExactlyK8s3ThroughK8s8(t *testing.T) {
	for _, target := range []string{"k8s-3", "k8s-4", "k8s-5", "k8s-6", "k8s-7", "k8s-8"} {
		t.Run(target, func(t *testing.T) {
			workspace := canonicalTempDir(t)
			request := validRequest(workspace)
			request.Target = target
			command := expectedCommand(workspace)
			command.Args[1] = target
			script := testkit.NewScriptedRunner(testkit.Expect(command, testkit.Respond(
				runner.Result{Started: true, ExitCode: 0}, nil,
			)))
			executor := mustExecutor(t, script)

			result, err := executor.Execute(context.Background(), request)
			if err != nil || !result.SuccessfulExit() {
				t.Fatalf("Execute(%s) = %#v, %v", target, result, err)
			}
			script.AssertDone(t)
		})
	}
}

func TestInvalidExecutionBoundaryNeverCallsDelegate(t *testing.T) {
	workspace := canonicalTempDir(t)
	linkParent := canonicalTempDir(t)
	workspaceLink := filepath.Join(linkParent, "workspace-link")
	if err := os.Symlink(workspace, workspaceLink); err != nil {
		t.Fatalf("Symlink(): %v", err)
	}

	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{name: "relative executable", edit: func(r *Request) { r.VagrantExecutable = "vagrant" }, want: ErrInvalidExecutable},
		{name: "unclean executable", edit: func(r *Request) { r.VagrantExecutable = "/opt/vagrant/../bin/vagrant" }, want: ErrInvalidExecutable},
		{name: "relative cwd", edit: func(r *Request) { r.Workspace = "workspace" }, want: ErrInvalidWorkspace},
		{name: "symlink cwd", edit: func(r *Request) { r.Workspace = workspaceLink }, want: ErrInvalidWorkspace},
		{name: "zero timeout", edit: func(r *Request) { r.Timeout = 0 }, want: ErrInvalidTimeout},
		{name: "oversize timeout", edit: func(r *Request) { r.Timeout = MaxExecutionTimeout + time.Nanosecond }, want: ErrInvalidTimeout},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			executor := mustExecutor(t, script)
			request := validRequest(workspace)
			test.edit(&request)

			_, err := executor.Execute(context.Background(), request)
			if !errors.Is(err, test.want) {
				t.Fatalf("Execute() error = %v, want %v", err, test.want)
			}
			if script.CallCount() != 0 {
				t.Fatalf("delegate calls = %d, want 0", script.CallCount())
			}
		})
	}
}

func TestEnvironmentPolicyIsCleanFixedAndRejectsUnsafeKeys(t *testing.T) {
	workspace := canonicalTempDir(t)
	for _, environment := range [][]string{
		{"PATH=/attacker/bin"},
		{"RUBYOPT=-r/attacker"},
		{"HTTPS_PROXY=http://proxy.invalid"},
		{"VAGRANT_CWD=/tmp/attacker"},
		{"HOME=/safe", "HOME=/replacement"},
	} {
		t.Run(environment[0], func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			executor := mustExecutor(t, script)
			request := validRequest(workspace)
			request.Environment = environment

			result, err := executor.Execute(context.Background(), request)
			if err == nil || result.Outcome != OutcomeStartError || result.Started {
				t.Fatalf("Execute() = %#v, %v; want rejected environment", result, err)
			}
			if script.CallCount() != 0 {
				t.Fatalf("delegate calls = %d, unsafe environment reached process runner", script.CallCount())
			}
		})
	}
}

func TestExecuteClassifiesNonzeroTimeoutSignalAndUnknown(t *testing.T) {
	workspace := canonicalTempDir(t)
	command := expectedCommand(workspace)
	tests := []struct {
		name        string
		response    testkit.RunnerResponse
		parent      func() (context.Context, context.CancelFunc)
		want        Outcome
		wantExit    *int
		wantErr     error
		wantStarted bool
	}{
		{
			name: "nonzero exit", response: testkit.Respond(runner.Result{Started: true, ExitCode: 17, Stderr: "failed"}, errors.New("exit status 17")),
			parent: backgroundContext, want: OutcomeExited, wantExit: intPointer(17), wantStarted: true,
		},
		{
			name: "timeout", response: testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.DeadlineExceeded),
			parent: backgroundContext, want: OutcomeTimedOut, wantErr: context.DeadlineExceeded, wantStarted: true,
		},
		{
			name: "signal cancellation", response: testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.Canceled),
			parent: backgroundContext, want: OutcomeSignaled, wantErr: context.Canceled, wantStarted: true,
		},
		{
			name: "start error", response: testkit.Respond(runner.Result{Started: false, ExitCode: -1}, errors.New("exec format error")),
			parent: backgroundContext, want: OutcomeStartError,
		},
		{
			name: "unknown after start", response: testkit.Respond(runner.Result{Started: true, ExitCode: -1}, errors.New("wait state unavailable")),
			parent: backgroundContext, want: OutcomeUnknown, wantStarted: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner(testkit.Expect(command, test.response))
			executor := mustExecutor(t, script)
			ctx, cancel := test.parent()
			defer cancel()

			result, err := executor.Execute(ctx, validRequest(workspace))
			if result.Outcome != test.want || result.Started != test.wantStarted || !equalExitCode(result.ExitCode, test.wantExit) {
				t.Fatalf("Execute() result = %#v, want outcome=%s started=%t exit=%v", result, test.want, test.wantStarted, test.wantExit)
			}
			if test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("Execute() error = %v, want %v", err, test.wantErr)
			}
			if test.wantErr == nil && err == nil && test.want != OutcomeExited {
				t.Fatal("Execute() unexpectedly returned nil error")
			}
			script.AssertDone(t)
		})
	}
}

func TestExecutorTimeoutCancelsBlockedRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	blocker := testkit.NewBlocker()
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(workspace), testkit.RespondAfter(
		blocker,
		runner.Result{Started: true},
		nil,
	)))
	executor := mustExecutor(t, script)
	request := validRequest(workspace)
	request.Timeout = 10 * time.Millisecond

	result, err := executor.Execute(context.Background(), request)
	if !errors.Is(err, context.DeadlineExceeded) || result.Outcome != OutcomeTimedOut || !result.Started || result.ExitCode != nil {
		t.Fatalf("Execute() = %#v, %v; want started timeout", result, err)
	}
	script.AssertDone(t)
}

func TestCanceledContextNeverCallsRunner(t *testing.T) {
	workspace := canonicalTempDir(t)
	script := testkit.NewScriptedRunner()
	executor := mustExecutor(t, script)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := executor.Execute(ctx, validRequest(workspace))
	if !errors.Is(err, context.Canceled) || result.Outcome != OutcomeSignaled || result.Started || script.CallCount() != 0 {
		t.Fatalf("Execute() = %#v, %v; calls=%d", result, err, script.CallCount())
	}
}

func validRequest(workspace string) Request {
	return Request{
		Action:            ActionVMStart,
		RiskLevel:         RiskR1,
		Provider:          Provider,
		Target:            "k8s-3",
		TargetRole:        RoleWorker,
		TargetExists:      true,
		InitialState:      StateStopped,
		VagrantExecutable: "/opt/vagrant/bin/vagrant",
		Workspace:         workspace,
		Environment:       []string{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system"},
		Timeout:           5 * time.Minute,
	}
}

func expectedCommand(workspace string) runner.Command {
	request := validRequest(workspace)
	return runner.Command{
		Executable:                request.VagrantExecutable,
		Args:                      []string{"up", request.Target, "--provider=libvirt", "--no-provision"},
		Dir:                       request.Workspace,
		Env:                       append([]string(nil), request.Environment...),
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            runner.DefaultMutationMaxOutputBytes,
	}
}

func mustExecutor(t *testing.T, commandRunner runner.Runner) *Executor {
	t.Helper()
	executor, err := New(commandRunner)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return executor
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return canonical
}

func intPointer(value int) *int { return &value }

func equalExitCode(left, right *int) bool {
	return reflect.DeepEqual(left, right)
}

func backgroundContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
