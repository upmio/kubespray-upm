package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestExecRunnerPreservesArgumentsWithoutShellExpansion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("printf fixture requires a Unix userspace")
	}
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable: "printf",
		Args:       []string{"%s", "$HOME;echo unsafe"},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "$HOME;echo unsafe" {
		t.Fatalf("Stdout = %q, want literal argument", result.Stdout)
	}
	if !result.Started {
		t.Fatal("Started = false, want true")
	}
}

func TestExecRunnerCleanEnvironmentDoesNotInheritParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("env fixture requires a Unix userspace")
	}
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("LookPath(env): %v", err)
	}
	envPath, err = filepath.Abs(envPath)
	if err != nil {
		t.Fatalf("Abs(env): %v", err)
	}

	t.Setenv("UPMCTL_RUNNER_PARENT_SECRET", "must-not-be-inherited")
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable:                envPath,
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		Env:                       []string{"UPMCTL_RUNNER_ALLOWED=value"},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "UPMCTL_RUNNER_ALLOWED=value\n" {
		t.Fatalf("Stdout = %q, want only explicitly allowed environment", result.Stdout)
	}
	if strings.Contains(result.Stdout, "UPMCTL_RUNNER_PARENT_SECRET") {
		t.Fatalf("Stdout leaked inherited environment: %q", result.Stdout)
	}
}

func TestExecRunnerEmptyCleanEnvironmentDoesNotInheritParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("env fixture requires a Unix userspace")
	}
	envPath, err := exec.LookPath("env")
	if err != nil {
		t.Fatalf("LookPath(env): %v", err)
	}
	envPath, err = filepath.Abs(envPath)
	if err != nil {
		t.Fatalf("Abs(env): %v", err)
	}

	t.Setenv("UPMCTL_RUNNER_PARENT_SECRET", "must-not-be-inherited")
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable:                envPath,
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "" {
		t.Fatalf("Stdout = %q, want empty environment", result.Stdout)
	}
}

func TestExecRunnerRequiresAbsoluteExecutableBeforeStart(t *testing.T) {
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable:                "printf",
		Args:                      []string{"must-not-run"},
		RequireAbsoluteExecutable: true,
	})
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("Run() error = %v, want absolute path validation error", err)
	}
	if result.Started {
		t.Fatal("Started = true, want false for validation failure")
	}
}

func TestExecRunnerLimitsEachOutputStream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh fixture requires a Unix userspace")
	}
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable:                "/bin/sh",
		Args:                      []string{"-c", "printf 123456789; printf abcdefghi >&2"},
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            5,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "12345" || !result.StdoutTruncated {
		t.Fatalf("stdout = %q truncated=%v, want first 5 bytes and truncated", result.Stdout, result.StdoutTruncated)
	}
	if result.Stderr != "abcde" || !result.StderrTruncated {
		t.Fatalf("stderr = %q truncated=%v, want first 5 bytes and truncated", result.Stderr, result.StderrTruncated)
	}
}

func TestExecRunnerExactOutputLimitIsNotTruncated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("printf fixture requires a Unix userspace")
	}
	result, err := NewExecRunner().Run(context.Background(), Command{
		Executable:     "/usr/bin/printf",
		Args:           []string{"12345"},
		MaxOutputBytes: 5,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if result.Stdout != "12345" || result.StdoutTruncated {
		t.Fatalf("stdout = %q truncated=%v, want exact untruncated output", result.Stdout, result.StdoutTruncated)
	}
}

func TestExecRunnerCancellationKillsProcessGroupAndWaits(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("process-group cancellation is supported on darwin and linux")
	}
	marker := filepath.Join(t.TempDir(), "descendant-survived")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	startedAt := time.Now()
	result, err := NewExecRunner().Run(ctx, Command{
		Executable:                "/bin/sh",
		Args:                      []string{"-c", "(sleep 0.30; touch \"$1\") & wait", "runner-test", marker},
		CleanEnv:                  true,
		RequireAbsoluteExecutable: true,
		MaxOutputBytes:            1024,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run() error = %v, want context.DeadlineExceeded", err)
	}
	if !result.Started || result.ExitCode != -1 {
		t.Fatalf("result = %+v, want started interrupted process", result)
	}
	if elapsed := time.Since(startedAt); elapsed > time.Second {
		t.Fatalf("Run() took %v after cancellation, want process group killed and waited promptly", elapsed)
	}

	time.Sleep(400 * time.Millisecond)
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("descendant marker stat error = %v, descendant was not killed", statErr)
	}
}
