// Package vmstop implements the closed M1 mutation boundary for gracefully
// stopping one already drained managed VM. It is deliberately not responsible
// for cordon, drain, admission, journaling, or postcondition observation.
package vmstop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	ActionVMStop        = "vm.stop"
	ActionVMRestart     = "vm.restart"
	Provider            = "libvirt"
	RiskR2              = "R2"
	RiskR3              = "R3"
	RoleWorker          = "worker"
	RoleService         = "upm-service-worker"
	StateRunningHealthy = "RUNNING_HEALTHY"

	// ExecutionTimeout is a product constant. Callers cannot turn a graceful
	// halt into an unbounded operation or provide a CLI-specific timeout.
	ExecutionTimeout = 5 * time.Minute
	maxPathBytes     = 4096
)

type Outcome string

const (
	OutcomeExited     Outcome = "EXITED"
	OutcomeStartError Outcome = "START_ERROR"
	OutcomeTimedOut   Outcome = "TIMED_OUT"
	OutcomeSignaled   Outcome = "SIGNALED"
	OutcomeUnknown    Outcome = "UNKNOWN"
)

var (
	ErrRunnerRequired      = errors.New("vmstop executor: runner is required")
	ErrUnsupportedAction   = errors.New("vmstop executor: unsupported action")
	ErrUnsupportedTarget   = errors.New("vmstop executor: unsupported target")
	ErrUnsupportedRisk     = errors.New("vmstop executor: unsupported risk")
	ErrUnsupportedProvider = errors.New("vmstop executor: unsupported provider")
	ErrTargetRoleMismatch  = errors.New("vmstop executor: target role does not match the locked topology")
	ErrTargetNotExisting   = errors.New("vmstop executor: target does not already exist")
	ErrTargetNotHealthy    = errors.New("vmstop executor: target is not running healthy")
	ErrTargetNotCordoned   = errors.New("vmstop executor: target is not cordoned")
	ErrWorkloadsNotDrained = errors.New("vmstop executor: target workloads are not safely drained")
	ErrInvalidExecutable   = errors.New("vmstop executor: vagrant executable is invalid")
	ErrInvalidWorkspace    = errors.New("vmstop executor: workspace is not canonical")
	ErrInvalidTimeout      = errors.New("vmstop executor: timeout must equal the product constant")
)

var workerPattern = regexp.MustCompile(`^k8s-[3-8]$`)

type Environment []string

// Request contains only facts already admitted and durably journaled by the
// application layer. Requiring cordon and drain receipts again prevents this
// low-level boundary from being used as a generic Vagrant halt wrapper.
type Request struct {
	Action            string
	RiskLevel         string
	Provider          string
	Target            string
	TargetRole        string
	TargetExists      bool
	InitialState      string
	Cordoned          bool
	WorkloadsDrained  bool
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
		"HOME", "LANG", "LC_ALL", "LIBVIRT_DEFAULT_URI", "LOGNAME",
		"PATH", "TMPDIR", "USER", "VAGRANT_HOME",
	)}, nil
}

// Execute invokes exactly "vagrant halt NODE". It is the halt boundary for a
// vm.stop workflow and the stop phase of a Phase 3a vm.restart workflow. It
// never uses a shell, force flag, virsh mutation, provisioner, compensation,
// or caller-provided argv.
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
	value, err := e.runner.Run(runContext, runner.Command{
		Executable:     request.VagrantExecutable,
		Args:           []string{"halt", request.Target},
		Dir:            request.Workspace,
		Env:            append([]string(nil), request.Environment...),
		MaxOutputBytes: runner.DefaultMutationMaxOutputBytes,
	})
	return classify(value, err), err
}

func validate(request Request) error {
	switch {
	case request.Action != ActionVMStop && request.Action != ActionVMRestart:
		return fmt.Errorf("%w: %q", ErrUnsupportedAction, request.Action)
	case request.Provider != Provider:
		return fmt.Errorf("%w: %q", ErrUnsupportedProvider, request.Provider)
	case !supportedTarget(request.Target):
		return fmt.Errorf("%w: %q", ErrUnsupportedTarget, request.Target)
	case request.Action == ActionVMRestart && !workerPattern.MatchString(request.Target):
		return fmt.Errorf("%w: vm.restart is limited to Phase 3a ordinary Workers, got %q", ErrUnsupportedTarget, request.Target)
	case !roleAndRiskMatch(request.Target, request.TargetRole, request.RiskLevel):
		if request.RiskLevel != expectedRisk(request.Target) {
			return fmt.Errorf("%w: %q", ErrUnsupportedRisk, request.RiskLevel)
		}
		return fmt.Errorf("%w: %q", ErrTargetRoleMismatch, request.TargetRole)
	case !request.TargetExists:
		return fmt.Errorf("%w: %s", ErrTargetNotExisting, request.Target)
	case request.InitialState != StateRunningHealthy:
		return fmt.Errorf("%w: %q", ErrTargetNotHealthy, request.InitialState)
	case !request.Cordoned:
		return fmt.Errorf("%w: %s", ErrTargetNotCordoned, request.Target)
	case !request.WorkloadsDrained:
		return fmt.Errorf("%w: %s", ErrWorkloadsNotDrained, request.Target)
	case request.Timeout != ExecutionTimeout:
		return fmt.Errorf("%w: got %s, want %s", ErrInvalidTimeout, request.Timeout, ExecutionTimeout)
	}
	if err := validateExecutable(request.VagrantExecutable); err != nil {
		return err
	}
	if err := validateAbsoluteCleanPath(request.Workspace); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidWorkspace, err)
	}
	info, err := os.Lstat(request.Workspace)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: workspace must be an available directory", ErrInvalidWorkspace)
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

// validateExecutable binds Vagrant by a concrete filesystem identity rather
// than merely accepting an absolute-looking string. A symlinked executable,
// a symlink in its parent path, a missing file, or a non-executable regular
// file is rejected before a Runner can receive the request.
func validateExecutable(path string) error {
	if err := validateAbsoluteCleanPath(path); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidExecutable, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%w: executable must be an available regular executable file", ErrInvalidExecutable)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return fmt.Errorf("%w: executable must be canonical and must not be a symlink", ErrInvalidExecutable)
	}
	return nil
}

func validateAbsoluteCleanPath(path string) error {
	if path == "" || len(path) > maxPathBytes || !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("path is empty, oversized, invalid UTF-8, or contains control characters")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("path must be absolute and clean")
	}
	return nil
}

func supportedTarget(target string) bool {
	return target == "k8s-2" || workerPattern.MatchString(target)
}

func expectedRisk(target string) string {
	if target == "k8s-2" {
		return RiskR3
	}
	return RiskR2
}

func roleAndRiskMatch(target, role, risk string) bool {
	if target == "k8s-2" {
		return role == RoleService && risk == RiskR3
	}
	return workerPattern.MatchString(target) && role == RoleWorker && risk == RiskR2
}

func classify(value runner.Result, runError error) Result {
	result := Result{Started: value.Started, Stdout: value.Stdout, Stderr: value.Stderr,
		StdoutTruncated: value.StdoutTruncated, StderrTruncated: value.StderrTruncated}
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
