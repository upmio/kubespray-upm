package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

type Command struct {
	Executable                string
	Args                      []string
	Dir                       string
	Env                       []string
	CleanEnv                  bool
	RequireAbsoluteExecutable bool
	MaxOutputBytes            int64
}

type Result struct {
	Stdout          string
	Stderr          string
	ExitCode        int
	Started         bool
	StdoutTruncated bool
	StderrTruncated bool
}

type Runner interface {
	Run(ctx context.Context, command Command) (Result, error)
}

type ExecRunner struct{}

func NewExecRunner() *ExecRunner {
	return &ExecRunner{}
}

func (r *ExecRunner) Run(ctx context.Context, command Command) (Result, error) {
	if command.Executable == "" {
		return Result{}, errors.New("runner: executable is required")
	}
	if command.RequireAbsoluteExecutable && !filepath.IsAbs(command.Executable) {
		return Result{}, fmt.Errorf("runner: executable must be an absolute path: %q", command.Executable)
	}
	if command.MaxOutputBytes < 0 {
		return Result{}, errors.New("runner: max output bytes must not be negative")
	}
	if err := ctx.Err(); err != nil {
		return Result{ExitCode: -1}, fmt.Errorf("runner: execute %s: %w", command.Executable, err)
	}

	// Cancellation is handled below instead of by exec.CommandContext. That lets
	// us terminate the whole process group and reap the direct child before Run
	// returns, rather than leaving descendants behind after a mutation timeout.
	cmd := exec.Command(command.Executable, command.Args...)
	cmd.Dir = command.Dir
	if command.CleanEnv {
		// A nil exec.Cmd.Env inherits the parent process environment. Allocate an
		// explicitly non-nil slice even when the requested clean environment is
		// empty so mutation commands cannot accidentally inherit credentials.
		cmd.Env = make([]string, len(command.Env))
		copy(cmd.Env, command.Env)
	} else if command.Env != nil {
		cmd.Env = append(os.Environ(), command.Env...)
	}
	configureProcessGroup(cmd)

	stdout := newLimitedBuffer(command.MaxOutputBytes)
	stderr := newLimitedBuffer(command.MaxOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		result := buildResult(stdout, stderr, -1, false)
		return result, fmt.Errorf("runner: execute %s: %w", command.Executable, err)
	}

	waited := make(chan error, 1)
	go func() {
		waited <- cmd.Wait()
	}()

	var err error
	select {
	case err = <-waited:
	case <-ctx.Done():
		// Prefer a completed result if process exit and cancellation raced.
		select {
		case err = <-waited:
		default:
			_ = killProcessGroup(cmd)
			<-waited
			result := buildResult(stdout, stderr, -1, true)
			return result, fmt.Errorf("runner: execute %s: %w", command.Executable, ctx.Err())
		}
	}

	result := buildResult(stdout, stderr, 0, true)
	if err == nil {
		return result, nil
	}

	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		result.ExitCode = exitError.ExitCode()
		return result, fmt.Errorf("runner: %s exited with code %d: %w", command.Executable, result.ExitCode, err)
	}

	result.ExitCode = -1
	return result, fmt.Errorf("runner: execute %s: %w", command.Executable, err)
}

func buildResult(stdout, stderr *limitedBuffer, exitCode int, started bool) Result {
	return Result{
		Stdout:          stdout.String(),
		Stderr:          stderr.String(),
		ExitCode:        exitCode,
		Started:         started,
		StdoutTruncated: stdout.Truncated(),
		StderrTruncated: stderr.Truncated(),
	}
}

// limitedBuffer retains the first limit bytes while continuing to accept all
// writes. A zero limit means unlimited output for compatibility with existing
// read-only callers.
type limitedBuffer struct {
	buffer    bytes.Buffer
	limit     int64
	written   int64
	truncated bool
}

func newLimitedBuffer(limit int64) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	inputLen := len(p)
	if b.limit == 0 {
		_, err := b.buffer.Write(p)
		b.written += int64(inputLen)
		return inputLen, err
	}

	remaining := b.limit - b.written
	if remaining > 0 {
		toWrite := int64(len(p))
		if toWrite > remaining {
			toWrite = remaining
		}
		if _, err := b.buffer.Write(p[:toWrite]); err != nil {
			return 0, err
		}
	}
	b.written += int64(inputLen)
	if b.written > b.limit {
		b.truncated = true
	}
	return inputLen, nil
}

func (b *limitedBuffer) String() string {
	return b.buffer.String()
}

func (b *limitedBuffer) Truncated() bool {
	return b.truncated
}

var _ io.Writer = (*limitedBuffer)(nil)
