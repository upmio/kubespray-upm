package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/app"
	"github.com/upmio/kubespray-upm/upmctl/internal/approval"
	upmdisruption "github.com/upmio/kubespray-upm/upmctl/internal/disruption"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	upminventory "github.com/upmio/kubespray-upm/upmctl/internal/inventory"
	"github.com/upmio/kubespray-upm/upmctl/internal/operation"
	upmplan "github.com/upmio/kubespray-upm/upmctl/internal/plan"
	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/terminal"
	upmtopology "github.com/upmio/kubespray-upm/upmctl/internal/topology"
	"github.com/upmio/kubespray-upm/upmctl/internal/vm"
)

type noOpRunner struct{}

func (noOpRunner) Run(context.Context, runner.Command) (runner.Result, error) {
	return runner.Result{}, nil
}

type cliCountingRunner struct {
	calls int
}

func (r *cliCountingRunner) Run(context.Context, runner.Command) (runner.Result, error) {
	r.calls++
	return runner.Result{}, nil
}

type cliPlanRunner struct {
	results    map[string]runner.Result
	commands   []runner.Command
	unexpected []runner.Command
}

func (r *cliPlanRunner) Run(_ context.Context, command runner.Command) (runner.Result, error) {
	r.commands = append(r.commands, command)
	key := command.Executable + " " + fmt.Sprint(command.Args)
	result, ok := r.results[key]
	if !ok {
		r.unexpected = append(r.unexpected, command)
		return runner.Result{}, fmt.Errorf("unexpected or non-read-only command: %s", key)
	}
	if result.ExitCode == 0 && !result.Started {
		result.Started = true
	}
	return result, nil
}

func TestVersionJSON(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)
	command.now = func() time.Time { return time.Date(2026, 7, 17, 1, 2, 3, 0, time.UTC) }

	exitCode := command.Run([]string{"version", "--output", "json", "--request-id", "req-test"})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if envelope["kind"] != "Version" || envelope["requestId"] != "req-test" {
		t.Fatalf("unexpected envelope: %#v", envelope)
	}
}

func TestRuntimeLogPreservesJSONStdoutAndRecordsLifecycle(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "upmctl.jsonl")
	command := New(app.New(noOpRunner{}), &stdout, &stderr)
	command.now = func() time.Time { return time.Date(2026, 7, 17, 1, 2, 3, 0, time.UTC) }

	exitCode := command.Run([]string{"version", "--output", "json", "--request-id", "req-logged", "--log-file", logPath})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not one clean JSON document: %v; stdout=%q", err, stdout.String())
	}
	contents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(contents)), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2: %q", len(lines), contents)
	}
	for _, line := range lines {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("invalid JSONL event %q: %v", line, err)
		}
		if event["requestId"] != "req-logged" || event["command"] != "version" {
			t.Fatalf("event = %#v", event)
		}
	}
	if !strings.Contains(lines[0], `"event":"start"`) || !strings.Contains(lines[1], `"event":"complete"`) || !strings.Contains(lines[1], `"exitCode":0`) {
		t.Fatalf("unexpected lifecycle: %q", contents)
	}
}

func TestRuntimeLogErrorDoesNotRecordArgumentsOrApprovalSecrets(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	logPath := filepath.Join(t.TempDir(), "upmctl.jsonl")
	command := New(app.New(noOpRunner{}), &stdout, &stderr)
	planID := "plan-" + strings.Repeat("0", 64)

	exitCode := command.Run([]string{"approval", "grant", "--plan-id", planID, "--reason", "never-log-this-reason", "--output", "json", "--request-id", "req-secret", "--log-file", logPath})
	if exitCode != 2 {
		t.Fatalf("Run() exit code = %d, want 2; stderr=%s", exitCode, stderr.String())
	}
	contents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"never-log-this-reason", planID, "--reason", "Approval", "challenge"} {
		if bytes.Contains(contents, []byte(forbidden)) {
			t.Fatalf("runtime log contains sensitive/argument value %q: %s", forbidden, contents)
		}
	}
	if !bytes.Contains(contents, []byte(`"command":"approval grant"`)) || !bytes.Contains(contents, []byte(`"event":"error"`)) || !bytes.Contains(contents, []byte(`"errorCode":"UPMCTL_USAGE"`)) {
		t.Fatalf("runtime log = %s", contents)
	}
}

func TestRuntimeLogRejectsSymlinkWithoutRunningCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	directory := t.TempDir()
	target := filepath.Join(directory, "target.log")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "upmctl.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"version", "--output", "json", "--log-file", link})
	if exitCode != 70 {
		t.Fatalf("Run() exit code = %d, want 70", exitCode)
	}
	if stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_LOG_OPEN_FAILED")) {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestCanonicalCommandNeverCopiesUnknownAction(t *testing.T) {
	for _, args := range [][]string{
		{"plan", "vm", "customer-secret"},
		{"approval", "customer-secret"},
		{"customer-secret"},
	} {
		if got := canonicalCommand(args); got != "unknown" {
			t.Fatalf("canonicalCommand(%q) = %q, want unknown", args, got)
		}
	}
	if got := canonicalCommand([]string{"plan", "vm", "start", "--node", "customer-secret"}); got != "plan vm start" {
		t.Fatalf("known command = %q", got)
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{args: []string{"plan", "vm", "stop", "--node", "customer-secret"}, want: "plan vm stop"},
		{args: []string{"plan", "vm", "restart", "--node", "customer-secret"}, want: "plan vm restart"},
		{args: []string{"plan", "node", "recover-add", "--operation-id", "operation-secret"}, want: "plan node recover-add"},
		{args: []string{"plan", "node", "recover-remove", "--operation-id", "operation-secret"}, want: "plan node recover-remove"},
	} {
		if got := canonicalCommand(test.args); got != test.want {
			t.Fatalf("canonicalCommand(%q) = %q, want %q", test.args, got, test.want)
		}
	}
	if got := canonicalCommand([]string{"help", "approval"}); got != "help approval" {
		t.Fatalf("help command = %q", got)
	}
}

func TestCapabilitiesJSONWithoutEnvironment(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"capabilities", "--output", "json", "--request-id", "req-capabilities"})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if envelope["kind"] != "Capabilities" {
		t.Fatalf("kind = %v, want Capabilities", envelope["kind"])
	}
}

func TestHelpCommandsAreStableOfflinePlainText(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "help", args: []string{"help"}, want: rootHelp},
		{name: "long flag", args: []string{"--help"}, want: rootHelp},
		{name: "short flag", args: []string{"-h"}, want: rootHelp},
		{name: "approval", args: []string{"help", "approval"}, want: approvalHelp},
		{name: "apply", args: []string{"help", "apply"}, want: applyHelp},
		{name: "operation", args: []string{"help", "operation"}, want: operationHelp},
		{name: "plan", args: []string{"help", "plan"}, want: planHelp},
		{name: "vm", args: []string{"help", "vm"}, want: vmHelp},
		{name: "environment", args: []string{"help", "environment"}, want: environmentHelp},
		{name: "output remains text", args: []string{"help", "plan", "--output", "json"}, want: planHelp},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			runner := &cliCountingRunner{}
			ttyCalls := 0
			var stdout bytes.Buffer
			var stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			command.cwd = workspace
			command.openTTY = func() (terminal.HumanTerminal, error) {
				ttyCalls++
				return nil, errors.New("help must not open a TTY")
			}

			if code := command.Run(test.args); code != 0 {
				t.Fatalf("Run() exit code = %d, stderr = %s", code, stderr.String())
			}
			if stdout.String() != test.want {
				t.Fatalf("stdout differs from stable help contract\nwant:\n%s\ngot:\n%s", test.want, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
			if runner.calls != 0 {
				t.Fatalf("help invoked environment runner %d times", runner.calls)
			}
			if ttyCalls != 0 {
				t.Fatalf("help opened the controlling TTY %d times", ttyCalls)
			}
			entries, err := os.ReadDir(workspace)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("help created workspace state: %v", entries)
			}
		})
	}
}

func TestHelpOnlyWritesExplicitRuntimeLog(t *testing.T) {
	workspace := cliRealTempDir(t)
	logDirectory := t.TempDir()
	logPath := filepath.Join(logDirectory, "runtime.jsonl")
	runner := &cliCountingRunner{}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(runner), &stdout, &stderr)
	command.cwd = workspace
	command.now = func() time.Time { return time.Date(2026, 7, 17, 1, 2, 3, 0, time.UTC) }

	if code := command.Run([]string{"help", "approval", "--log-file", logPath, "--request-id", "req-help"}); code != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", code, stderr.String())
	}
	if stdout.String() != approvalHelp || stderr.Len() != 0 || runner.calls != 0 {
		t.Fatalf("stdout=%q stderr=%q runner calls=%d", stdout.String(), stderr.String(), runner.calls)
	}
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("help created workspace state: %v", entries)
	}
	contents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(contents, []byte(`"command":"help approval"`)) || !bytes.Contains(contents, []byte(`"event":"complete"`)) {
		t.Fatalf("runtime log = %s", contents)
	}
}

func TestHelpRejectsUnknownTopicWithoutEnvironmentAccess(t *testing.T) {
	runner := &cliCountingRunner{}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(runner), &stdout, &stderr)

	if code := command.Run([]string{"help", "cluster"}); code != 2 {
		t.Fatalf("Run() exit code = %d, want 2", code)
	}
	if stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) || runner.calls != 0 {
		t.Fatalf("stdout=%q stderr=%q runner calls=%d", stdout.String(), stderr.String(), runner.calls)
	}
}

func TestTimeoutMustBePositive(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"version", "--timeout=-1s", "--output=json"})
	if exitCode != 2 {
		t.Fatalf("Run() exit code = %d, want 2", exitCode)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestClusterPlanRequiresManagedEnvironmentBeforeObservation(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"plan", "cluster", "stop", "--output", "json"})
	if exitCode != 3 {
		t.Fatalf("Run() exit code = %d, want 3", exitCode)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_WORKSPACE_UNTRUSTED")) || bytes.Contains(stderr.Bytes(), []byte("UPMCTL_NOT_IMPLEMENTED")) {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestPlanVMLifecycleCommandsRouteOnlyToPlanning(t *testing.T) {
	workspace := makeLegacyWorkspace(t)
	for _, action := range []string{"stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)

			code := command.Run([]string{"plan", "vm", action, "--node", "k8s-3", "--workspace", workspace, "--output", "json"})
			if code != 3 || stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_WORKSPACE_UNTRUSTED")) {
				t.Fatalf("Run(plan vm %s) exit=%d stdout=%s stderr=%s", action, code, stdout.String(), stderr.String())
			}
			if runner.calls != 0 {
				t.Fatalf("Run(plan vm %s) invoked %d external commands", action, runner.calls)
			}
			for _, path := range []string{"approvals", "admissions", "operations", "locks"} {
				if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", path)); !os.IsNotExist(err) {
					t.Fatalf("Run(plan vm %s) created %s state: %v", action, path, err)
				}
			}
		})
	}
}

func TestPlanVMLifecycleJSONReturnsBlockedPlanWithoutMutation(t *testing.T) {
	for _, action := range []string{"stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			workspace, kubeconfig := makeManagedPlanWorkspace(t)
			writeCLIInvalidM1Inventory(t, workspace)
			before := snapshotCLITree(t, workspace)
			commandRunner := newCLIPlanRunner(kubeconfig)
			// Keep the stop target out of the stop-NOOP branch so both actions
			// exercise the blocked planning result produced by the unsupported
			// inventory topology below.
			commandRunner.results["vagrant [status --machine-readable]"] = runner.Result{Stdout: "1,k8s-1,state,running\n2,k8s-2,state,running\n3,k8s-3,state,running\n"}
			var stdout, stderr bytes.Buffer
			command := New(app.New(commandRunner), &stdout, &stderr)
			command.now = func() time.Time { return time.Date(2026, 7, 20, 4, 5, 6, 0, time.UTC) }

			code := command.Run([]string{"plan", "vm", action, "--node", "k8s-3", "--workspace", workspace, "--output", "json", "--request-id", "req-m1-plan-only"})
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("Run(plan vm %s) exit=%d stdout=%s stderr=%s", action, code, stdout.String(), stderr.String())
			}
			var envelope struct {
				Kind      string `json:"kind"`
				RequestID string `json:"requestId"`
				Data      struct {
					Action string `json:"action"`
					Target struct {
						Name string `json:"name"`
					} `json:"target"`
					Disposition string `json:"disposition"`
					RiskLevel   string `json:"riskLevel"`
					PlanID      string `json:"planId"`
					PlanDigest  string `json:"planDigest"`
				} `json:"data"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
				t.Fatalf("Plan output is not JSON: %v\n%s", err, stdout.String())
			}
			if envelope.Kind != "Plan" || envelope.RequestID != "req-m1-plan-only" ||
				envelope.Data.Action != "vm."+action || envelope.Data.Target.Name != "k8s-3" ||
				envelope.Data.Disposition != "BLOCKED" || envelope.Data.RiskLevel != "R0" ||
				envelope.Data.PlanID == "" || envelope.Data.PlanDigest == "" {
				t.Fatalf("unexpected M1 planning result: %#v", envelope)
			}
			if len(commandRunner.unexpected) != 0 {
				t.Fatalf("runner received unexpected commands: %#v", commandRunner.unexpected)
			}
			assertCLIReadOnlyCommands(t, commandRunner.commands)
			if after := snapshotCLITree(t, workspace); !reflect.DeepEqual(before, after) {
				t.Fatalf("plan vm %s changed workspace\nbefore: %#v\nafter:  %#v", action, before, after)
			}
			for _, path := range []string{"plans", "approvals", "admissions", "operations", "locks"} {
				if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", path)); !os.IsNotExist(err) {
					t.Fatalf("plan vm %s created %s state: %v", action, path, err)
				}
			}
		})
	}
}

func TestApprovalGrantDoesNotActionGateExecutableLifecyclePlanBeforeTTY(t *testing.T) {
	for _, action := range []string{upmplan.ActionVMStop, upmplan.ActionVMRestart} {
		t.Run(action, func(t *testing.T) {
			workspace, _ := makeManagedPlanWorkspace(t)
			createdAt := time.Date(2026, 7, 20, 4, 5, 6, 0, time.UTC)
			candidate := newCLILifecyclePlan(t, action, createdAt)
			if _, err := upmplan.NewStore(workspace).Save(candidate); err != nil {
				t.Fatalf("save lifecycle Plan: %v", err)
			}
			before := snapshotCLITree(t, workspace)
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			command.now = func() time.Time { return createdAt.Add(time.Minute) }
			ttyCalls := 0
			command.openTTY = func() (terminal.HumanTerminal, error) {
				ttyCalls++
				return nil, errors.New("no controlling tty")
			}

			code := command.Run([]string{"approval", "grant", "--plan-id", candidate.PlanID, "--workspace", workspace, "--output", "json"})
			if code != 3 || stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_HUMAN_TTY_REQUIRED")) || bytes.Contains(stderr.Bytes(), []byte("UPMCTL_PLAN_ONLY_CAPABILITY")) {
				t.Fatalf("approval grant exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
			}
			if ttyCalls != 1 || runner.calls != 0 {
				t.Fatalf("approval grant TTY=%d commands=%d before human-presence boundary", ttyCalls, runner.calls)
			}
			if after := snapshotCLITree(t, workspace); !reflect.DeepEqual(before, after) {
				t.Fatalf("approval grant changed workspace before human presence\nbefore: %#v\nafter:  %#v", before, after)
			}
			for _, path := range []string{"approvals", "admissions", "operations", "locks"} {
				if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", path)); !os.IsNotExist(err) {
					t.Fatalf("approval grant created %s state: %v", path, err)
				}
			}
		})
	}
}

func TestClusterApprovalThroughTTYFailsClosedWithoutMutationEnvironment(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	if err := os.WriteFile(filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory"), []byte(cliClusterInventory()), 0o600); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 7, 22, 3, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer
	plannerRunner := newCLIClusterRunner(kubeconfig)
	command := New(app.New(plannerRunner), &stdout, &stderr)
	command.now = func() time.Time { return base }
	if code := command.Run([]string{"plan", "cluster", "stop", "--workspace", workspace, "--output", "json", "--request-id", "req-cluster-plan"}); code != 0 {
		t.Fatalf("plan cluster stop exit=%d stderr=%s", code, stderr.String())
	}
	var planEnvelope struct {
		Data struct {
			PlanID string `json:"planId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &planEnvelope); err != nil || planEnvelope.Data.PlanID == "" {
		t.Fatalf("cluster plan output=%s err=%v", stdout.String(), err)
	}
	assertCLIReadOnlyCommands(t, plannerRunner.commands)

	stdout.Reset()
	stderr.Reset()
	grantRunner := newCLIClusterRunner(kubeconfig)
	command = New(app.New(grantRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(time.Minute) }
	command.openTTY = func() (terminal.HumanTerminal, error) {
		return terminal.New(strings.NewReader("approved cluster window\nCONFIRM-CLUSTER-R3\n"), &bytes.Buffer{}), nil
	}
	command.challenge = func() (string, error) { return "CONFIRM-CLUSTER-R3", nil }
	if code := command.Run([]string{"approval", "grant", "--plan-id", planEnvelope.Data.PlanID, "--workspace", workspace, "--output", "json", "--request-id", "req-cluster-grant"}); code != 0 {
		t.Fatalf("cluster approval grant exit=%d stderr=%s", code, stderr.String())
	}
	assertCLIReadOnlyCommands(t, grantRunner.commands)

	stdout.Reset()
	stderr.Reset()
	applyRunner := newCLIClusterRunner(kubeconfig)
	command = New(app.New(applyRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(2 * time.Minute) }
	if code := command.Run([]string{"apply", "--plan-id", planEnvelope.Data.PlanID, "--workspace", workspace, "--output", "json", "--request-id", "req-cluster-apply"}); code != 4 || !bytes.Contains(stdout.Bytes(), []byte("MUTATION_ENVIRONMENT_INVALID")) {
		t.Fatalf("cluster apply exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	assertCLIReadOnlyCommands(t, applyRunner.commands)
	if len(applyRunner.unexpected) != 0 {
		t.Fatalf("cluster Apply runner received unexpected commands: %#v", applyRunner.unexpected)
	}
	for _, path := range []string{"locks", "operations", "admissions"} {
		if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", path)); err != nil {
			t.Fatalf("cluster Apply did not create %s admission state: %v", path, err)
		}
	}
}

func TestPhase3aLifecycleHelpStatesExecutionBoundary(t *testing.T) {
	for _, test := range []struct {
		args []string
		want []string
	}{
		{
			args: []string{"help"},
			want: []string{
				"Phase 3a; M1 Worker VM lifecycle", "vm.stop and vm.restart are R2", "k8s-1 and k8s-2 lifecycle Plans cannot be",
			},
		},
		{
			args: []string{"help", "plan"},
			want: []string{
				"upmctl plan vm stop --node k8s-N", "upmctl plan vm restart --node k8s-N",
				"R2 safety-assessed lifecycle Plan", "R3 add, R2 remove", "can subsequently enter",
			},
		},
		{
			args: []string{"help", "approval"},
			want: []string{"R2 vm.stop/vm.restart for ordinary Workers k8s-3 through", "k8s-1 and k8s-2 lifecycle Plans cannot be approved"},
		},
		{
			args: []string{"help", "apply"},
			want: []string{"cordon -> drain -> halt", "R3 node add is exactly", "storage precondition", "Complete structured Guest evidence", "k8s-1 and k8s-2 lifecycle Plans are rejected"},
		},
		{
			args: []string{"help", "operation"},
			want: []string{"M1 durable Operation controls and action-specific recovery", "vm.stop/vm.restart, node,", "Fixed cluster start/stop/restart Operations use their durable per-step receipt"},
		},
	} {
		t.Run(strings.Join(test.args, "_"), func(t *testing.T) {
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			if code := command.Run(test.args); code != 0 {
				t.Fatalf("Run(%q) exit=%d stderr=%s", test.args, code, stderr.String())
			}
			for _, want := range test.want {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("help %q does not contain %q:\n%s", test.args, want, stdout.String())
				}
			}
			if stderr.Len() != 0 || runner.calls != 0 {
				t.Fatalf("help %q stderr=%s runner calls=%d", test.args, stderr.String(), runner.calls)
			}
		})
	}
}

func TestApplyRoutesValidPlanIDToApplicationService(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	runner := &cliCountingRunner{}
	command := New(app.New(runner), &stdout, &stderr)
	planID := "plan-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	exitCode := command.Run([]string{"apply", "--plan-id", planID, "--output", "json"})
	if exitCode != 3 {
		t.Fatalf("Run() exit code = %d, want 3", exitCode)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_WORKSPACE_NOT_FOUND")) || bytes.Contains(stderr.Bytes(), []byte("UPMCTL_NOT_IMPLEMENTED")) {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if runner.calls != 0 {
		t.Fatalf("Apply without a workspace invoked %d external commands", runner.calls)
	}
}

func TestApplyRejectsAllExecutionOverridesBeforeApplicationAccess(t *testing.T) {
	planID := "plan-" + strings.Repeat("a", 64)
	for _, extra := range [][]string{
		{"--node", "k8s-3"},
		{"--provider", "libvirt"},
		{"--force"},
		{"--provision"},
		{"--reason", "unsafe"},
		{"--challenge", "unsafe"},
		{"--", "up", "k8s-3"},
	} {
		t.Run(strings.Join(extra, "_"), func(t *testing.T) {
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			args := append([]string{"apply", "--plan-id", planID}, extra...)
			if code := command.Run(append(args, "--output", "json")); code != 2 {
				t.Fatalf("Run(%q) exit = %d, stderr = %s", args, code, stderr.String())
			}
			if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) || runner.calls != 0 {
				t.Fatalf("Run(%q) stdout=%q stderr=%q runner calls=%d", args, stdout.String(), stderr.String(), runner.calls)
			}
		})
	}
}

func TestApplyResultEnvelopeAndExitCodes(t *testing.T) {
	result := app.ApplyResult{
		APIVersion: "upmctl.upm.io/v1alpha1", Kind: "ApplyResult",
		RequestID: "req-apply-result", RequestedAt: "2026-07-20T00:00:00Z", Disposition: "CREATED",
		Operation: operation.Inspection{Operation: operation.Operation{OperationID: "operation-" + strings.Repeat("a", 64), PlanBinding: operation.PlanBinding{PlanID: "plan-" + strings.Repeat("b", 64)}, Action: "vm.start", Target: operation.Target{Name: "k8s-3"}}, Status: "SUCCEEDED"},
	}
	var stdout, stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)
	opts := options{format: "json", requestID: result.RequestID, result: &runResult{}}
	if code := command.writeSuccess(opts, "ApplyResult", result, textApplyResult); code != 0 {
		t.Fatalf("writeSuccess() = %d", code)
	}
	var envelope struct {
		Kind string          `json:"kind"`
		Data app.ApplyResult `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("ApplyResult output is not JSON: %v; output=%s", err, stdout.String())
	}
	if envelope.Kind != "ApplyResult" || envelope.Data.Operation.Status != "SUCCEEDED" {
		t.Fatalf("ApplyResult envelope = %#v", envelope)
	}

	for _, test := range []struct {
		disposition string
		status      string
		want        int
	}{
		{"CREATED", "SUCCEEDED", 0}, {"CREATED", "BLOCKED", 3}, {"CREATED", "FAILED", 4},
		{"CREATED", "PARTIAL", 5}, {"CREATED", "INTERRUPTED", 6}, {"CREATED", "RUNNING", 6},
		{"REUSED_TERMINAL", "FAILED", 0}, {"IN_PROGRESS", "RUNNING", 0}, {"UNKNOWN", "SUCCEEDED", 70},
	} {
		result.Disposition, result.Operation.Status = test.disposition, test.status
		if got := applyExitCode(result); got != test.want {
			t.Fatalf("applyExitCode(%s, %s) = %d, want %d", test.disposition, test.status, got, test.want)
		}
	}
}

func TestOperationInspectionEnvelopeKind(t *testing.T) {
	inspection := operation.Inspection{
		APIVersion: "upmctl.upm.io/v1alpha1", Kind: "OperationInspection",
		Operation: operation.Operation{
			OperationID: "operation-" + strings.Repeat("a", 64),
			PlanBinding: operation.PlanBinding{PlanID: "plan-" + strings.Repeat("b", 64)},
			Action:      "vm.start", Target: operation.Target{Name: "k8s-3"},
		},
		Status: "RUNNING", Journal: operation.JournalProjection{Integrity: "VALID"},
	}
	var stdout, stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)
	opts := options{format: "json", requestID: "req-operation-get", result: &runResult{}}
	if code := command.writeSuccess(opts, "OperationInspection", inspection, textOperationInspection); code != 0 {
		t.Fatalf("writeSuccess() = %d", code)
	}
	var envelope struct {
		Kind string `json:"kind"`
		Data struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("OperationInspection output is not JSON: %v; output=%s", err, stdout.String())
	}
	if envelope.Kind != "OperationInspection" || envelope.Data.Status != "RUNNING" {
		t.Fatalf("OperationInspection envelope = %#v", envelope)
	}
}

func TestOperationInspectionTextShowsRecoveryAvailabilityAndNextAction(t *testing.T) {
	operationID := "operation-" + strings.Repeat("a", 64)
	base := operation.Inspection{
		Operation: operation.Operation{
			OperationID: operationID,
			PlanBinding: operation.PlanBinding{PlanID: "plan-" + strings.Repeat("b", 64)},
			Action:      "vm.start", Target: operation.Target{Name: "k8s-3"},
		},
		Status: "RUNNING", Journal: operation.JournalProjection{Integrity: "VALID"},
	}
	for _, test := range []struct {
		name     string
		recovery operation.RecoveryProjection
		want     string
		notWant  string
	}{
		{name: "resume", recovery: operation.RecoveryProjection{ResumeAvailable: true}, want: "Next action:   upmctl operation resume " + operationID, notWant: "operation cancel"},
		{name: "cancel", recovery: operation.RecoveryProjection{CancelAvailable: true}, want: "Next action:   upmctl operation cancel " + operationID, notWant: "operation resume"},
		{name: "terminal", recovery: operation.RecoveryProjection{}, want: "Resume:       false\nCancel:       false", notWant: "Next action:"},
	} {
		t.Run(test.name, func(t *testing.T) {
			inspection := base
			inspection.Recovery = test.recovery
			var output bytes.Buffer
			if err := textOperationInspection(&output, inspection); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), test.want) || strings.Contains(output.String(), test.notWant) {
				t.Fatalf("text output = %q, want %q and not %q", output.String(), test.want, test.notWant)
			}
		})
	}
}

func TestOperationInspectionTextShowsLatestSafeCommandFailureSummary(t *testing.T) {
	inspection := operation.Inspection{
		Operation: operation.Operation{
			OperationID: "operation-" + strings.Repeat("a", 64),
			PlanBinding: operation.PlanBinding{PlanID: "plan-" + strings.Repeat("b", 64)},
			Action:      "cluster.deploy", Target: operation.Target{Name: "cluster"},
		},
		Status: "FAILED",
		Journal: operation.JournalProjection{Integrity: "VALID", Entries: []operation.JournalEntry{
			{Payload: operation.CommandCompleted{Type: operation.PayloadCommandCompleted, StepID: "environment-01", Outcome: "EXITED", FailureSummary: &operation.FailureSummary{Code: operation.FailureSummaryCodeCommandExitNonzero, Message: "unable to connect to libvirt daemon"}}},
		}},
	}
	var output bytes.Buffer
	if err := textOperationInspection(&output, inspection); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Command error: COMMAND_EXIT_NONZERO\nDiagnostic:    unable to connect to libvirt daemon") {
		t.Fatalf("text output did not include safe command summary: %q", output.String())
	}
}

func TestOperationGetValidatesIDAndReadsOffline(t *testing.T) {
	workspace, _ := makeManagedPlanWorkspace(t)
	before := snapshotCLITree(t, workspace)
	for _, id := range []string{"bad", "operation-" + strings.Repeat("A", 64), "../operation-" + strings.Repeat("a", 64)} {
		runner := &cliCountingRunner{}
		var stdout, stderr bytes.Buffer
		command := New(app.New(runner), &stdout, &stderr)
		if code := command.Run([]string{"operation", "get", id, "--workspace", workspace, "--output", "json"}); code != 2 {
			t.Fatalf("operation get %q exit = %d, stderr = %s", id, code, stderr.String())
		}
		if runner.calls != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) {
			t.Fatalf("operation get %q runner=%d stderr=%s", id, runner.calls, stderr.String())
		}
	}

	runner := &cliCountingRunner{}
	var stdout, stderr bytes.Buffer
	command := New(app.New(runner), &stdout, &stderr)
	operationID := "operation-" + strings.Repeat("a", 64)
	if code := command.Run([]string{"operation", "get", operationID, "--workspace", workspace, "--output", "json"}); code != 3 {
		t.Fatalf("missing operation exit = %d, stderr = %s", code, stderr.String())
	}
	if runner.calls != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_OPERATION_NOT_FOUND")) {
		t.Fatalf("missing operation runner=%d stdout=%s stderr=%s", runner.calls, stdout.String(), stderr.String())
	}
	if after := snapshotCLITree(t, workspace); !reflect.DeepEqual(before, after) {
		t.Fatalf("operation get changed workspace\nbefore: %#v\nafter: %#v", before, after)
	}
}

func TestOperationControlExitCode(t *testing.T) {
	for _, test := range []struct {
		status string
		want   int
	}{
		{status: "SUCCEEDED", want: 0},
		{status: "CANCELLED", want: 0},
		{status: "BLOCKED", want: 0},
		{status: "FAILED", want: 0},
		{status: "PARTIAL", want: 5},
		{status: "INTERRUPTED", want: 6},
		{status: "CREATED", want: 6},
		{status: "RUNNING", want: 6},
		{status: "UNKNOWN", want: 70},
	} {
		t.Run(test.status, func(t *testing.T) {
			if got := operationControlExitCode(operation.Inspection{Status: test.status}); got != test.want {
				t.Fatalf("operationControlExitCode(%q) = %d, want %d", test.status, got, test.want)
			}
		})
	}
}

func TestOperationCommandsRequireExactlyOneStrictID(t *testing.T) {
	validID := "operation-" + strings.Repeat("d", 64)
	for _, args := range [][]string{
		{"operation", "get"},
		{"operation", "get", validID, "extra"},
		{"operation", "cancel", "bad"},
		{"operation", "resume", validID, "extra"},
	} {
		var stdout, stderr bytes.Buffer
		command := New(app.New(noOpRunner{}), &stdout, &stderr)
		if code := command.Run(append(args, "--output", "json")); code != 2 {
			t.Fatalf("Run(%q) exit = %d, stderr = %s", args, code, stderr.String())
		}
		if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) {
			t.Fatalf("Run(%q) stderr = %s", args, stderr.String())
		}
	}
}

func TestPlanVMStartRequiresManagedWorkspace(t *testing.T) {
	workspace := makeLegacyWorkspace(t)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace})
	if exitCode != 3 {
		t.Fatalf("Run() exit code = %d, want 3", exitCode)
	}
	if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_WORKSPACE_UNTRUSTED")) {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(workspace, ".upmctl", "plans")); !os.IsNotExist(err) {
		t.Fatalf("legacy workspace unexpectedly gained a plan store: %v", err)
	}
}

func TestPlanVMStartJSONCreatesSinglePrivateReadOnlyPlan(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	commandRunner := newCLIPlanRunner(kubeconfig)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(commandRunner), &stdout, &stderr)
	now := time.Date(2026, 7, 17, 4, 5, 6, 0, time.UTC)
	command.now = func() time.Time { return now }

	exitCode := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json", "--request-id", "req-plan"})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope struct {
		Kind      string `json:"kind"`
		RequestID string `json:"requestId"`
		Data      struct {
			PlanID      string `json:"planId"`
			Disposition string `json:"disposition"`
			RiskLevel   string `json:"riskLevel"`
			CreatedAt   string `json:"createdAt"`
			ExpiresAt   string `json:"expiresAt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout.String())
	}
	if envelope.Kind != "Plan" || envelope.RequestID != "req-plan" || envelope.Data.Disposition != "ACTION_REQUIRED" || envelope.Data.RiskLevel != "R1" {
		t.Fatalf("unexpected Plan envelope: %#v", envelope)
	}
	createdAt, err := time.Parse(time.RFC3339Nano, envelope.Data.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, envelope.Data.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if expiresAt.Sub(createdAt) != 30*time.Minute {
		t.Fatalf("plan TTL = %s, want 30m", expiresAt.Sub(createdAt))
	}

	plansDirectory := filepath.Join(workspace, ".upmctl", "plans")
	entries, err := os.ReadDir(plansDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != envelope.Data.PlanID+".json" {
		t.Fatalf("plan files = %#v, want only %s.json", entries, envelope.Data.PlanID)
	}
	planPath := filepath.Join(plansDirectory, entries[0].Name())
	info, err := os.Lstat(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("plan file mode = %v/%04o, want regular/0600", info.Mode().Type(), info.Mode().Perm())
	}
	contents, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	assertNoCLIExecutionFields(t, contents)
	if len(commandRunner.unexpected) != 0 {
		t.Fatalf("runner received unexpected commands: %#v", commandRunner.unexpected)
	}
	assertCLIReadOnlyCommands(t, commandRunner.commands)
}

func TestPlanVMStartRejectsInvalidNodeUsage(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"plan", "vm", "start", "--node", "k8s-9", "--output", "json"})
	if exitCode != 2 {
		t.Fatalf("Run() exit code = %d, want 2", exitCode)
	}
	if stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) || !bytes.Contains(stderr.Bytes(), []byte("k8s-1 through k8s-8")) {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func TestPhase2b1PlanAuditPreflightAndApplyBoundary(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	now := time.Date(2026, 7, 17, 7, 8, 9, 0, time.UTC)
	generationRunner := newCLIPlanRunner(kubeconfig)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(generationRunner), &stdout, &stderr)
	command.now = func() time.Time { return now }

	exitCode := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json"})
	if exitCode != 0 {
		t.Fatalf("plan generation exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var generated struct {
		Data struct {
			PlanID      string `json:"planId"`
			Disposition string `json:"disposition"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &generated); err != nil {
		t.Fatalf("plan output is not JSON: %v", err)
	}
	if generated.Data.Disposition != "ACTION_REQUIRED" || generated.Data.PlanID == "" {
		t.Fatalf("generated Plan = %#v", generated)
	}

	beforeAudit := snapshotCLITree(t, workspace)
	auditRunner := &cliCountingRunner{}
	stdout.Reset()
	stderr.Reset()
	command = New(app.New(auditRunner), &stdout, &stderr)
	command.now = func() time.Time { return now.Add(5 * time.Minute) }
	exitCode = command.Run([]string{"plan", "get", generated.Data.PlanID, "--workspace", workspace, "--output", "json"})
	if exitCode != 0 {
		t.Fatalf("plan get exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var inspection struct {
		Kind string `json:"kind"`
		Data struct {
			Expired            bool `json:"expired"`
			ExecutionAvailable bool `json:"executionAvailable"`
			Plan               struct {
				PlanID string `json:"planId"`
			} `json:"plan"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &inspection); err != nil {
		t.Fatalf("plan get output is not JSON: %v", err)
	}
	if inspection.Kind != "PlanInspection" || inspection.Data.Plan.PlanID != generated.Data.PlanID || inspection.Data.Expired || inspection.Data.ExecutionAvailable {
		t.Fatalf("inspection = %#v", inspection)
	}

	stdout.Reset()
	stderr.Reset()
	exitCode = command.Run([]string{"plan", "validate", generated.Data.PlanID, "--workspace", workspace, "--output", "json"})
	if exitCode != 0 {
		t.Fatalf("plan validate exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var validation struct {
		Kind string `json:"kind"`
		Data struct {
			ArtifactStatus       string   `json:"artifactStatus"`
			FreshnessStatus      string   `json:"freshnessStatus"`
			ConfigBinding        string   `json:"configBinding"`
			ManagedStateBinding  string   `json:"managedStateBinding"`
			ObservedStateBinding string   `json:"observedStateBinding"`
			ExecutionAvailable   bool     `json:"executionAvailable"`
			Blockers             []string `json:"blockers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &validation); err != nil {
		t.Fatalf("plan validate output is not JSON: %v", err)
	}
	if validation.Kind != "PlanValidation" || validation.Data.ArtifactStatus != "VALID" || validation.Data.FreshnessStatus != "CURRENT" ||
		validation.Data.ConfigBinding != "MATCH" || validation.Data.ManagedStateBinding != "MATCH" || validation.Data.ObservedStateBinding != "NOT_CHECKED" ||
		validation.Data.ExecutionAvailable || len(validation.Data.Blockers) != 0 {
		t.Fatalf("validation = %#v", validation)
	}
	if auditRunner.calls != 0 {
		t.Fatalf("plan get/validate runner calls = %d, want 0", auditRunner.calls)
	}
	if afterAudit := snapshotCLITree(t, workspace); !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Fatalf("plan get/validate changed workspace\nbefore: %#v\nafter:  %#v", beforeAudit, afterAudit)
	}

	preflightRunner := newCLIPlanRunner(kubeconfig)
	stdout.Reset()
	stderr.Reset()
	command = New(app.New(preflightRunner), &stdout, &stderr)
	command.now = func() time.Time { return now.Add(10 * time.Minute) }
	exitCode = command.Run([]string{"preflight", "--plan-id", generated.Data.PlanID, "--workspace", workspace, "--output", "json"})
	if exitCode != 3 {
		t.Fatalf("preflight exit code = %d, want 3; stderr = %s", exitCode, stderr.String())
	}
	var preflight struct {
		Kind string `json:"kind"`
		Data struct {
			PreflightStatus    string `json:"preflightStatus"`
			ApplyDecision      string `json:"applyDecision"`
			ExecutionAvailable bool   `json:"executionAvailable"`
			ApprovalStatus     string `json:"approvalStatus"`
			Basis              struct {
				Config struct {
					Status string `json:"status"`
				} `json:"config"`
				ManagedState struct {
					Status string `json:"status"`
				} `json:"managedState"`
				ObservedState struct {
					Status string `json:"status"`
				} `json:"observedState"`
			} `json:"basis"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &preflight); err != nil {
		t.Fatalf("preflight output is not JSON: %v\n%s", err, stdout.String())
	}
	if preflight.Kind != "PreflightResult" || preflight.Data.PreflightStatus != "PASSED" || preflight.Data.ApplyDecision != "BLOCKED" ||
		preflight.Data.ExecutionAvailable || preflight.Data.ApprovalStatus != "MISSING" ||
		preflight.Data.Basis.Config.Status != "MATCH" || preflight.Data.Basis.ManagedState.Status != "MATCH" || preflight.Data.Basis.ObservedState.Status != "MATCH" {
		t.Fatalf("preflight = %#v", preflight)
	}
	if len(preflightRunner.commands) == 0 || len(preflightRunner.unexpected) != 0 {
		t.Fatalf("preflight commands/unexpected = %#v/%#v", preflightRunner.commands, preflightRunner.unexpected)
	}
	assertCLIReadOnlyCommands(t, preflightRunner.commands)
	if afterPreflight := snapshotCLITree(t, workspace); !reflect.DeepEqual(afterPreflight, beforeAudit) {
		t.Fatalf("preflight changed workspace\nbefore: %#v\nafter:  %#v", beforeAudit, afterPreflight)
	}

	applyRunner := &cliCountingRunner{}
	stdout.Reset()
	stderr.Reset()
	command = New(app.New(applyRunner), &stdout, &stderr)
	exitCode = command.Run([]string{"apply", "--plan-id", generated.Data.PlanID, "--workspace", workspace, "--output", "json"})
	if exitCode != 3 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_APPROVAL_MISSING")) {
		t.Fatalf("apply exit code/stdout/stderr = %d/%q/%q", exitCode, stdout.String(), stderr.String())
	}
	if applyRunner.calls != 0 {
		t.Fatalf("apply runner calls = %d, want 0", applyRunner.calls)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "operations")); !os.IsNotExist(err) {
		t.Fatalf("unapproved Apply created Operation state: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "admissions")); !os.IsNotExist(err) {
		t.Fatalf("unapproved Apply created Admission state: %v", err)
	}
}

func TestPhase2b1PlanIdentifiersAndMissingPlanErrors(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	now := time.Date(2026, 7, 17, 8, 9, 10, 0, time.UTC)
	generationRunner := newCLIPlanRunner(kubeconfig)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(generationRunner), &stdout, &stderr)
	command.now = func() time.Time { return now }
	if exitCode := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json"}); exitCode != 0 {
		t.Fatalf("plan generation exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	before := snapshotCLITree(t, workspace)

	for _, args := range [][]string{
		{"plan", "get", "../bad", "--workspace", workspace, "--output", "json"},
		{"plan", "validate", "plan-NOT-HEX", "--workspace", workspace, "--output", "json"},
		{"preflight", "--plan-id", "bad", "--workspace", workspace, "--output", "json"},
		{"apply", "--plan-id", "bad", "--workspace", workspace, "--output", "json"},
	} {
		runner := &cliCountingRunner{}
		stdout.Reset()
		stderr.Reset()
		command = New(app.New(runner), &stdout, &stderr)
		if exitCode := command.Run(args); exitCode != 2 {
			t.Fatalf("Run(%q) exit code = %d, want 2; stderr = %s", args, exitCode, stderr.String())
		}
		if !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_USAGE")) || runner.calls != 0 {
			t.Fatalf("Run(%q) runner/stderr = %d/%q", args, runner.calls, stderr.String())
		}
	}

	missingID := "plan-" + strings.Repeat("0", 64)
	missingRunner := &cliCountingRunner{}
	stdout.Reset()
	stderr.Reset()
	command = New(app.New(missingRunner), &stdout, &stderr)
	exitCode := command.Run([]string{"plan", "get", missingID, "--workspace", workspace, "--output", "json", "--request-id", "req-missing"})
	if exitCode != 3 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_PLAN_NOT_FOUND")) || !bytes.Contains(stderr.Bytes(), []byte("req-missing")) {
		t.Fatalf("missing Plan exit/stdout/stderr = %d/%q/%q", exitCode, stdout.String(), stderr.String())
	}
	if missingRunner.calls != 0 {
		t.Fatalf("missing Plan runner calls = %d, want 0", missingRunner.calls)
	}
	if after := snapshotCLITree(t, workspace); !reflect.DeepEqual(after, before) {
		t.Fatalf("invalid/missing Plan requests changed workspace\nbefore: %#v\nafter:  %#v", before, after)
	}
	assertCLIPhase2b1StateAbsent(t, workspace)
}

func TestPhase2b2aApprovalGrantInspectRevokeAndPreflightStates(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	base := time.Date(2026, 7, 17, 9, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer

	generationRunner := newCLIPlanRunner(kubeconfig)
	command := New(app.New(generationRunner), &stdout, &stderr)
	command.now = func() time.Time { return base }
	if code := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json", "--request-id", "req-plan"}); code != 0 {
		t.Fatalf("plan exit = %d, stderr = %s", code, stderr.String())
	}
	var planEnvelope struct {
		Data struct {
			PlanID string `json:"planId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &planEnvelope); err != nil {
		t.Fatal(err)
	}
	planID := planEnvelope.Data.PlanID

	stdout.Reset()
	stderr.Reset()
	grantRunner := newCLIPlanRunner(kubeconfig)
	command = New(app.New(grantRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(time.Minute) }
	var grantTTY bytes.Buffer
	command.openTTY = func() (terminal.HumanTerminal, error) {
		return terminal.New(strings.NewReader("planned maintenance\nCONFIRM-0123ABCD\n"), &grantTTY), nil
	}
	command.challenge = func() (string, error) { return "CONFIRM-0123ABCD", nil }
	if code := command.Run([]string{"approval", "grant", "--plan-id", planID, "--workspace", workspace, "--output", "json", "--request-id", "req-grant"}); code != 0 {
		t.Fatalf("grant exit = %d, stderr = %s, tty = %s", code, stderr.String(), grantTTY.String())
	}
	var approvalEnvelope struct {
		Kind string `json:"kind"`
		Data struct {
			ApprovalID    string `json:"approvalId"`
			PlanID        string `json:"planId"`
			Reason        string `json:"reason"`
			HumanPresence struct {
				Terminal string `json:"terminal"`
			} `json:"humanPresence"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &approvalEnvelope); err != nil {
		t.Fatalf("grant output JSON: %v\n%s", err, stdout.String())
	}
	if approvalEnvelope.Kind != "Approval" || approvalEnvelope.Data.PlanID != planID || approvalEnvelope.Data.Reason != "planned maintenance" || approvalEnvelope.Data.HumanPresence.Terminal != "/dev/tty" {
		t.Fatalf("approval envelope = %#v", approvalEnvelope)
	}
	approvalID := approvalEnvelope.Data.ApprovalID
	if approvalID == "" {
		t.Fatal("approval ID is empty")
	}
	if !strings.Contains(grantTTY.String(), planID) || !strings.Contains(grantTTY.String(), "Apply will re-observe") {
		t.Fatalf("grant TTY did not show immutable scope: %q", grantTTY.String())
	}
	approvalPath := filepath.Join(workspace, ".upmctl", "approvals", "by-plan", planID+".json")
	assertPrivateRegularFile(t, approvalPath)
	if _, err := os.Lstat(filepath.Join(workspace, ".upmctl", "admissions", planID+".json")); !os.IsNotExist(err) {
		t.Fatalf("grant unexpectedly created admission: %v", err)
	}
	assertCLIReadOnlyCommands(t, grantRunner.commands)

	stdout.Reset()
	stderr.Reset()
	queryRunner := &cliCountingRunner{}
	command = New(app.New(queryRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(2 * time.Minute) }
	if code := command.Run([]string{"approval", "get", approvalID, "--workspace", workspace, "--output", "json"}); code != 0 {
		t.Fatalf("get exit = %d, stderr = %s", code, stderr.String())
	}
	if queryRunner.calls != 0 || !bytes.Contains(stdout.Bytes(), []byte(`"status": "APPROVED"`)) {
		t.Fatalf("get runner/stdout = %d/%s", queryRunner.calls, stdout.String())
	}
	stdout.Reset()
	if code := command.Run([]string{"approval", "list", "--plan-id", planID, "--workspace", workspace, "--output", "json"}); code != 0 {
		t.Fatalf("list exit = %d, stderr = %s", code, stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte(approvalID)) || queryRunner.calls != 0 {
		t.Fatalf("list runner/stdout = %d/%s", queryRunner.calls, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	approvedRunner := newCLIPlanRunner(kubeconfig)
	command = New(app.New(approvedRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(2 * time.Minute) }
	if code := command.Run([]string{"preflight", "--plan-id", planID, "--workspace", workspace, "--output", "json"}); code != 0 {
		t.Fatalf("approved preflight exit = %d, stderr = %s", code, stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"approvalStatus": "APPROVED"`)) || !bytes.Contains(stdout.Bytes(), []byte(`"applyDecision": "READY"`)) || !bytes.Contains(stdout.Bytes(), []byte(`"executionAvailable": true`)) {
		t.Fatalf("approved preflight = %s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	command = New(app.New(&cliCountingRunner{}), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(3 * time.Minute) }
	var revokeTTY bytes.Buffer
	command.openTTY = func() (terminal.HumanTerminal, error) {
		return terminal.New(strings.NewReader("maintenance cancelled\nCONFIRM-FEEDBEEF\n"), &revokeTTY), nil
	}
	command.challenge = func() (string, error) { return "CONFIRM-FEEDBEEF", nil }
	if code := command.Run([]string{"approval", "revoke", approvalID, "--workspace", workspace, "--output", "json", "--request-id", "req-revoke"}); code != 0 {
		t.Fatalf("revoke exit = %d, stderr = %s, tty = %s", code, stderr.String(), revokeTTY.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"kind": "ApprovalRevocation"`)) || !bytes.Contains(stdout.Bytes(), []byte(`"reason": "maintenance cancelled"`)) {
		t.Fatalf("revocation output = %s", stdout.String())
	}
	assertPrivateRegularFile(t, filepath.Join(workspace, ".upmctl", "admissions", planID+".json"))

	stdout.Reset()
	stderr.Reset()
	revokedRunner := newCLIPlanRunner(kubeconfig)
	command = New(app.New(revokedRunner), &stdout, &stderr)
	command.now = func() time.Time { return base.Add(4 * time.Minute) }
	if code := command.Run([]string{"preflight", "--plan-id", planID, "--workspace", workspace, "--output", "json"}); code != 3 {
		t.Fatalf("revoked preflight exit = %d, stderr = %s", code, stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"approvalStatus": "REVOKED"`)) || !bytes.Contains(stdout.Bytes(), []byte(`"executionAvailable": false`)) {
		t.Fatalf("revoked preflight = %s", stdout.String())
	}
}

func TestTestAutoApprovalRequiresTaggedBuildEnvironmentAndAuditLog(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	base := time.Date(2026, 7, 17, 10, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer
	planner := New(app.New(newCLIPlanRunner(kubeconfig)), &stdout, &stderr)
	planner.now = func() time.Time { return base }
	if code := planner.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json", "--request-id", "req-auto-plan"}); code != 0 {
		t.Fatalf("plan exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var planEnvelope struct {
		Data struct {
			PlanID        string `json:"planId"`
			EnvironmentID string `json:"environmentId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &planEnvelope); err != nil {
		t.Fatalf("plan output is not JSON: %v", err)
	}
	if planEnvelope.Data.PlanID == "" || planEnvelope.Data.EnvironmentID == "" {
		t.Fatalf("plan identity = %#v", planEnvelope.Data)
	}
	t.Setenv("UPMCTL_TEST_AUTO_APPROVAL", "1")
	t.Setenv("UPMCTL_TEST_ENVIRONMENT_ID", planEnvelope.Data.EnvironmentID)

	stdout.Reset()
	stderr.Reset()
	withoutLog := New(app.New(newCLIPlanRunner(kubeconfig)), &stdout, &stderr)
	withoutLog.now = func() time.Time { return base.Add(time.Minute) }
	if code := withoutLog.Run([]string{"approval", "grant", "--test-auto", "--plan-id", planEnvelope.Data.PlanID, "--workspace", workspace, "--output", "json", "--request-id", "req-auto-no-log"}); code != 2 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_TEST_AUTO_APPROVAL_LOG_REQUIRED")) {
		t.Fatalf("without-log auto approval exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	logPath := filepath.Join(t.TempDir(), "runtime.jsonl")
	withLog := New(app.New(newCLIPlanRunner(kubeconfig)), &stdout, &stderr)
	withLog.now = func() time.Time { return base.Add(2 * time.Minute) }
	code := withLog.Run([]string{"approval", "grant", "--test-auto", "--plan-id", planEnvelope.Data.PlanID, "--workspace", workspace, "--output", "json", "--request-id", "req-auto-grant", "--log-file", logPath})
	if !approval.TestAutoApprovalBuildEnabled {
		if code != 3 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_TEST_AUTO_APPROVAL_DISABLED")) {
			t.Fatalf("normal-build auto approval exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		return
	}
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("tagged-build auto approval exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !bytes.Contains(stdout.Bytes(), []byte(`"policyVersion": "test-auto-approval-v1"`)) || !bytes.Contains(stdout.Bytes(), []byte(`"method": "automated-audit"`)) {
		t.Fatalf("auto Approval output missing audit labels: %s", stdout.String())
	}
	logContents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(logContents, []byte(`"command":"approval grant test-auto"`)) || !bytes.Contains(logContents, []byte(`"requestId":"req-auto-grant"`)) {
		t.Fatalf("auto Approval runtime log = %s", logContents)
	}
}

func TestApprovalWritesRequireControllingTTYBeforeObservation(t *testing.T) {
	workspace, kubeconfig := makeManagedPlanWorkspace(t)
	base := time.Date(2026, 7, 17, 10, 0, 0, 0, time.UTC)
	var stdout, stderr bytes.Buffer
	generationRunner := newCLIPlanRunner(kubeconfig)
	command := New(app.New(generationRunner), &stdout, &stderr)
	command.now = func() time.Time { return base }
	if code := command.Run([]string{"plan", "vm", "start", "--node", "k8s-3", "--workspace", workspace, "--output", "json"}); code != 0 {
		t.Fatalf("plan exit = %d", code)
	}
	var generated struct {
		Data struct {
			PlanID string `json:"planId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &generated); err != nil {
		t.Fatal(err)
	}
	before := snapshotCLITree(t, workspace)
	blockedRunner := &cliCountingRunner{}
	stdout.Reset()
	stderr.Reset()
	command = New(app.New(blockedRunner), &stdout, &stderr)
	command.openTTY = func() (terminal.HumanTerminal, error) { return nil, errors.New("no controlling tty") }
	code := command.Run([]string{"approval", "grant", "--plan-id", generated.Data.PlanID, "--workspace", workspace, "--output", "json"})
	if code != 3 || blockedRunner.calls != 0 || !bytes.Contains(stderr.Bytes(), []byte("UPMCTL_HUMAN_TTY_REQUIRED")) {
		t.Fatalf("grant boundary = code %d calls %d stderr %s", code, blockedRunner.calls, stderr.String())
	}
	if after := snapshotCLITree(t, workspace); !reflect.DeepEqual(before, after) {
		t.Fatalf("non-TTY grant changed workspace\nbefore: %#v\nafter: %#v", before, after)
	}
	for _, forbidden := range [][]string{
		{"approval", "grant", "--plan-id", generated.Data.PlanID, "--reason", "bypass", "--workspace", workspace},
		{"approval", "grant", "--plan-id", generated.Data.PlanID, "--yes", "--workspace", workspace},
		{"approval", "revoke", "approval-" + strings.Repeat("0", 64), "--force", "--workspace", workspace},
	} {
		stdout.Reset()
		stderr.Reset()
		command = New(app.New(blockedRunner), &stdout, &stderr)
		if got := command.Run(forbidden); got != 2 {
			t.Fatalf("forbidden args %q exit = %d, stderr = %s", forbidden, got, stderr.String())
		}
	}
}

func TestConfigValidateLegacyWorkspace(t *testing.T) {
	workspace := makeLegacyWorkspace(t)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"config", "validate", "--workspace", workspace, "--output", "json"})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope struct {
		Kind string `json:"kind"`
		Data struct {
			Executable bool `json:"executable"`
			Validation struct {
				Status string `json:"status"`
				Valid  bool   `json:"valid"`
			} `json:"validation"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if envelope.Kind != "ConfigValidation" || !envelope.Data.Validation.Valid || envelope.Data.Executable {
		t.Fatalf("envelope = %#v", envelope)
	}
}

func TestStatusLegacyWorkspaceDoesNotRequireExternalObservation(t *testing.T) {
	workspace := makeLegacyWorkspace(t)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := New(app.New(noOpRunner{}), &stdout, &stderr)

	exitCode := command.Run([]string{"status", "--workspace", workspace, "--output", "json"})
	if exitCode != 0 {
		t.Fatalf("Run() exit code = %d, stderr = %s", exitCode, stderr.String())
	}
	var envelope struct {
		Data struct {
			Mode   string `json:"mode"`
			Health string `json:"health"`
		} `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if envelope.Data.Mode != "legacy-read-only" || envelope.Data.Health != "UNKNOWN" {
		t.Fatalf("envelope = %#v", envelope)
	}
}

func makeLegacyWorkspace(t *testing.T) string {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(current), "..", "..", ".."))
	contents, err := os.ReadFile(filepath.Join(repository, "vagrant_setup_scripts", "vagrant-config", "nat_network-config.rb"))
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "Vagrantfile"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "vagrant"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "vagrant", "config.rb"), contents, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func makeManagedPlanWorkspace(t *testing.T) (string, string) {
	t.Helper()
	_, current, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(current), "..", "..", ".."))
	configContents, err := os.ReadFile(filepath.Join(repository, "vagrant_setup_scripts", "vagrant-config", "nat_network-config.rb"))
	if err != nil {
		t.Fatal(err)
	}
	configContents = []byte(strings.Replace(string(configContents), "$num_instances = 5", "$num_instances = 3", 1))
	workspace := cliRealTempDir(t)
	vagrantfile := []byte("# trusted CLI plan fixture\n")
	kubeconfigContents := []byte("apiVersion: v1\nkind: Config\n")
	kubeconfig := filepath.Join(workspace, "inventory", "sample", "artifacts", "admin.conf")
	for path, contents := range map[string][]byte{
		filepath.Join(workspace, "Vagrantfile"):          vagrantfile,
		filepath.Join(workspace, "vagrant", "config.rb"): configContents,
		kubeconfig: kubeconfigContents,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	machines := map[string]string{
		"k8s-1": "11111111-1111-4111-8111-111111111111",
		"k8s-2": "22222222-2222-4222-8222-222222222222",
		"k8s-3": "33333333-3333-4333-8333-333333333333",
	}
	for name, uuid := range machines {
		path := filepath.Join(workspace, ".vagrant", "machines", name, "libvirt", "id")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(uuid+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := map[string]any{
		"apiVersion": "upmctl.upm.io/v1alpha1", "kind": "ManagedEnvironment",
		"environmentId": "env-cli-plan-test", "workspace": workspace,
		"files": map[string]string{
			"Vagrantfile": cliDigest(vagrantfile), "vagrant/config.rb": cliDigest(configContents),
			"inventory/sample/artifacts/admin.conf": cliDigest(kubeconfigContents),
		},
		"machines": machines,
		"adoption": cliManagedTestAdoption(),
	}
	stateContents, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, ".upmctl"), 0o700); err != nil {
		t.Fatal(err)
	}
	publishCLIEnvironmentConfigFixture(t, workspace, "env-cli-plan-test", 3)
	if err := os.WriteFile(filepath.Join(workspace, ".upmctl", "state.json"), stateContents, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace, kubeconfig
}

func publishCLIEnvironmentConfigFixture(t *testing.T, workspace, environmentID string, nodeCount int) {
	t.Helper()
	value := environmentconfig.EnvironmentConfig{
		APIVersion: environmentconfig.APIVersion,
		Kind:       environmentconfig.Kind,
		Metadata:   environmentconfig.Metadata{EnvironmentID: environmentID},
		Spec: environmentconfig.Spec{
			Provider: "libvirt",
			Topology: environmentconfig.Topology{Prefix: "k8s", NodeCount: nodeCount, ControlPlaneCount: 1, EtcdCount: 1, UPMServiceWorkerCount: 1},
			Virtualization: environmentconfig.Virtualization{
				GuestOS: "rockylinux9", TimeZone: "Asia/Shanghai",
				Resources: environmentconfig.Resources{
					ControlPlane:     environmentconfig.ResourceProfile{CPU: 4, MemoryMiB: 4096},
					UPMServiceWorker: environmentconfig.ResourceProfile{CPU: 4, MemoryMiB: 4096},
					Worker:           environmentconfig.ResourceProfile{CPU: 6, MemoryMiB: 8192},
				},
				DataDisks: environmentconfig.DataDisks{Enabled: true, CountPerWorker: 1, SizeGiB: intPointer(200), VolumeGroup: stringPointer("local_vg_dev"), CreateVolumeGroup: true},
			},
			Network:    environmentconfig.Network{Mode: "nat", NodeAddressStart: 101, DNSServers: []string{"8.8.8.8"}},
			Kubernetes: environmentconfig.Kubernetes{Version: "1.36.1", CNI: environmentconfig.CNI{Name: "calico"}, Features: &environmentconfig.Features{CertManager: true, LocalPathProvisioner: false}},
		},
	}
	if _, err := environmentconfig.PublishCanonical(filepath.Join(workspace, ".upmctl", "environment-config.json"), value); err != nil {
		t.Fatalf("publish CLI typed EnvironmentConfig fixture: %v", err)
	}
}

func intPointer(value int) *int { return &value }

func stringPointer(value string) *string { return &value }

// writeCLIInvalidM1Inventory remains syntactically safe and complete, but
// deliberately omits k8s-1 from [kube_node]. This reaches the M1 topology
// fail-closed branch after the normal read-only VM observation, yielding a
// durable output contract test without invoking disruption checks or any
// target-environment mutation.
func writeCLIInvalidM1Inventory(t *testing.T, workspace string) {
	t.Helper()
	contents := []byte(`[all]
k8s-1
k8s-2
k8s-3

[kube_control_plane]
k8s-1

[etcd]
k8s-1

[kube_node]
k8s-2
k8s-3
`)
	path := filepath.Join(workspace, "inventory", "sample", "vagrant_ansible_inventory")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}

// newCLILifecyclePlan creates a fully valid actionable lifecycle Plan without
// invoking the Application Service.  The CLI test uses it to prove that action
// eligibility is decided by the application service, not by an action-wide
// pre-TTY CLI rejection.
func newCLILifecyclePlan(t *testing.T, action string, createdAt time.Time) upmplan.Plan {
	t.Helper()
	digest := cliDigest([]byte("m1-plan-only-cli-fixture"))
	inventoryResult := upminventory.Result{
		SemanticDigest: digest,
		Nodes: []upminventory.Node{
			{Name: "k8s-1", KubeControlPlane: true, Etcd: true, KubeNode: true},
			{Name: "k8s-2", KubeNode: true},
			{Name: "k8s-3", KubeNode: true},
		},
	}
	binding, err := upmtopology.Bind(inventoryResult)
	if err != nil {
		t.Fatalf("bind lifecycle topology: %v", err)
	}
	safety := upmdisruption.Result{
		Snapshot: upmdisruption.Snapshot{
			Complete:          true,
			TargetNode:        upmdisruption.NodeSnapshot{Name: "k8s-3", UID: "node-3", BootID: "boot-before-3", Ready: true},
			TargetPods:        []upmdisruption.PodSnapshot{},
			PersistentVolumes: []upmdisruption.PersistentVolumeSnapshot{},
			PDBs:              []upmdisruption.PDBSnapshot{},
			Counts:            upmdisruption.ResourceCounts{Nodes: 3},
		},
		Findings: []upmdisruption.Finding{},
		Safe:     true,
	}
	safety.Digest, err = upmdisruption.ResultDigest(safety)
	if err != nil {
		t.Fatalf("digest disruption evidence: %v", err)
	}
	observed := vm.List{
		Sources: vm.ListSources{Vagrant: "observed", Libvirt: "observed", Kubernetes: "observed", KubernetesAPI: "reachable"},
		Machines: []vm.Machine{
			{
				Name: "k8s-1", Index: 1, Expected: true, Managed: true, Role: upmtopology.RolePrimary,
				Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "11111111-1111-4111-8111-111111111111", LibvirtState: "running",
				Identity:   vm.Identity{VagrantMachine: "k8s-1", DomainName: "fixture_k8s-1", LibvirtUUID: "11111111-1111-4111-8111-111111111111", KubernetesNode: "k8s-1", KubernetesNodeUID: "node-1"},
				Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-1", BootID: "boot-before-1"},
			},
			{
				Name: "k8s-2", Index: 2, Expected: true, Managed: true, Role: upmtopology.RoleService,
				Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "22222222-2222-4222-8222-222222222222", LibvirtState: "running",
				Identity:   vm.Identity{VagrantMachine: "k8s-2", DomainName: "fixture_k8s-2", LibvirtUUID: "22222222-2222-4222-8222-222222222222", KubernetesNode: "k8s-2", KubernetesNodeUID: "node-2"},
				Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-2", BootID: "boot-before-2"},
			},
			{
				Name: "k8s-3", Index: 3, Expected: true, Managed: true, Role: upmtopology.RoleWorker,
				Health: "RUNNING_HEALTHY", VagrantState: "running", LibvirtID: "33333333-3333-4333-8333-333333333333", LibvirtState: "running",
				Identity:   vm.Identity{VagrantMachine: "k8s-3", DomainName: "fixture_k8s-3", LibvirtUUID: "33333333-3333-4333-8333-333333333333", KubernetesNode: "k8s-3", KubernetesNodeUID: "node-3"},
				Kubernetes: vm.Kubernetes{Present: true, Ready: true, State: "ready", UID: "node-3", BootID: "boot-before-3"},
				Sources:    map[string]string{"vagrant": "observed", "libvirt": "observed"},
			},
		},
	}
	input := upmplan.VMLifecycleInput{
		EnvironmentID: "env-cli-plan-test", ConfigDigest: digest, ManagedStateDigest: digest, ObservedStateDigest: digest,
		Observed: observed, Inventory: inventoryResult, Disruption: safety, Node: "k8s-3", Now: createdAt, TTL: upmplan.DefaultTTL,
	}
	var candidate upmplan.Plan
	switch action {
	case upmplan.ActionVMStop:
		candidate, err = upmplan.NewVMStop(input)
	case upmplan.ActionVMRestart:
		candidate, err = upmplan.NewVMRestart(input)
	default:
		t.Fatalf("unexpected lifecycle action %q", action)
	}
	if err != nil {
		t.Fatalf("create lifecycle Plan: %v", err)
	}
	if candidate.Disposition != upmplan.DispositionActionRequired || candidate.Maintenance == nil || !reflect.DeepEqual(candidate.Maintenance.Topology, binding) {
		t.Fatalf("invalid lifecycle Plan fixture: %#v", candidate)
	}
	return candidate
}

func cliManagedTestAdoption() map[string]any {
	return map[string]any{
		"adoptedAt":     "2026-07-17T12:00:00Z",
		"actor":         map[string]any{"subject": "os-user:1000", "uid": "1000", "username": "operator", "hostname": "test-host", "source": "human-cli", "authMethod": "interactive-tty"},
		"humanPresence": map[string]any{"method": "typed-challenge", "terminal": "/dev/tty", "challengeDigest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "confirmedAt": "2026-07-17T12:00:00Z"},
		"reason":        "test fixture adoption", "requestId": "req-cli-test", "cliVersion": "0.1.0-test",
	}
}

func cliDigest(contents []byte) string {
	value := sha256.Sum256(contents)
	return "sha256:" + hex.EncodeToString(value[:])
}

func newCLIPlanRunner(kubeconfig string) *cliPlanRunner {
	results := map[string]runner.Result{
		"vagrant [status --machine-readable]":                         {Stdout: "1,k8s-1,state,running\n2,k8s-2,state,running\n3,k8s-3,state,poweroff\n"},
		"virsh [--connect qemu:///system list --all --name]":          {Stdout: "fixture_k8s-1\nfixture_k8s-2\nfixture_k8s-3\n"},
		"kubectl [--kubeconfig " + kubeconfig + " get nodes -o json]": {Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"k8s-2","uid":"node-uid-2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`},
	}
	uuids := map[int]string{1: "11111111-1111-4111-8111-111111111111", 2: "22222222-2222-4222-8222-222222222222", 3: "33333333-3333-4333-8333-333333333333"}
	for index := 1; index <= 3; index++ {
		name := fmt.Sprintf("k8s-%d", index)
		uuid := uuids[index]
		results["virsh [--connect qemu:///system domuuid fixture_"+name+"]"] = runner.Result{Stdout: uuid + "\n"}
		state := "running"
		if index == 3 {
			state = "shut off"
		}
		results["virsh [--connect qemu:///system domstate "+uuid+"]"] = runner.Result{Stdout: state + "\n"}
		results["virsh [--connect qemu:///system dominfo "+uuid+"]"] = runner.Result{Stdout: "Name: fixture_" + name + "\nCPU(s): 4\nMax memory: 4194304 KiB\n"}
		results["virsh [--connect qemu:///system domblklist "+uuid+" --details]"] = runner.Result{Stdout: "Type Device Target Source\n------------------------------------------------\nfile disk vda /var/lib/libvirt/images/" + name + ".img\n"}
		results["vagrant [ssh-config "+name+"]"] = runner.Result{Stdout: fmt.Sprintf("HostName 192.168.100.%d\nPort 22\n", 100+index)}
		if index != 3 {
			results["vagrant [ssh "+name+" -c true]"] = runner.Result{Started: true, ExitCode: 0}
		} else {
			results["vagrant [ssh "+name+" -c true]"] = runner.Result{Started: true, ExitCode: 255}
		}
	}
	return &cliPlanRunner{results: results}
}

func newCLIClusterRunner(kubeconfig string) *cliPlanRunner {
	fixture := newCLIPlanRunner(kubeconfig)
	fixture.results["vagrant [status --machine-readable]"] = runner.Result{Stdout: "1,k8s-1,state,running\n2,k8s-2,state,running\n3,k8s-3,state,running\n"}
	fixture.results["virsh [--connect qemu:///system domstate 33333333-3333-4333-8333-333333333333]"] = runner.Result{Stdout: "running\n"}
	fixture.results["vagrant [ssh k8s-3 -c true]"] = runner.Result{Started: true, ExitCode: 0}
	nodes := runner.Result{Stdout: `{"items":[{"metadata":{"name":"k8s-1","uid":"node-uid-1"},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.101"}]}},{"metadata":{"name":"k8s-2","uid":"node-uid-2"},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.102"}]}},{"metadata":{"name":"k8s-3","uid":"node-uid-3"},"status":{"conditions":[{"type":"Ready","status":"True"}],"addresses":[{"type":"InternalIP","address":"192.168.100.103"}]}}]}`}
	fixture.results["kubectl [--kubeconfig "+kubeconfig+" get nodes -o json]"] = nodes
	if canonical, err := filepath.EvalSymlinks(kubeconfig); err == nil {
		fixture.results["kubectl [--kubeconfig "+filepath.Clean(canonical)+" get nodes -o json]"] = nodes
	}
	return fixture
}

func cliClusterInventory() string {
	return "k8s-1 ansible_host=192.168.100.101\nk8s-2 ansible_host=192.168.100.102\nk8s-3 ansible_host=192.168.100.103\n\n[etcd]\nk8s-1\n[kube_control_plane]\nk8s-1\n[kube_node]\nk8s-1\nk8s-2\nk8s-3\n[k8s_cluster:children]\nkube_control_plane\nkube_node\n"
}

func assertNoCLIExecutionFields(t *testing.T, contents []byte) {
	t.Helper()
	for _, field := range []string{"command", "shell", "executable", "argv", "sudo"} {
		if strings.Contains(string(contents), `"`+field+`"`) {
			t.Fatalf("plan JSON contains forbidden execution field %q: %s", field, contents)
		}
	}
}

func assertCLIReadOnlyCommands(t *testing.T, commands []runner.Command) {
	t.Helper()
	for _, command := range commands {
		allowed := false
		switch command.Executable {
		case "vagrant":
			allowed = len(command.Args) >= 1 && (command.Args[0] == "status" || command.Args[0] == "ssh-config" ||
				(len(command.Args) == 4 && command.Args[0] == "ssh" && command.Args[2] == "-c" && command.Args[3] == "true"))
		case "virsh":
			allowed = len(command.Args) >= 3 && command.Args[0] == "--connect" && command.Args[1] == "qemu:///system" &&
				(command.Args[2] == "list" || command.Args[2] == "domuuid" || command.Args[2] == "domstate" || command.Args[2] == "dominfo" || command.Args[2] == "domblklist")
		case "kubectl":
			allowed = len(command.Args) >= 3 && command.Args[2] == "get"
		}
		if !allowed {
			t.Fatalf("Plan CLI executed a non-read-only command: %#v", command)
		}
	}
}

func snapshotCLITree(t *testing.T, root string) []string {
	t.Helper()
	var snapshot []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		record := fmt.Sprintf("%s|%s|%04o|%d", filepath.ToSlash(relative), info.Mode().Type(), info.Mode().Perm(), info.Size())
		if info.Mode().IsRegular() {
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			record += "|" + cliDigest(contents)
		}
		snapshot = append(snapshot, record)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(snapshot)
	return snapshot
}

func assertCLIPhase2b1StateAbsent(t *testing.T, workspace string) {
	t.Helper()
	for _, name := range []string{"operations", "approvals", "locks"} {
		path := filepath.Join(workspace, ".upmctl", name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("Phase 2b1 unexpectedly created %s: %v", path, err)
		}
	}
}

func assertPrivateRegularFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode = %v/%04o, want regular/0600", path, info.Mode().Type(), info.Mode().Perm())
	}
}
