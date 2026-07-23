package nodehealth

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
	"github.com/upmio/kubespray-upm/upmctl/internal/testkit"
)

func TestCheckUsesExactTargetedReadOnlyCommand(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	want := expectedCommand(kubectl, kubeconfig, "k8s-3")
	script := testkit.NewScriptedRunner(testkit.Expect(want, testkit.Respond(runner.Result{
		Started:  true,
		ExitCode: 0,
		Stdout: podListJSON(
			podJSON("cilium-abc", "kube-system", "k8s-3", "cilium", true),
			podJSON("kube-proxy-abc", "kube-system", "k8s-3", "kube-proxy", true),
			podJSON("application", "default", "k8s-3", "", false),
		),
	}, nil)))
	checker := mustChecker(t, script)

	result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !result.Healthy() || len(result.Findings) != 0 {
		t.Fatalf("Check() = %#v, want complete healthy result", result)
	}
	script.AssertDone(t)
}

func TestSupportedCNIFamiliesAreRecognized(t *testing.T) {
	for _, daemonSet := range []string{"cilium", "calico-node"} {
		t.Run(daemonSet, func(t *testing.T) {
			kubectl, kubeconfig := fixturePaths(t)
			script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.Respond(runner.Result{
				Started:  true,
				ExitCode: 0,
				Stdout:   podListJSON(podJSON(daemonSet+"-abc", "kube-system", "k8s-3", daemonSet, true)),
			}, nil)))
			checker := mustChecker(t, script)

			request := validRequest(kubectl, kubeconfig)
			request.CriticalDaemonSets = []string{daemonSet}
			result, err := checker.Check(context.Background(), request)
			if err != nil || !result.Healthy() {
				t.Fatalf("Check(%s) = %#v, %v; want healthy", daemonSet, result, err)
			}
			script.AssertDone(t)
		})
	}
}

func TestCheckReportsUnhealthyCNIPodAndCriticalDaemonSet(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.Respond(runner.Result{
		Started:  true,
		ExitCode: 0,
		Stdout: podListJSON(
			podJSON("calico-node-abc", "kube-system", "k8s-3", "calico-node", false),
			podJSON("kube-proxy-abc", "kube-system", "k8s-3", "kube-proxy", false),
		),
	}, nil)))
	checker := mustChecker(t, script)
	request := validRequest(kubectl, kubeconfig)
	request.CriticalDaemonSets = []string{"calico-node", "kube-proxy"}

	result, err := checker.Check(context.Background(), request)
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !result.Complete || result.CNIHealthy || result.CriticalDaemonSetsHealthy || result.Healthy() {
		t.Fatalf("Check() = %#v, want complete unhealthy result", result)
	}
	if countFinding(result.Findings, FindingCNIPodNotReady) != 1 || countFinding(result.Findings, FindingCriticalDaemonSetNotReady) != 2 {
		t.Fatalf("findings = %#v", result.Findings)
	}
	script.AssertDone(t)
}

func TestCheckReportsMissingCNIButCompleteObservation(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.Respond(runner.Result{
		Started:  true,
		ExitCode: 0,
		Stdout:   podListJSON(podJSON("kube-proxy-abc", "kube-system", "k8s-3", "kube-proxy", true)),
	}, nil)))
	checker := mustChecker(t, script)

	result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !result.Complete || result.CNIHealthy || result.CriticalDaemonSetsHealthy {
		t.Fatalf("Check() = %#v, want complete missing-CNI result", result)
	}
	if countFinding(result.Findings, FindingCNIPodNotFound) != 1 || countFinding(result.Findings, FindingCriticalDaemonSetNotFound) != 1 {
		t.Fatalf("findings = %#v", result.Findings)
	}
	script.AssertDone(t)
}

func TestUnrelatedDaemonSetDoesNotBecomeCritical(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.Respond(runner.Result{
		Started:  true,
		ExitCode: 0,
		Stdout: podListJSON(
			podJSON("cilium-abc", "kube-system", "k8s-3", "cilium", true),
			podJSON("kube-proxy-abc", "kube-system", "k8s-3", "kube-proxy", true),
			podJSON("optional-addon-abc", "kube-system", "k8s-3", "optional-addon", false),
		),
	}, nil)))
	checker := mustChecker(t, script)

	result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig))
	if err != nil || !result.Healthy() || len(result.Findings) != 0 {
		t.Fatalf("Check() = %#v, %v; unrelated DaemonSet affected the closed gate", result, err)
	}
	script.AssertDone(t)
}

func TestCheckTimeoutReturnsStableFindingAndNoRawOutput(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	blocker := testkit.NewBlocker()
	script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.RespondAfter(
		blocker,
		runner.Result{Started: true, Stdout: "secret-raw-output", Stderr: "secret-raw-error"},
		nil,
	)))
	checker := mustChecker(t, script)
	request := validRequest(kubectl, kubeconfig)
	request.Timeout = 10 * time.Millisecond

	result, err := checker.Check(context.Background(), request)
	if !errors.Is(err, context.DeadlineExceeded) || result.Complete || countFinding(result.Findings, FindingQueryTimedOut) != 1 {
		t.Fatalf("Check() = %#v, %v; want incomplete timeout", result, err)
	}
	encoded, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		t.Fatalf("Marshal(result): %v", marshalErr)
	}
	if strings.Contains(string(encoded), "secret-raw") {
		t.Fatalf("result retained raw process output: %s", encoded)
	}
	script.AssertDone(t)
}

func TestMaliciousOrInvalidInputNeverCallsRunner(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	symlink := filepath.Join(t.TempDir(), "kubeconfig-link")
	if err := os.Symlink(kubeconfig, symlink); err != nil {
		t.Fatalf("Symlink(): %v", err)
	}
	kubectlSymlink := filepath.Join(t.TempDir(), "kubectl-link")
	if err := os.Symlink(kubectl, kubectlSymlink); err != nil {
		t.Fatalf("Symlink(): %v", err)
	}

	tests := []struct {
		name string
		edit func(*Request)
		want error
	}{
		{name: "relative kubectl", edit: func(r *Request) { r.KubectlExecutable = "kubectl" }, want: ErrInvalidKubectlPath},
		{name: "unclean kubectl", edit: func(r *Request) { r.KubectlExecutable = "/usr/bin/../bin/kubectl" }, want: ErrInvalidKubectlPath},
		{name: "kubectl newline", edit: func(r *Request) { r.KubectlExecutable = "/usr/bin/kubectl\n--token=secret" }, want: ErrInvalidKubectlPath},
		{name: "missing kubectl", edit: func(r *Request) { r.KubectlExecutable = filepath.Join(t.TempDir(), "missing") }, want: ErrInvalidKubectlPath},
		{name: "kubectl symlink", edit: func(r *Request) { r.KubectlExecutable = kubectlSymlink }, want: ErrInvalidKubectlPath},
		{name: "relative kubeconfig", edit: func(r *Request) { r.Kubeconfig = "admin.conf" }, want: ErrInvalidKubeconfigPath},
		{name: "kubeconfig newline", edit: func(r *Request) { r.Kubeconfig = kubeconfig + "\n--token=secret" }, want: ErrInvalidKubeconfigPath},
		{name: "kubeconfig symlink", edit: func(r *Request) { r.Kubeconfig = symlink }, want: ErrInvalidKubeconfigPath},
		{name: "argument-shaped node", edit: func(r *Request) { r.Node = "k8s-3 --all" }, want: ErrInvalidNode},
		{name: "shell-shaped node", edit: func(r *Request) { r.Node = "k8s-3;touch /tmp/pwned" }, want: ErrInvalidNode},
		{name: "unsupported node", edit: func(r *Request) { r.Node = "k8s-2" }, want: ErrInvalidNode},
		{name: "zero timeout", edit: func(r *Request) { r.Timeout = 0 }, want: ErrInvalidTimeout},
		{name: "oversized timeout", edit: func(r *Request) { r.Timeout = MaxTimeout + time.Nanosecond }, want: ErrInvalidTimeout},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner()
			checker := mustChecker(t, script)
			request := validRequest(kubectl, kubeconfig)
			test.edit(&request)

			result, err := checker.Check(context.Background(), request)
			if !errors.Is(err, test.want) {
				t.Fatalf("Check() error = %v, want %v", err, test.want)
			}
			if result.Complete || script.CallCount() != 0 {
				t.Fatalf("Check() = %#v; calls=%d, rejected input reached runner", result, script.CallCount())
			}
			script.AssertDone(t)
		})
	}
}

func TestTruncatedAndInvalidOutputFailClosed(t *testing.T) {
	kubectl, kubeconfig := fixturePaths(t)
	tests := []struct {
		name   string
		result runner.Result
		want   error
		code   string
	}{
		{
			name: "truncated", result: runner.Result{Started: true, ExitCode: 0, Stdout: `{"items":[]}`, StdoutTruncated: true},
			want: ErrOutputLimitExceeded, code: FindingOutputLimitExceeded,
		},
		{
			name: "invalid JSON", result: runner.Result{Started: true, ExitCode: 0, Stdout: `{"items":[]}{}`},
			want: ErrInvalidPodList, code: FindingInvalidPodList,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			script := testkit.NewScriptedRunner(testkit.Expect(expectedCommand(kubectl, kubeconfig, "k8s-3"), testkit.Respond(test.result, nil)))
			checker := mustChecker(t, script)
			result, err := checker.Check(context.Background(), validRequest(kubectl, kubeconfig))
			if !errors.Is(err, test.want) || result.Complete || countFinding(result.Findings, test.code) != 1 {
				t.Fatalf("Check() = %#v, %v", result, err)
			}
			script.AssertDone(t)
		})
	}
}

func fixturePaths(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	kubectl := filepath.Join(canonical, "kubectl")
	if err := os.WriteFile(kubectl, []byte("fixture"), 0o700); err != nil {
		t.Fatalf("WriteFile(kubectl): %v", err)
	}
	kubeconfig := filepath.Join(canonical, "admin.conf")
	if err := os.WriteFile(kubeconfig, []byte("fixture"), 0o600); err != nil {
		t.Fatalf("WriteFile(kubeconfig): %v", err)
	}
	return kubectl, kubeconfig
}

func validRequest(kubectl, kubeconfig string) Request {
	return Request{
		KubectlExecutable:  kubectl,
		Kubeconfig:         kubeconfig,
		Node:               "k8s-3",
		CriticalDaemonSets: []string{"cilium", "kube-proxy"},
		Timeout:            time.Minute,
	}
}

func expectedCommand(kubectl, kubeconfig, node string) runner.Command {
	return runner.Command{
		Executable: kubectl,
		Args: []string{
			"--kubeconfig", kubeconfig,
			"get", "pods", "-A",
			"--field-selector", "spec.nodeName=" + node,
			"-o", "json",
		},
		Env:                       []string{},
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            MaxOutputBytes,
	}
}

func podListJSON(pods ...string) string {
	return `{"items":[` + strings.Join(pods, ",") + `]}`
}

func podJSON(name, namespace, node, daemonSet string, ready bool) string {
	ownerReferences := `[]`
	if daemonSet != "" {
		ownerReferences = `[{"kind":"DaemonSet","name":"` + daemonSet + `"}]`
	}
	readyStatus := "False"
	if ready {
		readyStatus = "True"
	}
	return `{"metadata":{"name":"` + name + `","namespace":"` + namespace + `","ownerReferences":` + ownerReferences + `},` +
		`"spec":{"nodeName":"` + node + `","containers":[{"name":"` + daemonSet + `"}]},` +
		`"status":{"phase":"Running","conditions":[{"type":"Ready","status":"` + readyStatus + `"}]}}`
}

func mustChecker(t *testing.T, commandRunner runner.Runner) *Checker {
	t.Helper()
	checker, err := New(commandRunner)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return checker
}

func countFinding(findings []Finding, code string) int {
	count := 0
	for _, finding := range findings {
		if finding.Code == code {
			count++
		}
	}
	return count
}
