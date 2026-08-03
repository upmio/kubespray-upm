package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const DefaultMutationMaxOutputBytes int64 = 1 << 20

// TrustedMutationPath is the only PATH value permitted for commands that can
// mutate a managed environment.  Mutation commands otherwise run with a
// deliberately clean environment, but Vagrant's libvirt provider detection
// invokes helper binaries (notably virsh) through PATH.  Keep this value
// fixed and independent of the caller's shell so a user cannot redirect a
// mutation through an attacker-controlled directory.
const TrustedMutationPath = "/opt/vagrant/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// MutationRunner applies the non-optional process safety policy required for
// commands that can change the managed environment. It deliberately implements
// Runner so callers can use the same dependency boundary as read-only commands.
type MutationRunner struct {
	delegate       Runner
	allowedEnvKeys map[string]struct{}
}

// NewMutationRunner wraps delegate with the mutation safety policy. Environment
// keys are denied unless explicitly allowlisted; sensitive keys remain denied
// even if a caller accidentally includes them in allowedEnvKeys.
func NewMutationRunner(delegate Runner, allowedEnvKeys ...string) *MutationRunner {
	allowed := make(map[string]struct{}, len(allowedEnvKeys))
	for _, key := range allowedEnvKeys {
		allowed[key] = struct{}{}
	}
	return &MutationRunner{delegate: delegate, allowedEnvKeys: allowed}
}

func (r *MutationRunner) Run(ctx context.Context, command Command) (Result, error) {
	if r == nil || r.delegate == nil {
		return Result{}, errors.New("runner: mutation delegate is required")
	}
	if !filepath.IsAbs(command.Executable) {
		return Result{}, fmt.Errorf("runner: mutation executable must be an absolute path: %q", command.Executable)
	}
	if err := validateCanonicalDir(command.Dir); err != nil {
		return Result{}, err
	}
	if err := r.validateEnvironment(command.Env); err != nil {
		return Result{}, err
	}
	if command.MaxOutputBytes < 0 {
		return Result{}, errors.New("runner: mutation max output bytes must not be negative")
	}

	command.CleanEnv = true
	command.RequireAbsoluteExecutable = true
	if command.MaxOutputBytes == 0 || command.MaxOutputBytes > DefaultMutationMaxOutputBytes {
		command.MaxOutputBytes = DefaultMutationMaxOutputBytes
	}
	return r.delegate.Run(ctx, command)
}

func validateCanonicalDir(dir string) error {
	if dir == "" {
		return errors.New("runner: mutation working directory is required")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("runner: mutation working directory must be absolute: %q", dir)
	}
	if filepath.Clean(dir) != dir {
		return fmt.Errorf("runner: mutation working directory must be clean: %q", dir)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("runner: resolve mutation working directory %q: %w", dir, err)
	}
	if resolved != dir {
		return fmt.Errorf("runner: mutation working directory must be canonical: got %q, canonical %q", dir, resolved)
	}
	return nil
}

func (r *MutationRunner) validateEnvironment(environment []string) error {
	seen := make(map[string]struct{}, len(environment))
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return fmt.Errorf("runner: invalid mutation environment entry for key %q", key)
		}
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf("runner: duplicate mutation environment key %q", key)
		}
		seen[key] = struct{}{}
		if isSensitiveEnvironmentKey(key) {
			return fmt.Errorf("runner: sensitive mutation environment key %q is forbidden", key)
		}
		if _, allowed := r.allowedEnvKeys[key]; !allowed {
			return fmt.Errorf("runner: mutation environment key %q is not allowlisted", key)
		}
		if key == "PATH" && value != TrustedMutationPath {
			return fmt.Errorf("runner: mutation PATH must equal the trusted fixed path")
		}
	}
	return nil
}

func isSensitiveEnvironmentKey(key string) bool {
	upper := strings.ToUpper(key)
	if upper == "VAGRANT_CWD" || upper == "VAGRANT_VAGRANTFILE" ||
		upper == "KUBECONFIG" || upper == "DOCKER_CONFIG" || upper == "NETRC" {
		return true
	}
	for _, marker := range []string{
		"PROXY",
		"AUTH",
		"COOKIE",
		"TOKEN",
		"PASSWORD",
		"PASSWD",
		"SECRET",
		"CREDENTIAL",
		"API_KEY",
		"ACCESS_KEY",
		"PRIVATE_KEY",
	} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}
