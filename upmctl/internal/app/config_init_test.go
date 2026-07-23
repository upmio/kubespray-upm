package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/environmentconfig"
)

const declarativeConfigFixture = `{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "EnvironmentConfig",
  "metadata": {"environmentId": "env-config-test"},
  "spec": {
    "provider": "libvirt",
    "topology": {
      "prefix": "k8s",
      "controlPlaneCount": 1,
      "etcdCount": 1,
      "upmServiceWorkerCount": 1
    },
    "virtualization": {
      "guestOS": "rockylinux9",
      "timeZone": "Asia/Shanghai",
      "resources": {
        "controlPlane": {"cpu": 4, "memoryMiB": 4096},
        "upmServiceWorker": {"cpu": 4, "memoryMiB": 4096},
        "worker": {"cpu": 6, "memoryMiB": 8192}
      },
      "dataDisks": {"enabled": false, "countPerWorker": 0}
    },
    "network": {"mode": "nat", "dnsServers": ["8.8.8.8"]},
    "kubernetes": {"version": "1.36.1", "cni": {"name": "calico"}},
    "proxy": {
      "httpProxyRef": {
        "provider": "localFile",
        "path": "/etc/upmctl/secrets/proxy-reference.json",
        "key": "httpProxy"
      }
    }
  }
}`

func TestInitEnvironmentConfigPublishesOnlyPrivateRedactedConfiguration(t *testing.T) {
	directory := realAppTempDir(t)
	source := filepath.Join(directory, "source.yaml")
	target := filepath.Join(directory, "environment.json")
	if err := os.WriteFile(source, []byte(declarativeConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &countingRunner{}
	result, appErr := New(runner).InitEnvironmentConfig(context.Background(), ConfigInitRequest{File: target, Source: source})
	if appErr != nil {
		t.Fatalf("InitEnvironmentConfig() error = %#v", appErr)
	}
	if result.Disposition != "CREATED" || result.Path != target || !strings.HasPrefix(result.ConfigDigest, "sha256:") {
		t.Fatalf("result = %#v", result)
	}
	if result.Summary.NodeCount != 5 || result.Summary.TotalCPU != 26 || result.Summary.TotalMemoryMiB != 32768 || result.Summary.TotalDataDiskGiB != 0 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if len(result.SecretReferences) != 1 || result.SecretReferences[0].PathBasename != "proxy-reference.json" {
		t.Fatalf("secret references = %#v", result.SecretReferences)
	}
	public, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"/etc/upmctl/secrets", "httpProxy" + "=", "proxy://"} {
		if strings.Contains(string(public), forbidden) {
			t.Fatalf("public init result leaked %q: %s", forbidden, public)
		}
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != environmentconfig.CanonicalFileMode {
		t.Fatalf("target identity = %s, want private regular 0600", info.Mode())
	}
	persisted, err := environmentconfig.LoadSource(target)
	if err != nil {
		t.Fatalf("LoadSource(target): %v", err)
	}
	persistedDigest, err := persisted.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if persistedDigest != result.ConfigDigest {
		t.Fatalf("persisted digest = %s, result digest = %s", persistedDigest, result.ConfigDigest)
	}
	if runner.calls != 0 {
		t.Fatalf("config init invoked runner %d times", runner.calls)
	}
	if _, err := os.Lstat(filepath.Join(directory, ".upmctl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config init created control state: %v", err)
	}
}

func TestInitEnvironmentConfigRejectsInvalidSourceWithoutPublishingOrEchoingInput(t *testing.T) {
	directory := realAppTempDir(t)
	secret := "customer-secret-should-never-appear"
	source := filepath.Join(directory, "invalid.yaml")
	target := filepath.Join(directory, "environment.json")
	if err := os.WriteFile(source, []byte("unknown-"+secret+": true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &countingRunner{}
	_, appErr := New(runner).InitEnvironmentConfig(context.Background(), ConfigInitRequest{File: target, Source: source})
	if appErr == nil || appErr.Code != "UPMCTL_CONFIG_INVALID" {
		t.Fatalf("error = %#v, want UPMCTL_CONFIG_INVALID", appErr)
	}
	if strings.Contains(appErr.Message, secret) || strings.Contains(string(mustJSON(t, appErr.Details)), secret) {
		t.Fatalf("invalid source error leaked untrusted key: %#v", appErr)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid init published target: %v", err)
	}
	if runner.calls != 0 {
		t.Fatalf("invalid init invoked runner %d times", runner.calls)
	}
}

func TestInitEnvironmentConfigMapsFileBoundariesWithoutSideEffects(t *testing.T) {
	directory := realAppTempDir(t)
	source := filepath.Join(directory, "source.json")
	if err := os.WriteFile(source, []byte(declarativeConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(directory, "existing.json")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &countingRunner{}
	_, appErr := New(runner).InitEnvironmentConfig(context.Background(), ConfigInitRequest{File: target, Source: source})
	if appErr == nil || appErr.Code != "UPMCTL_CONFIG_EXISTS" {
		t.Fatalf("existing target error = %#v, want UPMCTL_CONFIG_EXISTS", appErr)
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != "original" {
		t.Fatalf("existing target changed: contents=%q err=%v", contents, err)
	}
	link := filepath.Join(directory, "source-link.json")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	_, appErr = New(runner).InitEnvironmentConfig(context.Background(), ConfigInitRequest{File: filepath.Join(directory, "other.json"), Source: link})
	if appErr == nil || appErr.Code != "UPMCTL_CONFIG_SOURCE_UNSAFE" {
		t.Fatalf("symlink source error = %#v, want UPMCTL_CONFIG_SOURCE_UNSAFE", appErr)
	}
	if runner.calls != 0 {
		t.Fatalf("file-boundary rejection invoked runner %d times", runner.calls)
	}
}

func TestValidateEnvironmentConfigReturnsCompleteSafeInvalidResult(t *testing.T) {
	directory := realAppTempDir(t)
	secret := "do-not-echo-this-unknown-key"
	invalid := filepath.Join(directory, "invalid.yaml")
	if err := os.WriteFile(invalid, []byte("unknown-"+secret+": true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &countingRunner{}
	result, appErr := New(runner).ValidateEnvironmentConfig(context.Background(), invalid)
	if appErr != nil {
		t.Fatalf("ValidateEnvironmentConfig() error = %#v", appErr)
	}
	if result.Valid || len(result.Checks) != 5 || len(result.Findings) != 1 {
		t.Fatalf("invalid validation result = %#v", result)
	}
	if result.Findings[0].Code != "UNKNOWN" || result.Findings[0].Field != "/" {
		t.Fatalf("finding = %#v, want sanitized unknown field", result.Findings[0])
	}
	public := string(mustJSON(t, result))
	if strings.Contains(public, secret) {
		t.Fatalf("validation output leaked untrusted key: %s", public)
	}
	if runner.calls != 0 {
		t.Fatalf("config validate invoked runner %d times", runner.calls)
	}
}

func TestValidateEnvironmentConfigReturnsDigestAndDeferredChecks(t *testing.T) {
	directory := realAppTempDir(t)
	path := filepath.Join(directory, "environment.json")
	if err := os.WriteFile(path, []byte(declarativeConfigFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	result, appErr := New(&countingRunner{}).ValidateEnvironmentConfig(context.Background(), path)
	if appErr != nil || !result.Valid || !strings.HasPrefix(result.ConfigDigest, "sha256:") {
		t.Fatalf("validation = %#v, error = %#v", result, appErr)
	}
	if result.Checks[0].Status != "PASSED" || result.Checks[1].Status != "PASSED" {
		t.Fatalf("static checks = %#v", result.Checks)
	}
	for _, check := range result.Checks[2:] {
		if check.Status != "NOT_CHECKED" {
			t.Fatalf("live check = %#v, want NOT_CHECKED", check)
		}
	}
	if len(result.SecretReferences) != 1 || result.SecretReferences[0].PathBasename != "proxy-reference.json" {
		t.Fatalf("secret view = %#v", result.SecretReferences)
	}
}

func TestInitEnvironmentConfigHonorsCancelledContextBeforeFileAccess(t *testing.T) {
	directory := realAppTempDir(t)
	target := filepath.Join(directory, "environment.json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, appErr := New(&countingRunner{}).InitEnvironmentConfig(ctx, ConfigInitRequest{File: target, Source: filepath.Join(directory, "missing.json")})
	if appErr == nil || appErr.Code != "UPMCTL_INTERRUPTED" {
		t.Fatalf("error = %#v, want UPMCTL_INTERRUPTED", appErr)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled init touched target: %v", err)
	}
}

func realAppTempDir(t *testing.T) string {
	t.Helper()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	contents, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
