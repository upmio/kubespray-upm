package environment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
)

func TestProvisionUsesClosedVagrantCommand(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	ansibleExecutable := executableFile(t, workspace, "ansible-playbook")
	want := runner.Command{
		Executable: executable,
		Args:       []string{"up", "--provider=libvirt", "--no-parallel", "--provision"},
		Dir:        workspace,
		Env:        []string{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system", "UPMCTL_ANSIBLE_PLAYBOOK=" + ansibleExecutable},
		CleanEnv:   true, RequireAbsoluteExecutable: true,
		MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	}
	script := testkit.NewScriptedRunner(testkit.Expect(want, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	e := mustExecutor(t, script)
	baseEnv := Environment{"HOME=/var/lib/upmctl", "LANG=C.UTF-8", "LIBVIRT_DEFAULT_URI=qemu:///system"}
	result, err := e.Provision(context.Background(), executable, ansibleExecutable, workspace, baseEnv)
	if err != nil || !result.SuccessfulExit() {
		t.Fatalf("Provision() = %#v, %v; want successful exit", result, err)
	}
	script.AssertDone(t)
}

func TestProvisionRejectsNonCanonicalAnsibleExecutableBeforeVagrant(t *testing.T) {
	workspace := canonicalDir(t)
	vagrantExecutable := executableFile(t, workspace, "vagrant")
	ansibleExecutable := executableFile(t, workspace, "ansible-playbook")
	ansibleLink := filepath.Join(t.TempDir(), "ansible-playbook")
	if err := os.Symlink(ansibleExecutable, ansibleLink); err != nil {
		t.Fatal(err)
	}
	script := testkit.NewScriptedRunner()
	result, err := mustExecutor(t, script).Provision(context.Background(), vagrantExecutable, ansibleLink, workspace, nil)
	if err == nil || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
		t.Fatalf("Provision() = %#v, %v calls=%d; invalid Ansible executable reached Vagrant", result, err, script.CallCount())
	}
}

func TestDestroyUsesClosedVagrantCommand(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	want := expectedCommand(executable, workspace, []string{"destroy", "-f"})
	script := testkit.NewScriptedRunner(testkit.Expect(want, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	result, err := mustExecutor(t, script).Destroy(context.Background(), executable, workspace, nil)
	if err != nil || !result.SuccessfulExit() {
		t.Fatalf("Destroy() = %#v, %v; want successful exit", result, err)
	}
	script.AssertDone(t)
}

func TestNodeAddAndRemoveUseFixedTailWorkerCommands(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	commands := [][]string{
		{"up", "k8s-6", "--provider=libvirt", "--no-provision"},
		{"destroy", "-f", "k8s-6"},
	}
	script := testkit.NewScriptedRunner(
		testkit.Expect(expectedCommand(executable, workspace, commands[0]), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
		testkit.Expect(expectedCommand(executable, workspace, commands[1]), testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)),
	)
	e := mustExecutor(t, script)
	if result, err := e.AddVM(context.Background(), executable, workspace, "k8s-6", nil); err != nil || !result.SuccessfulExit() {
		t.Fatalf("AddVM() = %#v, %v", result, err)
	}
	if result, err := e.RemoveVM(context.Background(), executable, workspace, "k8s-6", nil); err != nil || !result.SuccessfulExit() {
		t.Fatalf("RemoveVM() = %#v, %v", result, err)
	}
	script.AssertDone(t)
}

func TestKubesprayCommandsUseRepositoryAsCwdAndFixedArguments(t *testing.T) {
	workspace := canonicalDir(t)
	repository := canonicalDir(t)
	executable := executableFile(t, workspace, "ansible-playbook")
	inventory := filepath.Join(workspace, "inventory.ini")
	if err := os.WriteFile(inventory, []byte("[all]\nk8s-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Environment{"HOME=/var/lib/upmctl", "LANG=C.UTF-8"}
	commands := []struct {
		args []string
		call func(*Executor) (Result, error)
	}{
		{args: []string{"playbooks/facts.yml", "-i", inventory, "-b"}, call: func(e *Executor) (Result, error) {
			return e.Facts(context.Background(), executable, workspace, inventory, repository, env)
		}},
		{args: []string{"scale.yml", "-i", inventory, "-b"}, call: func(e *Executor) (Result, error) {
			return e.Scale(context.Background(), executable, workspace, inventory, repository, env)
		}},
		{args: []string{"scale.yml", "-i", inventory, "-b", "-e", `{"kube_owner":"root","cilium_kube_proxy_replacement":true,"kube_proxy_remove":true,"cilium_dns_proxy_enable_transparent_mode":false,"cilium_l2announcements":true,"cilium_loadbalancer_ip_pools":[{"name":"default-lb-pool","ranges":[{"start":"192.168.25.120","stop":"192.168.25.200"}]}]}`}, call: func(e *Executor) (Result, error) {
			return e.ScaleCilium(context.Background(), executable, workspace, inventory, repository, CiliumScaleOptions{KubeProxyReplacement: true, LoadBalancerEnabled: true, PoolName: "default-lb-pool", Start: "192.168.25.120", Stop: "192.168.25.200"}, env)
		}},
		{args: []string{"remove_node.yml", "-i", inventory, "-b", "-e", "node=k8s-6", "-e", "skip_confirmation=true"}, call: func(e *Executor) (Result, error) {
			return e.RemoveNode(context.Background(), executable, workspace, inventory, repository, "k8s-6", env)
		}},
	}
	expectations := make([]testkit.CommandExpectation, 0, len(commands))
	for _, command := range commands {
		expectations = append(expectations, testkit.Expect(runner.Command{
			Executable: executable, Args: command.args, Dir: repository, Env: env,
			CleanEnv: true, RequireAbsoluteExecutable: true,
			MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
		}, testkit.Respond(runner.Result{Started: true, ExitCode: 0}, nil)))
	}
	script := testkit.NewScriptedRunner(expectations...)
	e := mustExecutor(t, script)
	for _, command := range commands {
		result, err := command.call(e)
		if err != nil || !result.SuccessfulExit() {
			t.Fatalf("Kubespray command = %#v, %v", result, err)
		}
	}
	script.AssertDone(t)
}

func TestCiliumScaleRejectsInvalidLoadBalancerOptionsBeforeRunner(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "ansible-playbook")
	inventory := filepath.Join(workspace, "inventory.ini")
	if err := os.WriteFile(inventory, []byte("[all]\nk8s-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := testkit.NewScriptedRunner()
	result, err := mustExecutor(t, script).ScaleCilium(context.Background(), executable, workspace, inventory, workspace, CiliumScaleOptions{
		KubeProxyReplacement: true,
		LoadBalancerEnabled:  true,
		PoolName:             "default-lb-pool",
		Start:                "192.168.25.200",
		Stop:                 "192.168.25.120",
	}, nil)
	if err == nil || result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
		t.Fatalf("ScaleCilium() = %#v, %v calls=%d; invalid range reached runner", result, err, script.CallCount())
	}
}

func TestInvalidEnvironmentInputsNeverReachRunner(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	ansibleExecutable := executableFile(t, workspace, "ansible-playbook")
	outside := canonicalDir(t)
	inventory := filepath.Join(workspace, "inventory.ini")
	if err := os.WriteFile(inventory, []byte("[all]\nk8s-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "workspace-link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	outsideInventory := filepath.Join(outside, "inventory.ini")
	if err := os.WriteFile(outsideInventory, []byte("[all]\nk8s-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		call func(*Executor) (Result, error)
		want error
	}{
		{name: "invalid node add", call: func(e *Executor) (Result, error) {
			return e.AddVM(context.Background(), executable, workspace, "k8s-2", nil)
		}, want: ErrInvalidNode},
		{name: "invalid node remove", call: func(e *Executor) (Result, error) {
			return e.RemoveVM(context.Background(), executable, workspace, "k8s-9", nil)
		}, want: ErrInvalidNode},
		{name: "symlink workspace", call: func(e *Executor) (Result, error) {
			return e.Provision(context.Background(), executable, ansibleExecutable, link, nil)
		}, want: ErrInvalidWorkspace},
		{name: "inventory outside workspace", call: func(e *Executor) (Result, error) {
			return e.Facts(context.Background(), executable, workspace, outsideInventory, outside, nil)
		}, want: ErrInvalidInventory},
		{name: "relative executable", call: func(e *Executor) (Result, error) { return e.Destroy(context.Background(), "vagrant", workspace, nil) }, want: ErrInvalidExecutable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			result, err := test.call(mustExecutor(t, script))
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if result.Outcome != OutcomeStartError || result.Started || script.CallCount() != 0 {
				t.Fatalf("result=%#v calls=%d; invalid input reached runner", result, script.CallCount())
			}
		})
	}
}

func TestExecutionOutcomeClassificationPreservesUnknownAndFailures(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	tests := []struct {
		name     string
		response testkit.RunnerResponse
		want     Outcome
		wantExit *int
	}{
		{name: "nonzero", response: testkit.Respond(runner.Result{Started: true, ExitCode: 17}, errors.New("exit status 17")), want: OutcomeExited, wantExit: intPtr(17)},
		{name: "timeout", response: testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.DeadlineExceeded), want: OutcomeTimedOut},
		{name: "cancel", response: testkit.Respond(runner.Result{Started: true, ExitCode: -1}, context.Canceled), want: OutcomeSignaled},
		{name: "start error", response: testkit.Respond(runner.Result{Started: false, ExitCode: -1}, errors.New("exec format error")), want: OutcomeStartError},
		{name: "unknown", response: testkit.Respond(runner.Result{Started: false, ExitCode: -1}, nil), want: OutcomeUnknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(executable, workspace, []string{"destroy", "-f"}), test.response))
			result, _ := mustExecutor(t, script).Destroy(context.Background(), executable, workspace, nil)
			if result.Outcome != test.want || !reflect.DeepEqual(result.ExitCode, test.wantExit) {
				t.Fatalf("result=%#v, want outcome=%s exit=%v", result, test.want, test.wantExit)
			}
			script.AssertDone(t)
		})
	}
}

func TestContextCancellationNeverStartsCommand(t *testing.T) {
	workspace := canonicalDir(t)
	executable := executableFile(t, workspace, "vagrant")
	ansibleExecutable := executableFile(t, workspace, "ansible-playbook")
	script := testkit.NewScriptedRunner()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := mustExecutor(t, script).Provision(ctx, executable, ansibleExecutable, workspace, nil)
	if !errors.Is(err, context.Canceled) || result.Outcome != OutcomeSignaled || script.CallCount() != 0 {
		t.Fatalf("Provision() = %#v, %v calls=%d; cancelled call reached runner", result, err, script.CallCount())
	}
}

func mustExecutor(t *testing.T, script runner.Runner) *Executor {
	t.Helper()
	e, err := New(script)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func canonicalDir(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(resolved)
}

func executableFile(t *testing.T, directory, name string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func expectedCommand(executable, workspace string, args []string) runner.Command {
	return runner.Command{Executable: executable, Args: args, Dir: workspace, Env: nil, CleanEnv: true, RequireAbsoluteExecutable: true, MaxOutputBytes: runner.DefaultMutationMaxOutputBytes}
}

func intPtr(value int) *int { return &value }
