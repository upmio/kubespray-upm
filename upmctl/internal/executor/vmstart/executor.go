// Package vmstart implements the closed Phase 2b2b1 mutation boundary for
// starting one existing ordinary Worker VM.
package vmstart

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	ActionVMStart = "vm.start"
	// ActionVMRestart is intentionally not a generic restart command. It
	// authorizes the same fixed no-provision Vagrant up boundary only after a
	// separate lifecycle workflow has durably proved the target was stopped.
	ActionVMRestart = "vm.restart"
	RiskR1          = "R1"
	RiskR2          = "R2"
	Provider        = "libvirt"
	RoleWorker      = "worker"
	StateStopped    = "STOPPED"

	MaxExecutionTimeout = time.Hour
)

// Outcome is the process-level fact returned by the mutation runner. It does
// not classify the final VM state; the caller must perform a fresh targeted
// observation before choosing an Operation terminal status.
type Outcome string

const (
	OutcomeExited     Outcome = "EXITED"
	OutcomeStartError Outcome = "START_ERROR"
	OutcomeTimedOut   Outcome = "TIMED_OUT"
	OutcomeSignaled   Outcome = "SIGNALED"
	OutcomeUnknown    Outcome = "UNKNOWN"
)

var (
	ErrRunnerRequired      = errors.New("vmstart executor: runner is required")
	ErrUnsupportedAction   = errors.New("vmstart executor: unsupported action")
	ErrUnsupportedTarget   = errors.New("vmstart executor: unsupported target")
	ErrUnsupportedRisk     = errors.New("vmstart executor: unsupported risk")
	ErrUnsupportedProvider = errors.New("vmstart executor: unsupported provider")
	ErrTargetNotWorker     = errors.New("vmstart executor: target is not an ordinary worker")
	ErrTargetNotExisting   = errors.New("vmstart executor: target does not already exist")
	ErrTargetNotStopped    = errors.New("vmstart executor: target is not stopped")
	ErrInvalidExecutable   = errors.New("vmstart executor: vagrant executable is invalid")
	ErrInvalidWorkspace    = errors.New("vmstart executor: workspace is not canonical")
	ErrInvalidTimeout      = errors.New("vmstart executor: timeout is invalid")
)

var workerPattern = regexp.MustCompile(`^k8s-[3-8]$`)

// Environment is supplied by the validated installation configuration. Keys
// outside this fixed allowlist are rejected by runner.MutationRunner. The
// slice is never combined with the parent process environment.
type Environment []string

// Request contains only closed, already-admitted execution facts. Exists and
// InitialState are deliberately repeated here as a final defense against using
// vm.start as an implicit create, recreate, or transition command.
type Request struct {
	Action            string
	RiskLevel         string
	Provider          string
	Target            string
	TargetRole        string
	TargetExists      bool
	InitialState      string
	VagrantExecutable string
	Workspace         string
	Environment       Environment
	Timeout           time.Duration
}

// Result preserves bounded command evidence and classifies how process
// execution ended. ExitCode is set only for OutcomeExited; it distinguishes a
// successful exit from a non-zero exit without treating either as VM health.
type Result struct {
	Outcome         Outcome
	ExitCode        *int
	Started         bool
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

func (r Result) SuccessfulExit() bool {
	return r.Outcome == OutcomeExited && r.ExitCode != nil && *r.ExitCode == 0
}

type Executor struct {
	runner runner.Runner
}

// New installs the non-optional mutation policy around commandRunner. Callers
// cannot accidentally obtain a PATH-resolving, inherited-environment executor.
func New(commandRunner runner.Runner) (*Executor, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Executor{runner: runner.NewMutationRunner(commandRunner,
		"HOME",
		"LANG",
		"LC_ALL",
		"LIBVIRT_DEFAULT_URI",
		"LOGNAME",
		"PATH",
		"TMPDIR",
		"USER",
		"VAGRANT_HOME",
	)}, nil
}

// Execute performs exactly one direct process invocation after all closed
// executor checks pass. It never runs a shell, provisioner, legacy script,
// kubectl write, SSH command, or compensation action.
func (e *Executor) Execute(ctx context.Context, request Request) (Result, error) {
	if e == nil || e.runner == nil {
		return Result{Outcome: OutcomeStartError}, ErrRunnerRequired
	}
	if err := validate(request); err != nil {
		return Result{Outcome: OutcomeStartError}, err
	}
	if err := ctx.Err(); err != nil {
		return classify(runner.Result{ExitCode: -1}, err), err
	}

	runContext, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()

	runnerResult, err := e.runner.Run(runContext, runner.Command{
		Executable:     request.VagrantExecutable,
		Args:           []string{"up", request.Target, "--provider=libvirt", "--no-provision"},
		Dir:            request.Workspace,
		Env:            append([]string(nil), request.Environment...),
		MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	})
	return classify(runnerResult, err), err
}

func validate(request Request) error {
	switch {
	case request.Action != ActionVMStart && request.Action != ActionVMRestart:
		return fmt.Errorf("%w: %q", ErrUnsupportedAction, request.Action)
	case !workerPattern.MatchString(request.Target):
		return fmt.Errorf("%w: %q", ErrUnsupportedTarget, request.Target)
	case request.Action == ActionVMStart && request.RiskLevel != RiskR1:
		return fmt.Errorf("%w: %q", ErrUnsupportedRisk, request.RiskLevel)
	case request.Action == ActionVMRestart && request.RiskLevel != RiskR2:
		return fmt.Errorf("%w: %q", ErrUnsupportedRisk, request.RiskLevel)
	case request.Provider != Provider:
		return fmt.Errorf("%w: %q", ErrUnsupportedProvider, request.Provider)
	case request.TargetRole != RoleWorker:
		return fmt.Errorf("%w: %q", ErrTargetNotWorker, request.TargetRole)
	case !request.TargetExists:
		return fmt.Errorf("%w: %s", ErrTargetNotExisting, request.Target)
	case request.InitialState != StateStopped:
		return fmt.Errorf("%w: %q", ErrTargetNotStopped, request.InitialState)
	case !filepath.IsAbs(request.VagrantExecutable) || filepath.Clean(request.VagrantExecutable) != request.VagrantExecutable:
		return fmt.Errorf("%w: %q must be an absolute clean path", ErrInvalidExecutable, request.VagrantExecutable)
	case request.Timeout <= 0 || request.Timeout > MaxExecutionTimeout:
		return fmt.Errorf("%w: %s is outside (0,%s]", ErrInvalidTimeout, request.Timeout, MaxExecutionTimeout)
	}

	if request.Workspace == "" || !filepath.IsAbs(request.Workspace) || filepath.Clean(request.Workspace) != request.Workspace {
		return fmt.Errorf("%w: %q must be an absolute clean path", ErrInvalidWorkspace, request.Workspace)
	}
	canonical, err := filepath.EvalSymlinks(request.Workspace)
	if err != nil {
		return fmt.Errorf("%w: resolve %q: %v", ErrInvalidWorkspace, request.Workspace, err)
	}
	if canonical != request.Workspace {
		return fmt.Errorf("%w: got %q, canonical %q", ErrInvalidWorkspace, request.Workspace, canonical)
	}
	return nil
}

func classify(value runner.Result, runError error) Result {
	result := Result{
		Started:         value.Started,
		Stdout:          value.Stdout,
		Stderr:          value.Stderr,
		StdoutTruncated: value.StdoutTruncated,
		StderrTruncated: value.StderrTruncated,
	}

	switch {
	case errors.Is(runError, context.DeadlineExceeded):
		result.Outcome = OutcomeTimedOut
	case errors.Is(runError, context.Canceled):
		result.Outcome = OutcomeSignaled
	case runError == nil:
		if value.Started {
			result.Outcome = OutcomeExited
			exitCode := value.ExitCode
			result.ExitCode = &exitCode
		} else {
			result.Outcome = OutcomeUnknown
		}
	case value.Started && value.ExitCode >= 0:
		result.Outcome = OutcomeExited
		exitCode := value.ExitCode
		result.ExitCode = &exitCode
	case !value.Started:
		result.Outcome = OutcomeStartError
	default:
		result.Outcome = OutcomeUnknown
	}
	return result
}
