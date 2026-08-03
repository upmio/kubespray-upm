// Package clustervagrant provides the closed Vagrant command boundary for an
// already-admitted M1 cluster lifecycle step. It cannot create, destroy, or
// provision a VM, and it accepts neither user supplied arguments nor a shell.
package clustervagrant

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	ActionClusterStart   = "cluster.start"
	ActionClusterStop    = "cluster.stop"
	ActionClusterRestart = "cluster.restart"
	RiskR3               = "R3"
	Provider             = "libvirt"

	PhaseHalt  Phase = "halt"
	PhaseStart Phase = "start"

	StateRunningHealthy = "RUNNING_HEALTHY"
	StateStopped        = "STOPPED"

	HaltExecutionTimeout  = 5 * time.Minute
	StartExecutionTimeout = 30 * time.Minute
)

type Phase string

type Outcome string

const (
	OutcomeExited     Outcome = "EXITED"
	OutcomeStartError Outcome = "START_ERROR"
	OutcomeTimedOut   Outcome = "TIMED_OUT"
	OutcomeSignaled   Outcome = "SIGNALED"
	OutcomeUnknown    Outcome = "UNKNOWN"
)

var (
	ErrRunnerRequired      = errors.New("cluster vagrant executor: runner is required")
	ErrUnsupportedAction   = errors.New("cluster vagrant executor: unsupported action")
	ErrUnsupportedRisk     = errors.New("cluster vagrant executor: unsupported risk")
	ErrUnsupportedPhase    = errors.New("cluster vagrant executor: unsupported phase")
	ErrUnsupportedTarget   = errors.New("cluster vagrant executor: unsupported target")
	ErrTopologyNotBound    = errors.New("cluster vagrant executor: topology is not bound")
	ErrUnsupportedProvider = errors.New("cluster vagrant executor: unsupported provider")
	ErrTargetNotExisting   = errors.New("cluster vagrant executor: target does not already exist")
	ErrInvalidInitialState = errors.New("cluster vagrant executor: target initial state is invalid for phase")
	ErrInvalidExecutable   = errors.New("cluster vagrant executor: vagrant executable is invalid")
	ErrInvalidWorkspace    = errors.New("cluster vagrant executor: workspace is not canonical")
	ErrInvalidTimeout      = errors.New("cluster vagrant executor: timeout must equal the product constant")
)

var nodePattern = regexp.MustCompile(`^k8s-[1-8]$`)

// Environment is deliberately equivalent to the Vagrant mutation allowlist,
// but a distinct type prevents a caller from treating this executor as an
// interchangeable VM lifecycle dependency.
type Environment []string

type Request struct {
	Action            string
	RiskLevel         string
	Phase             Phase
	Provider          string
	Target            string
	TopologyBound     bool
	TargetExists      bool
	InitialState      string
	VagrantExecutable string
	Workspace         string
	Environment       Environment
	Timeout           time.Duration
}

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

type Executor struct{ runner runner.Runner }

func New(commandRunner runner.Runner) (*Executor, error) {
	if commandRunner == nil {
		return nil, ErrRunnerRequired
	}
	return &Executor{runner: runner.NewMutationRunner(commandRunner,
		"HOME", "LANG", "LC_ALL", "LIBVIRT_DEFAULT_URI", "LOGNAME", "PATH", "TMPDIR", "USER", "VAGRANT_HOME",
	)}, nil
}

// Execute invokes exactly one fixed Vagrant command. The caller must prove
// admission, ordering, fencing, and postconditions outside this boundary.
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
	args := []string{"halt", request.Target}
	if request.Phase == PhaseStart {
		args = []string{"up", request.Target, "--provider=libvirt", "--no-provision"}
	}
	runContext, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	value, err := e.runner.Run(runContext, runner.Command{
		Executable: request.VagrantExecutable, Args: args, Dir: request.Workspace,
		Env: append([]string(nil), request.Environment...), MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	})
	return classify(value, err), err
}

func validate(request Request) error {
	switch request.Action {
	case ActionClusterStart, ActionClusterStop, ActionClusterRestart:
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedAction, request.Action)
	}
	if request.RiskLevel != RiskR3 {
		return fmt.Errorf("%w: %q", ErrUnsupportedRisk, request.RiskLevel)
	}
	if request.Phase != PhaseHalt && request.Phase != PhaseStart {
		return fmt.Errorf("%w: %q", ErrUnsupportedPhase, request.Phase)
	}
	if !nodePattern.MatchString(request.Target) {
		return fmt.Errorf("%w: %q", ErrUnsupportedTarget, request.Target)
	}
	if !request.TopologyBound {
		return ErrTopologyNotBound
	}
	if request.Provider != Provider {
		return fmt.Errorf("%w: %q", ErrUnsupportedProvider, request.Provider)
	}
	if !request.TargetExists {
		return fmt.Errorf("%w: %s", ErrTargetNotExisting, request.Target)
	}
	wantState := StateRunningHealthy
	if request.Phase == PhaseStart {
		wantState = StateStopped
	}
	if request.InitialState != wantState {
		return fmt.Errorf("%w: got %q, want %q", ErrInvalidInitialState, request.InitialState, wantState)
	}
	if request.Timeout != timeoutFor(request.Phase) {
		return fmt.Errorf("%w: got %s, want %s", ErrInvalidTimeout, request.Timeout, timeoutFor(request.Phase))
	}
	if err := canonicalExecutable(request.VagrantExecutable); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidExecutable, err)
	}
	if err := canonicalDirectory(request.Workspace); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	return nil
}

func timeoutFor(phase Phase) time.Duration {
	if phase == PhaseStart {
		return StartExecutionTimeout
	}
	return HaltExecutionTimeout
}

func canonicalExecutable(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return errors.New("path must be canonical and not a symlink")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("path must be an executable regular file")
	}
	return nil
}

func canonicalDirectory(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return errors.New("path must be canonical and not a symlink")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return errors.New("path must be an available directory")
	}
	return nil
}

func classify(value runner.Result, runError error) Result {
	result := Result{Started: value.Started, Stdout: value.Stdout, Stderr: value.Stderr, StdoutTruncated: value.StdoutTruncated, StderrTruncated: value.StderrTruncated}
	switch {
	case errors.Is(runError, context.DeadlineExceeded):
		result.Outcome = OutcomeTimedOut
	case errors.Is(runError, context.Canceled):
		result.Outcome = OutcomeSignaled
	case runError == nil && value.Started:
		result.Outcome = OutcomeExited
		exitCode := value.ExitCode
		result.ExitCode = &exitCode
	case runError == nil:
		result.Outcome = OutcomeUnknown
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
