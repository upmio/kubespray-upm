// Package vagrantlock serializes upmctl-owned Vagrant access per canonical
// workspace. Vagrant/libvirt can return partial or non-zero status output when
// two CLI processes enter the same workspace concurrently, so every product
// Vagrant invocation must pass through this boundary.
//
// The lock is an advisory flock on the already-existing workspace directory.
// It creates no workspace state, allowing read-only observation to remain
// read-only while still coordinating separate local upmctl processes.
package vagrantlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

const (
	defaultWaitLimit     = 30 * time.Second
	defaultRetryInterval = 10 * time.Millisecond
)

var (
	// ErrBusy means another local upmctl process is currently using Vagrant for
	// this workspace. It wraps the context timeout or cancellation when one
	// ended the wait.
	ErrBusy = errors.New("Vagrant workspace access is busy")
	// ErrWorkspace means the workspace cannot safely provide a stable local
	// locking identity.
	ErrWorkspace = errors.New("Vagrant workspace access is unsafe")
	// ErrRunnerRequired is returned only for an invalid wrapper construction.
	ErrRunnerRequired = errors.New("Vagrant workspace access runner is required")
)

type heldWorkspaceKey struct{}

type serializingRunner struct {
	delegate runner.Runner
}

// NewSerializingRunner decorates a Runner so only Vagrant commands are
// serialized. All other external commands retain their existing execution
// semantics. A Vagrant command without a workspace directory is rejected
// rather than accidentally sharing an undefined lock identity.
func NewSerializingRunner(delegate runner.Runner) runner.Runner {
	return &serializingRunner{delegate: delegate}
}

func (r *serializingRunner) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	if r == nil || r.delegate == nil {
		return runner.Result{ExitCode: -1}, ErrRunnerRequired
	}
	if !isVagrant(command.Executable) {
		return r.delegate.Run(ctx, command)
	}
	if command.Dir == "" {
		return runner.Result{ExitCode: -1}, fmt.Errorf("%w: Vagrant command has no workspace directory", ErrWorkspace)
	}
	var result runner.Result
	// Mutation executors already supply their product-bounded command context.
	// Do not shorten that window here: a queued Vagrant command should wait for
	// an in-flight upmctl Vagrant command rather than manufacture a terminal
	// operation failure solely because access was momentarily contended.
	err := withWorkspace(ctx, command.Dir, 0, func(lockedContext context.Context) error {
		var runErr error
		result, runErr = r.delegate.Run(lockedContext, command)
		return runErr
	})
	return result, err
}

// WithWorkspace holds exclusive Vagrant access for the duration of run. It is
// reentrant only through the context it supplies to run, which lets a single
// higher-level VM observation hold one coherent Vagrant window while the
// serialized Runner continues to protect individual mutation commands.
func WithWorkspace(ctx context.Context, workspace string, run func(context.Context) error) error {
	return withWorkspace(ctx, workspace, defaultWaitLimit, run)
}

func withWorkspace(ctx context.Context, workspace string, waitLimit time.Duration, run func(context.Context) error) error {
	if ctx == nil {
		return fmt.Errorf("%w: context is nil", ErrWorkspace)
	}
	if run == nil {
		return fmt.Errorf("%w: callback is nil", ErrWorkspace)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}

	canonical, directory, err := openCanonicalWorkspace(workspace)
	if err != nil {
		return err
	}
	defer directory.Close()

	if held, _ := ctx.Value(heldWorkspaceKey{}).(string); held == canonical {
		return run(ctx)
	}
	if err := acquire(ctx, directory, waitLimit); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(directory.Fd()), syscall.LOCK_UN) }()

	// Revalidate after the flock is held: if a path replacement raced the open,
	// do not use the old inode as the coordination point for a new workspace.
	current, err := canonicalWorkspace(workspace)
	if err != nil || current != canonical {
		if err == nil {
			err = errors.New("workspace path changed while acquiring Vagrant access")
		}
		return fmt.Errorf("%w: %v", ErrWorkspace, err)
	}
	return run(context.WithValue(ctx, heldWorkspaceKey{}, canonical))
}

func isVagrant(executable string) bool {
	return filepath.Base(filepath.Clean(executable)) == "vagrant"
}

func openCanonicalWorkspace(workspace string) (string, *os.File, error) {
	canonical, err := canonicalWorkspace(workspace)
	if err != nil {
		return "", nil, err
	}
	directory, err := os.Open(canonical)
	if err != nil {
		return "", nil, fmt.Errorf("%w: open workspace: %v", ErrWorkspace, err)
	}
	info, err := directory.Stat()
	if err != nil {
		_ = directory.Close()
		return "", nil, fmt.Errorf("%w: stat workspace descriptor: %v", ErrWorkspace, err)
	}
	pathInfo, err := os.Lstat(canonical)
	if err != nil || pathInfo.Mode()&os.ModeSymlink != 0 || !pathInfo.IsDir() || !os.SameFile(info, pathInfo) {
		_ = directory.Close()
		return "", nil, fmt.Errorf("%w: workspace identity changed while opening", ErrWorkspace)
	}
	return canonical, directory, nil
}

func canonicalWorkspace(workspace string) (string, error) {
	if workspace == "" {
		return "", fmt.Errorf("%w: workspace is empty", ErrWorkspace)
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("%w: resolve workspace: %v", ErrWorkspace, err)
	}
	absolute = filepath.Clean(absolute)
	info, err := os.Lstat(absolute)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: workspace is not a real directory", ErrWorkspace)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("%w: resolve canonical workspace: %v", ErrWorkspace, err)
	}
	canonical = filepath.Clean(canonical)
	canonicalInfo, err := os.Lstat(canonical)
	if err != nil || canonicalInfo.Mode()&os.ModeSymlink != 0 || !canonicalInfo.IsDir() || !os.SameFile(info, canonicalInfo) {
		return "", fmt.Errorf("%w: canonical workspace identity is unstable", ErrWorkspace)
	}
	return canonical, nil
}

func acquire(ctx context.Context, directory *os.File, waitLimit time.Duration) error {
	waitContext := ctx
	cancel := func() {}
	if waitLimit > 0 {
		waitContext, cancel = context.WithTimeout(ctx, waitLimit)
	}
	defer cancel()
	for {
		if err := waitContext.Err(); err != nil {
			if callerErr := ctx.Err(); callerErr != nil {
				return fmt.Errorf("%w: %w", ErrBusy, callerErr)
			}
			return ErrBusy
		}
		err := syscall.Flock(int(directory.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return fmt.Errorf("%w: acquire workspace flock: %v", ErrWorkspace, err)
		}
		timer := time.NewTimer(defaultRetryInterval)
		select {
		case <-waitContext.Done():
			if !timer.Stop() {
				<-timer.C
			}
			if callerErr := ctx.Err(); callerErr != nil {
				return fmt.Errorf("%w: %w", ErrBusy, callerErr)
			}
			return ErrBusy
		case <-timer.C:
		}
	}
}

var _ runner.Runner = (*serializingRunner)(nil)
