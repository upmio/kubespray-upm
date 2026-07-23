package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/app"
)

func TestNoArgumentCommandsRejectTrailingArgumentsAndUnknownOptions(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "version positional", args: []string{"version", "unexpected"}},
		{name: "version option", args: []string{"version", "--typo"}},
		{name: "capabilities positional", args: []string{"capabilities", "unexpected"}},
		{name: "capabilities option", args: []string{"capabilities", "--typo"}},
		{name: "status positional", args: []string{"status", "unexpected"}},
		{name: "status option", args: []string{"status", "--typo"}},
		{name: "context discover positional", args: []string{"context", "discover", "unexpected"}},
		{name: "context discover option", args: []string{"context", "discover", "--typo"}},
		{name: "config validate positional", args: []string{"config", "validate", "unexpected"}},
		{name: "config validate option", args: []string{"config", "validate", "--typo"}},
		{name: "unknown leading option", args: []string{"--typo", "capabilities"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			command := New(app.New(noOpRunner{}), &stdout, &stderr)
			exitCode := command.Run(append(test.args, "--output", "json"))
			if exitCode != 2 {
				t.Fatalf("Run(%v) exit=%d stdout=%s stderr=%s", test.args, exitCode, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 || !strings.Contains(stderr.String(), `"kind": "Error"`) ||
				!strings.Contains(stderr.String(), `"code": "UPMCTL_USAGE"`) {
				t.Fatalf("Run(%v) did not return a JSON usage error: stdout=%s stderr=%s", test.args, stdout.String(), stderr.String())
			}
		})
	}
}

func TestGlobalSingleValueOptionsRejectDuplicatesAndEmptyValues(t *testing.T) {
	logDirectory := t.TempDir()
	tests := []struct {
		name string
		args []string
	}{
		{name: "duplicate output", args: []string{"version", "--output", "json", "--output=json"}},
		{name: "duplicate workspace", args: []string{"--output", "json", "context", "discover", "--workspace", "/tmp/a", "--workspace=/tmp/b"}},
		{name: "duplicate request id", args: []string{"--output", "json", "version", "--request-id", "one", "--request-id=two"}},
		{name: "duplicate timeout", args: []string{"--output", "json", "version", "--timeout", "1s", "--timeout=2s"}},
		{name: "duplicate log file", args: []string{"--output", "json", "version", "--log-file", filepath.Join(logDirectory, "one.jsonl"), "--log-file=" + filepath.Join(logDirectory, "two.jsonl")}},
		{name: "duplicate no color", args: []string{"--output", "json", "version", "--no-color", "--no-color"}},
		{name: "empty workspace", args: []string{"context", "discover", "--workspace=", "--output", "json"}},
		{name: "empty request id", args: []string{"version", "--request-id=", "--output", "json"}},
		{name: "empty log file", args: []string{"version", "--log-file", "", "--output", "json"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			command := New(app.New(noOpRunner{}), &stdout, &stderr)
			if exitCode := command.Run(test.args); exitCode != 2 {
				t.Fatalf("Run(%v) exit=%d stdout=%s stderr=%s", test.args, exitCode, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 || !strings.Contains(stderr.String(), `"code": "UPMCTL_USAGE"`) {
				t.Fatalf("Run(%v) did not return usage error: stdout=%s stderr=%s", test.args, stdout.String(), stderr.String())
			}
		})
	}
}

func TestOperationCancelAndResumeRejectArgumentPassthrough(t *testing.T) {
	operationID := "operation-" + strings.Repeat("a", 64)
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "cancel force", args: []string{"operation", "cancel", operationID, "--force"}},
		{name: "cancel reason", args: []string{"operation", "cancel", operationID, "--reason", "retry"}},
		{name: "cancel node", args: []string{"operation", "cancel", operationID, "--node", "k8s-3"}},
		{name: "resume force", args: []string{"operation", "resume", operationID, "--force"}},
		{name: "resume reason", args: []string{"operation", "resume", operationID, "--reason=retry"}},
		{name: "resume node", args: []string{"operation", "resume", operationID, "--node=k8s-3"}},
		{name: "resume external command", args: []string{"operation", "resume", operationID, "vagrant", "up"}},
		{name: "resume second id", args: []string{"operation", "resume", operationID, operationID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			code := command.Run(append(test.args, "--workspace", workspace, "--output", "json"))
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"code": "UPMCTL_USAGE"`) {
				t.Fatalf("Run(%q) exit=%d stdout=%s stderr=%s", test.args, code, stdout.String(), stderr.String())
			}
			if runner.calls != 0 {
				t.Fatalf("Run(%q) invoked %d external commands before rejecting arguments", test.args, runner.calls)
			}
			entries, err := os.ReadDir(workspace)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("Run(%q) created workspace state: %v", test.args, entries)
			}
		})
	}
}

func TestPlanVMLifecycleRejectsInvalidArgumentsBeforeApplicationAccess(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "stop missing node", args: []string{"plan", "vm", "stop"}},
		{name: "restart missing node", args: []string{"plan", "vm", "restart"}},
		{name: "stop missing node value", args: []string{"plan", "vm", "stop", "--node"}},
		{name: "restart invalid node", args: []string{"plan", "vm", "restart", "--node", "k8s-9"}},
		{name: "stop malformed node", args: []string{"plan", "vm", "stop", "--node=k8s-03"}},
		{name: "restart injected node", args: []string{"plan", "vm", "restart", "--node", "k8s-3;vagrant halt k8s-4"}},
		{name: "stop duplicate node", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--node=k8s-4"}},
		{name: "restart unexpected positional", args: []string{"plan", "vm", "restart", "--node", "k8s-3", "extra"}},
		{name: "stop force", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--force"}},
		{name: "restart provision", args: []string{"plan", "vm", "restart", "--node", "k8s-3", "--provision"}},
		{name: "stop reload", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--reload"}},
		{name: "stop provider", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--provider", "libvirt"}},
		{name: "restart drain flag", args: []string{"plan", "vm", "restart", "--node", "k8s-3", "--disable-eviction"}},
		{name: "stop resume override", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--resume"}},
		{name: "restart uncordon override", args: []string{"plan", "vm", "restart", "--node", "k8s-3", "--uncordon"}},
		{name: "stop virsh argument", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "virsh", "destroy"}},
		{name: "restart command", args: []string{"plan", "vm", "restart", "--node", "k8s-3", "--command", "vagrant halt"}},
		{name: "stop separator passthrough", args: []string{"plan", "vm", "stop", "--node", "k8s-3", "--", "halt", "k8s-3"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			args := append(append([]string{}, test.args...), "--workspace", workspace, "--output", "json")
			if code := command.Run(args); code != 2 {
				t.Fatalf("Run(%q) exit=%d stdout=%s stderr=%s", args, code, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 || !strings.Contains(stderr.String(), `"code": "UPMCTL_USAGE"`) {
				t.Fatalf("Run(%q) did not return a JSON usage error: stdout=%s stderr=%s", args, stdout.String(), stderr.String())
			}
			if runner.calls != 0 {
				t.Fatalf("Run(%q) invoked %d external commands before rejecting arguments", args, runner.calls)
			}
			entries, err := os.ReadDir(workspace)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("Run(%q) created workspace state: %v", args, entries)
			}
		})
	}
}

func TestPlanClusterLifecycleRejectsArgumentPassthroughBeforeApplicationAccess(t *testing.T) {
	for _, args := range [][]string{{"plan", "cluster", "stop", "--force"}, {"plan", "cluster", "start", "--provider", "libvirt"}, {"plan", "cluster", "restart", "extra"}} {
		runner := &cliCountingRunner{}
		var stdout, stderr bytes.Buffer
		command := New(app.New(runner), &stdout, &stderr)
		if code := command.Run(append(args, "--output", "json")); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "UPMCTL_USAGE") {
			t.Fatalf("Run(%q) exit=%d stdout=%s stderr=%s", args, code, stdout.String(), stderr.String())
		}
		if runner.calls != 0 {
			t.Fatalf("Run(%q) invoked %d external commands", args, runner.calls)
		}
	}
}
