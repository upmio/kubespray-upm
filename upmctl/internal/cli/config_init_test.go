package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/app"
	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
	"github.com/upmio/kubespray-upm/upmctl/internal/terminal"
)

const cliDeclarativeConfigFixture = `{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "EnvironmentConfig",
  "metadata": {"environmentId": "env-cli-config-test"},
  "spec": {
    "provider": "libvirt",
    "topology": {"prefix": "k8s", "controlPlaneCount": 1, "etcdCount": 1, "upmServiceWorkerCount": 1},
    "virtualization": {
      "guestOS": "rockylinux9", "timeZone": "Asia/Shanghai",
      "resources": {
        "controlPlane": {"cpu": 4, "memoryMiB": 4096},
        "upmServiceWorker": {"cpu": 4, "memoryMiB": 4096},
        "worker": {"cpu": 6, "memoryMiB": 8192}
      },
      "dataDisks": {"enabled": false, "countPerWorker": 0}
    },
    "network": {"mode": "nat", "dnsServers": ["8.8.8.8"]},
    "kubernetes": {"version": "1.36.1", "cni": {"name": "calico"}}
  }
}`

func TestConfigInitAndExplicitValidateUseOnlyExplicitFiles(t *testing.T) {
	directory := cliRealTempDir(t)
	source := filepath.Join(directory, "source.json")
	target := filepath.Join(directory, "environment.json")
	logPath := filepath.Join(directory, "runtime.jsonl")
	if err := os.WriteFile(source, []byte(cliDeclarativeConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &cliCountingRunner{}
	var stdout, stderr bytes.Buffer
	command := New(app.New(runner), &stdout, &stderr)
	if code := command.Run([]string{"config", "init", "--file", target, "--from", source, "--non-interactive", "--output", "json", "--request-id", "req-config-init", "--log-file", logPath}); code != 0 {
		t.Fatalf("config init exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("config init output is not JSON: %v; output=%s", err, stdout.String())
	}
	if envelope["kind"] != "ConfigInitResult" {
		t.Fatalf("config init kind=%v, want ConfigInitResult", envelope["kind"])
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != environmentconfig.CanonicalFileMode {
		t.Fatalf("config target identity=%v err=%v, want private regular file", info, err)
	}
	logContents, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(logContents, []byte(`"command":"config init"`)) || bytes.Contains(logContents, []byte(source)) || bytes.Contains(logContents, []byte(target)) {
		t.Fatalf("unsafe config init runtime log: %s", logContents)
	}
	if runner.calls != 0 {
		t.Fatalf("config init invoked %d external commands", runner.calls)
	}

	stdout.Reset()
	stderr.Reset()
	if code := command.Run([]string{"config", "validate", "--file", target, "--output", "json", "--request-id", "req-config-validate"}); code != 0 {
		t.Fatalf("config validate exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("config validate output is not JSON: %v; output=%s", err, stdout.String())
	}
	if envelope["kind"] != "EnvironmentConfigValidation" {
		t.Fatalf("config validate kind=%v, want EnvironmentConfigValidation", envelope["kind"])
	}
	if runner.calls != 0 {
		t.Fatalf("explicit config validate invoked %d external commands", runner.calls)
	}
}

func TestConfigInitRejectsUnsafeModesBeforeFilesystemOrRunnerAccess(t *testing.T) {
	directory := cliRealTempDir(t)
	source := filepath.Join(directory, "source.json")
	target := filepath.Join(directory, "environment.json")
	if err := os.WriteFile(source, []byte(cliDeclarativeConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{name: "missing source", args: []string{"config", "init", "--file", target, "--non-interactive"}, code: 2, want: "UPMCTL_USAGE"},
		{name: "source requires non-interactive", args: []string{"config", "init", "--file", target, "--from", source}, code: 2, want: "UPMCTL_USAGE"},
		{name: "workspace forbidden", args: []string{"config", "init", "--file", target, "--from", source, "--non-interactive", "--workspace", directory}, code: 2, want: "UPMCTL_USAGE"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &cliCountingRunner{}
			var stdout, stderr bytes.Buffer
			command := New(app.New(runner), &stdout, &stderr)
			if code := command.Run(append(test.args, "--output", "json")); code != test.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("Run(%q) exit=%d stdout=%s stderr=%s", test.args, code, stdout.String(), stderr.String())
			}
			if runner.calls != 0 {
				t.Fatalf("Run(%q) invoked %d external commands", test.args, runner.calls)
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Run(%q) created target: %v", test.args, err)
			}
		})
	}
}

func TestConfigInitInteractiveFailsClosedWithoutLocalTTY(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := New(app.New(&cliCountingRunner{}), &stdout, &stderr)
	command.openTTY = func() (terminal.HumanTerminal, error) { return nil, errors.New("no local tty") }
	code := command.Run([]string{"config", "init", "--file", filepath.Join(t.TempDir(), "environment.json"), "--interactive", "--output", "json"})
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "UPMCTL_INTERACTIVE_REQUIRED") {
		t.Fatalf("interactive config init exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}

func TestConfigInitInteractiveWizardPublishesValidatedConfig(t *testing.T) {
	directory := cliRealTempDir(t)
	target := filepath.Join(directory, "wizard.json")
	var stdout, stderr, ttyOutput bytes.Buffer
	input := strings.Join([]string{
		"env-cli-wizard", "5", "4", "4096", "4", "4096", "6", "8192", "no", "nat", "101", "8.8.8.8", "calico", "1.36.1", "", "CONFIRM-WIZARD",
	}, "\n") + "\n"
	command := New(app.New(&cliCountingRunner{}), &stdout, &stderr)
	command.challenge = func() (string, error) { return "CONFIRM-WIZARD", nil }
	command.openTTY = func() (terminal.HumanTerminal, error) {
		return terminal.New(strings.NewReader(input), &ttyOutput), nil
	}
	if code := command.Run([]string{"config", "init", "--file", target, "--interactive", "--output", "json", "--request-id", "req-wizard"}); code != 0 {
		t.Fatalf("interactive config init exit=%d stdout=%s stderr=%s tty=%s", code, stdout.String(), stderr.String(), ttyOutput.String())
	}
	var envelope map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("wizard output is not JSON: %v; output=%s", err, stdout.String())
	}
	if envelope["kind"] != "ConfigInitResult" {
		t.Fatalf("wizard kind=%v, want ConfigInitResult", envelope["kind"])
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != environmentconfig.CanonicalFileMode {
		t.Fatalf("wizard target identity=%v err=%v", info, err)
	}
	config, err := environmentconfig.LoadSource(target)
	if err != nil {
		t.Fatalf("wizard target decode: %v", err)
	}
	if config.Metadata.EnvironmentID != "env-cli-wizard" || config.Spec.Topology.NodeCount != 5 || config.Spec.Network.Mode != "nat" || config.Spec.Kubernetes.CNI.Name != "calico" {
		t.Fatalf("wizard config=%#v", config)
	}
	if !strings.Contains(ttyOutput.String(), "Configuration summary:") || !strings.Contains(ttyOutput.String(), "CONFIRM-WIZARD") {
		t.Fatalf("wizard did not render confirmation summary/challenge: %q", ttyOutput.String())
	}
}

func cliRealTempDir(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return directory
}
