package terminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
)

var interactiveNodePattern = regexp.MustCompile(`^k8s-[1-8]$`)

// RunVagrantSSH is the only interactive infrastructure command exposed by
// upmctl. The caller supplies an already observed, managed node; this helper
// adds no command, stdin script, sudo, or arbitrary argv. Both input and
// output are bound to the real controlling terminal so a pipe, CI job, Skill,
// or MCP caller cannot turn it into a non-interactive remote shell.
func RunVagrantSSH(ctx context.Context, executable, workspace, node string, environment []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !interactiveNodePattern.MatchString(node) {
		return fmt.Errorf("terminal: unsupported VM name %q", node)
	}
	if err := canonicalExecutable(executable); err != nil {
		return fmt.Errorf("terminal: invalid Vagrant executable: %w", err)
	}
	if err := canonicalDirectory(workspace); err != nil {
		return fmt.Errorf("terminal: invalid workspace: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	tty, err := os.OpenFile(controllingTTY, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("terminal: open controlling tty: %w", err)
	}
	defer tty.Close()
	if err := validateEndpoint("interactive", tty); err != nil {
		return err
	}

	command := exec.Command(executable, "ssh", node)
	command.Dir = workspace
	command.Env = append([]string(nil), environment...)
	command.Stdin = tty
	command.Stdout = tty
	command.Stderr = tty
	if err := command.Start(); err != nil {
		return fmt.Errorf("terminal: start Vagrant SSH: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return fmt.Errorf("terminal: Vagrant SSH exited with code %d: %w", exitErr.ExitCode(), err)
			}
			return fmt.Errorf("terminal: Vagrant SSH failed: %w", err)
		}
		return nil
	case <-ctx.Done():
		_ = command.Process.Kill()
		<-done
		return ctx.Err()
	}
}

func canonicalExecutable(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be an absolute clean path")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("path must be a canonical executable regular file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != path {
		return errors.New("path must not be a symlink")
	}
	return nil
}

func canonicalDirectory(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be an absolute clean directory")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("path must be a canonical directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.Clean(resolved) != path {
		return errors.New("path must not be a symlink")
	}
	return nil
}
