// Package envlock serializes mutating operations for one managed environment.
//
// Locks are local-host, local-filesystem advisory locks. The persistent lock
// file is deliberately not treated as ownership evidence: ownership exists
// only while the process holds flock(2) on the opened file descriptor.
package envlock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	directoryMode        = os.FileMode(0o700)
	fileMode             = os.FileMode(0o600)
	defaultWaitLimit     = 30 * time.Second
	defaultRetryInterval = 10 * time.Millisecond
	lockFilename         = "holder.lock"
	fencingDirectory     = "fencing"
	tokenSuffix          = ".token"
	tokenWidth           = 20
)

var (
	environmentIDPattern = regexp.MustCompile(`^env-[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tokenNamePattern     = regexp.MustCompile(`^[0-9]{20}\.token$`)

	// ErrUnsafe reports a path, filesystem, permission, identity, or persisted
	// token anomaly. Callers must repair or re-observe the environment before
	// retrying a mutation.
	ErrUnsafe = errors.New("unsafe environment lock state")
	// ErrBusy reports that the environment lock was not acquired before the
	// bounded wait ended. The returned error also wraps the context error when
	// cancellation or a deadline ended the wait.
	ErrBusy = errors.New("environment lock busy")
)

// Locker is bound to the canonical identity of one workspace/environment
// pair. A Locker is safe for concurrent use.
type Locker struct {
	workspace   string
	environment string
	lockID      string
	workspaceID os.FileInfo
	waitLimit   time.Duration
	retry       time.Duration
}

// Lease represents a held exclusive environment lock. Its exported identity
// fields are immutable. Release is safe to call repeatedly and concurrently.
type Lease struct {
	LockID        string
	Token         uint64
	Workspace     string
	EnvironmentID string

	file        *os.File
	workspaceID os.FileInfo
	lockPath    string
	releaseMu   sync.Mutex
	released    bool
	releaseErr  error
}

// ProbeLease holds the same exclusive flock as Lease but deliberately has no
// fencing token. It lets callers re-read and validate mutable admission state
// under serialization without turning a rejected precondition into a durable
// mutation. Promote is the only way to issue a token and transfer ownership to
// a normal Lease.
type ProbeLease struct {
	LockID        string
	Workspace     string
	EnvironmentID string

	file        *os.File
	workspaceID os.FileInfo
	lockPath    string
	releaseMu   sync.Mutex
	released    bool
	releaseErr  error
}

// New validates workspace and binds a Locker to its canonical filesystem
// identity. Symlink workspace entries and non-local filesystems are rejected.
func New(workspace, environmentID string) (*Locker, error) {
	if !environmentIDPattern.MatchString(environmentID) {
		return nil, fmt.Errorf("%w: invalid environment ID %q", ErrUnsafe, environmentID)
	}
	canonical, identity, err := canonicalWorkspace(workspace)
	if err != nil {
		return nil, err
	}
	if err := requireLocalFilesystem(canonical); err != nil {
		return nil, err
	}
	return &Locker{
		workspace: canonical, environment: environmentID, workspaceID: identity,
		lockID:    deriveLockID(canonical, environmentID),
		waitLimit: defaultWaitLimit, retry: defaultRetryInterval,
	}, nil
}

// Acquire is a convenience wrapper around New followed by Locker.Acquire.
func Acquire(ctx context.Context, workspace, environmentID string) (*Lease, error) {
	locker, err := New(workspace, environmentID)
	if err != nil {
		return nil, err
	}
	return locker.Acquire(ctx)
}

// CanonicalWorkspace returns the path identity to which this Locker is bound.
func (l *Locker) CanonicalWorkspace() string {
	if l == nil {
		return ""
	}
	return l.workspace
}

// EnvironmentID returns the environment identity to which this Locker is
// bound.
func (l *Locker) EnvironmentID() string {
	if l == nil {
		return ""
	}
	return l.environment
}

// Acquire waits for an exclusive local flock and promotes it to a fenced
// mutation Lease. Waiting is bounded by both ctx and an internal safety limit.
// No fencing token is issued unless the flock is held and all paths have been
// revalidated.
func (l *Locker) Acquire(ctx context.Context) (*Lease, error) {
	probe, err := l.AcquireProbe(ctx)
	if err != nil {
		return nil, err
	}
	lease, promoteErr := probe.Promote()
	if promoteErr == nil {
		return lease, nil
	}
	if releaseErr := probe.Release(); releaseErr != nil {
		return nil, errors.Join(promoteErr, releaseErr)
	}
	return nil, promoteErr
}

// AcquireProbe waits for the same exclusive local flock as Acquire but does
// not issue a fencing token. Callers must either Release it after read-only
// admission checks or Promote it immediately before an authorized mutation.
func (l *Locker) AcquireProbe(ctx context.Context) (*ProbeLease, error) {
	if l == nil || l.workspace == "" || l.environment == "" || l.lockID == "" || l.workspaceID == nil {
		return nil, fmt.Errorf("%w: locker is not initialized", ErrUnsafe)
	}
	if ctx == nil {
		return nil, fmt.Errorf("%w: context is nil", ErrUnsafe)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBusy, err)
	}

	waitCtx := ctx
	cancel := func() {}
	if l.waitLimit > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, l.waitLimit)
	}
	defer cancel()

	environmentDir, err := l.prepareDirectories()
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(environmentDir, lockFilename)
	lockFile, err := openLockFile(lockPath)
	if err != nil {
		return nil, err
	}
	locked := false
	defer func() {
		if !locked {
			_ = lockFile.Close()
		}
	}()

	if err := waitForFlock(waitCtx, lockFile, l.retry); err != nil {
		return nil, err
	}
	locked = true
	failed := true
	defer func() {
		if failed {
			_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
			_ = lockFile.Close()
		}
	}()
	if err := waitCtx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBusy, err)
	}

	if err := l.revalidate(environmentDir, lockPath, lockFile); err != nil {
		return nil, err
	}

	failed = false
	return &ProbeLease{
		LockID:    l.lockID,
		Workspace: l.workspace, EnvironmentID: l.environment, file: lockFile,
		workspaceID: l.workspaceID, lockPath: lockPath,
	}, nil
}

// Promote revalidates a held ProbeLease, durably issues the next fencing token,
// and transfers the flock to a normal mutation Lease. A ProbeLease can be
// promoted at most once.
func (l *ProbeLease) Promote() (*Lease, error) {
	if l == nil {
		return nil, fmt.Errorf("%w: probe lease is nil", ErrUnsafe)
	}
	l.releaseMu.Lock()
	defer l.releaseMu.Unlock()
	if l.released || l.file == nil || l.workspaceID == nil || l.lockPath == "" {
		return nil, fmt.Errorf("%w: probe lease is no longer held", ErrUnsafe)
	}
	locker := &Locker{workspace: l.Workspace, environment: l.EnvironmentID, lockID: l.LockID, workspaceID: l.workspaceID}
	environmentDir := filepath.Dir(l.lockPath)
	if deriveLockID(l.Workspace, l.EnvironmentID) != l.LockID {
		return nil, fmt.Errorf("%w: probe lease identity changed", ErrUnsafe)
	}
	if err := locker.revalidate(environmentDir, l.lockPath, l.file); err != nil {
		return nil, err
	}
	token, err := issueFencingToken(filepath.Join(environmentDir, fencingDirectory))
	if err != nil {
		return nil, err
	}
	if err := locker.revalidate(environmentDir, l.lockPath, l.file); err != nil {
		return nil, err
	}
	lease := &Lease{
		LockID: l.LockID, Token: token,
		Workspace: l.Workspace, EnvironmentID: l.EnvironmentID, file: l.file,
		workspaceID: l.workspaceID, lockPath: l.lockPath,
	}
	l.file = nil
	l.released = true
	return lease, nil
}

// Release relinquishes an unpromoted probe flock. After a successful Promote,
// ownership belongs to the returned Lease and Release is an idempotent no-op.
func (l *ProbeLease) Release() error {
	if l == nil {
		return nil
	}
	l.releaseMu.Lock()
	defer l.releaseMu.Unlock()
	if l.released {
		return l.releaseErr
	}
	l.released = true
	if l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	switch {
	case unlockErr != nil && closeErr != nil:
		l.releaseErr = errors.Join(fmt.Errorf("unlock environment probe: %w", unlockErr), fmt.Errorf("close probe lock file: %w", closeErr))
	case unlockErr != nil:
		l.releaseErr = fmt.Errorf("unlock environment probe: %w", unlockErr)
	case closeErr != nil:
		l.releaseErr = fmt.Errorf("close probe lock file: %w", closeErr)
	}
	return l.releaseErr
}

func deriveLockID(canonicalWorkspace, environmentID string) string {
	value := sha256.Sum256([]byte("upmctl-environment-lock-v1\x00" + canonicalWorkspace + "\x00" + environmentID))
	return "lock-" + hex.EncodeToString(value[:])
}

// Release relinquishes the kernel lock and closes its file descriptor. It is
// idempotent: all calls return the result of the first release attempt.
func (l *Lease) Release() error {
	if l == nil {
		return nil
	}
	l.releaseMu.Lock()
	defer l.releaseMu.Unlock()
	if l.released {
		return l.releaseErr
	}
	l.released = true
	if l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	switch {
	case unlockErr != nil && closeErr != nil:
		l.releaseErr = errors.Join(fmt.Errorf("unlock environment: %w", unlockErr), fmt.Errorf("close lock file: %w", closeErr))
	case unlockErr != nil:
		l.releaseErr = fmt.Errorf("unlock environment: %w", unlockErr)
	case closeErr != nil:
		l.releaseErr = fmt.Errorf("close lock file: %w", closeErr)
	}
	return l.releaseErr
}

// Close is an io.Closer-compatible alias for Release.
func (l *Lease) Close() error { return l.Release() }

// Validate proves that this process still holds the same lock file for the
// same canonical workspace and that its issued fencing token is intact. Apply
// calls it immediately at external side-effect boundaries.
func (l *Lease) Validate() error {
	if l == nil {
		return fmt.Errorf("%w: lease is nil", ErrUnsafe)
	}
	l.releaseMu.Lock()
	defer l.releaseMu.Unlock()
	if l.released || l.file == nil || l.workspaceID == nil || l.lockPath == "" {
		return fmt.Errorf("%w: lease is no longer held", ErrUnsafe)
	}
	locker := &Locker{workspace: l.Workspace, environment: l.EnvironmentID, lockID: l.LockID, workspaceID: l.workspaceID}
	if deriveLockID(l.Workspace, l.EnvironmentID) != l.LockID {
		return fmt.Errorf("%w: lease identity changed", ErrUnsafe)
	}
	environmentDir := filepath.Dir(l.lockPath)
	if err := locker.revalidate(environmentDir, l.lockPath, l.file); err != nil {
		return err
	}
	tokenPath := filepath.Join(environmentDir, fencingDirectory, fmt.Sprintf("%0*d%s", tokenWidth, l.Token, tokenSuffix))
	contents, err := readSafeToken(tokenPath)
	if err != nil || string(contents) != strconv.FormatUint(l.Token, 10)+"\n" {
		return fmt.Errorf("%w: lease fencing token changed", ErrUnsafe)
	}
	return nil
}

func canonicalWorkspace(workspace string) (string, os.FileInfo, error) {
	if workspace == "" {
		return "", nil, fmt.Errorf("%w: workspace is empty", ErrUnsafe)
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return "", nil, fmt.Errorf("%w: resolve workspace: %v", ErrUnsafe, err)
	}
	absolute = filepath.Clean(absolute)
	entryInfo, err := os.Lstat(absolute)
	if err != nil {
		return "", nil, fmt.Errorf("%w: inspect workspace: %v", ErrUnsafe, err)
	}
	if entryInfo.Mode()&os.ModeSymlink != 0 || !entryInfo.IsDir() {
		return "", nil, fmt.Errorf("%w: workspace is not a real directory", ErrUnsafe)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", nil, fmt.Errorf("%w: resolve canonical workspace: %v", ErrUnsafe, err)
	}
	canonical = filepath.Clean(canonical)
	canonicalInfo, err := os.Lstat(canonical)
	if err != nil || canonicalInfo.Mode()&os.ModeSymlink != 0 || !canonicalInfo.IsDir() || !os.SameFile(entryInfo, canonicalInfo) {
		return "", nil, fmt.Errorf("%w: canonical workspace identity is unstable", ErrUnsafe)
	}
	return canonical, canonicalInfo, nil
}

func (l *Locker) prepareDirectories() (string, error) {
	if err := l.verifyWorkspace(); err != nil {
		return "", err
	}
	current := l.workspace
	for _, name := range []string{".upmctl", "locks", l.environment, fencingDirectory} {
		parent := current
		current = filepath.Join(current, name)
		created, err := ensurePrivateDirectory(current)
		if err != nil {
			return "", err
		}
		if created {
			if err := syncRealDirectory(parent); err != nil {
				return "", fmt.Errorf("sync lock directory parent: %w", err)
			}
		}
	}
	if err := l.verifyWorkspace(); err != nil {
		return "", err
	}
	return filepath.Join(l.workspace, ".upmctl", "locks", l.environment), nil
}

func (l *Locker) verifyWorkspace() error {
	info, err := os.Lstat(l.workspace)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !os.SameFile(l.workspaceID, info) {
		return fmt.Errorf("%w: canonical workspace identity changed", ErrUnsafe)
	}
	canonical, err := filepath.EvalSymlinks(l.workspace)
	if err != nil || filepath.Clean(canonical) != l.workspace {
		return fmt.Errorf("%w: canonical workspace path changed", ErrUnsafe)
	}
	return requireLocalFilesystem(l.workspace)
}

func (l *Locker) revalidate(environmentDir, lockPath string, opened *os.File) error {
	if err := l.verifyWorkspace(); err != nil {
		return err
	}
	for path := filepath.Join(l.workspace, ".upmctl"); path != l.workspace; path = filepath.Dir(path) {
		if err := verifyPrivateDirectory(path); err != nil {
			return err
		}
	}
	for _, path := range []string{
		filepath.Join(l.workspace, ".upmctl", "locks"),
		environmentDir,
		filepath.Join(environmentDir, fencingDirectory),
	} {
		if err := verifyPrivateDirectory(path); err != nil {
			return err
		}
	}
	return verifyOpenedRegularFile(lockPath, opened)
}

func waitForFlock(ctx context.Context, file *os.File, retry time.Duration) error {
	if retry <= 0 {
		retry = defaultRetryInterval
	}
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", ErrBusy, err)
		}
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return fmt.Errorf("acquire environment flock: %w", err)
		}
		timer := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return fmt.Errorf("%w: %w", ErrBusy, ctx.Err())
		case <-timer.C:
		}
	}
}

func ensurePrivateDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	created := false
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, directoryMode); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return false, fmt.Errorf("create private lock directory: %w", err)
			}
		} else {
			created = true
			if err := os.Chmod(path, directoryMode); err != nil {
				return false, fmt.Errorf("set private lock directory permissions: %w", err)
			}
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return false, fmt.Errorf("%w: inspect lock directory: %v", ErrUnsafe, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != directoryMode {
		return false, fmt.Errorf("%w: lock directory is not a real 0700 directory", ErrUnsafe)
	}
	if err := verifyPrivateDirectory(path); err != nil {
		return false, err
	}
	return created, nil
}

func verifyPrivateDirectory(path string) error {
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.IsDir() || before.Mode().Perm() != directoryMode {
		return fmt.Errorf("%w: lock directory is not a stable real 0700 directory", ErrUnsafe)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open lock directory: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	after, afterErr := os.Lstat(path)
	if err != nil || afterErr != nil || !os.SameFile(before, opened) || !os.SameFile(opened, after) || after.Mode().Perm() != directoryMode || !after.IsDir() {
		return fmt.Errorf("%w: lock directory identity changed", ErrUnsafe)
	}
	return nil
}

func openLockFile(path string) (*os.File, error) {
	created := false
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, uint32(fileMode))
	if err == nil {
		created = true
	} else if errors.Is(err, syscall.EEXIST) {
		info, inspectErr := os.Lstat(path)
		if inspectErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != fileMode || linkCount(info) != 1 {
			return nil, fmt.Errorf("%w: existing lock file is not a private unlinked regular file", ErrUnsafe)
		}
		fd, err = syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: open lock file without following links: %v", ErrUnsafe, err)
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("open lock file: invalid descriptor")
	}
	if created {
		if err := syscall.Fchmod(fd, uint32(fileMode)); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("set lock file permissions: %w", err)
		}
	}
	if err := verifyOpenedRegularFile(path, file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func verifyOpenedRegularFile(path string, file *os.File) error {
	entry, err := os.Lstat(path)
	if err != nil || entry.Mode()&os.ModeSymlink != 0 || !entry.Mode().IsRegular() || entry.Mode().Perm() != fileMode || linkCount(entry) != 1 {
		return fmt.Errorf("%w: lock file is not a private unlinked regular file", ErrUnsafe)
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || opened.Mode().Perm() != fileMode || linkCount(opened) != 1 || !os.SameFile(entry, opened) {
		return fmt.Errorf("%w: lock file identity changed while opening", ErrUnsafe)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) {
		return fmt.Errorf("%w: lock file identity changed", ErrUnsafe)
	}
	return nil
}

func issueFencingToken(directory string) (uint64, error) {
	if err := verifyPrivateDirectory(directory); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, fmt.Errorf("read fencing directory: %w", err)
	}
	var maximum uint64
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(directory, name)
		if strings.HasPrefix(name, ".fence-") && strings.HasSuffix(name, ".tmp") {
			if err := verifySafeRegularFile(path); err != nil {
				return 0, err
			}
			continue
		}
		if !tokenNamePattern.MatchString(name) {
			return 0, fmt.Errorf("%w: unexpected fencing directory entry %q", ErrUnsafe, name)
		}
		if err := verifySafeRegularFile(path); err != nil {
			return 0, err
		}
		value, err := strconv.ParseUint(strings.TrimSuffix(name, tokenSuffix), 10, 64)
		if err != nil || value == 0 {
			return 0, fmt.Errorf("%w: invalid fencing token filename %q", ErrUnsafe, name)
		}
		contents, err := readSafeToken(path)
		if err != nil || string(contents) != strconv.FormatUint(value, 10)+"\n" {
			return 0, fmt.Errorf("%w: fencing token %q has invalid contents", ErrUnsafe, name)
		}
		if value > maximum {
			maximum = value
		}
	}
	if maximum == ^uint64(0) {
		return 0, fmt.Errorf("%w: fencing token exhausted", ErrUnsafe)
	}
	next := maximum + 1
	target := filepath.Join(directory, fmt.Sprintf("%0*d%s", tokenWidth, next, tokenSuffix))
	if err := publishToken(directory, target, next); err != nil {
		return 0, err
	}
	return next, nil
}

func publishToken(directory, target string, token uint64) error {
	temporary, err := os.CreateTemp(directory, ".fence-*.tmp")
	if err != nil {
		return fmt.Errorf("create fencing token temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temporary.Close()
		}
		_ = os.Remove(temporaryPath)
	}()
	if err := temporary.Chmod(fileMode); err != nil {
		return fmt.Errorf("set fencing token permissions: %w", err)
	}
	contents := []byte(strconv.FormatUint(token, 10) + "\n")
	if _, err := temporary.Write(contents); err != nil {
		return fmt.Errorf("write fencing token: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync fencing token: %w", err)
	}
	if err := temporary.Close(); err != nil {
		closed = true
		return fmt.Errorf("close fencing token: %w", err)
	}
	closed = true
	if err := verifySafeRegularFile(temporaryPath); err != nil {
		return err
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return fmt.Errorf("%w: fencing token already exists", ErrUnsafe)
		}
		return fmt.Errorf("%w: inspect fencing target: %v", ErrUnsafe, err)
	}
	if err := os.Link(temporaryPath, target); err != nil {
		return fmt.Errorf("%w: publish fencing token without overwrite: %v", ErrUnsafe, err)
	}
	if err := os.Remove(temporaryPath); err != nil {
		return fmt.Errorf("fencing token published but temporary link cleanup failed: %w", err)
	}
	if err := syncRealDirectory(directory); err != nil {
		return fmt.Errorf("sync fencing directory: %w", err)
	}
	if err := verifySafeRegularFile(target); err != nil {
		return err
	}
	readBack, err := readSafeToken(target)
	if err != nil || string(readBack) != string(contents) {
		return fmt.Errorf("%w: fencing token changed after publication", ErrUnsafe)
	}
	return nil
}

func readSafeToken(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() || before.Mode().Perm() != fileMode || linkCount(before) != 1 {
		return nil, fmt.Errorf("%w: fencing token is not a private unlinked regular file", ErrUnsafe)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: open fencing token without following links: %v", ErrUnsafe, err)
	}
	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = syscall.Close(fd)
		return nil, fmt.Errorf("open fencing token: invalid descriptor")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm() != fileMode || linkCount(opened) != 1 || opened.Size() > tokenWidth+1 {
		return nil, fmt.Errorf("%w: fencing token identity changed while opening", ErrUnsafe)
	}
	contents, err := io.ReadAll(io.LimitReader(file, tokenWidth+2))
	if err != nil || len(contents) > tokenWidth+1 {
		return nil, fmt.Errorf("%w: fencing token is oversized or unreadable", ErrUnsafe)
	}
	afterOpened, statErr := file.Stat()
	after, lstatErr := os.Lstat(path)
	if statErr != nil || lstatErr != nil || !os.SameFile(opened, afterOpened) || !os.SameFile(afterOpened, after) || afterOpened.Size() != int64(len(contents)) || after.Mode().Perm() != fileMode || linkCount(after) != 1 {
		return nil, fmt.Errorf("%w: fencing token identity changed while reading", ErrUnsafe)
	}
	return contents, nil
}

func verifySafeRegularFile(path string) error {
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() || before.Mode().Perm() != fileMode || linkCount(before) != 1 {
		return fmt.Errorf("%w: control file is not a private unlinked regular file", ErrUnsafe)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open control file: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	after, afterErr := os.Lstat(path)
	if err != nil || afterErr != nil || !os.SameFile(before, opened) || !os.SameFile(opened, after) || opened.Mode().Perm() != fileMode || linkCount(opened) != 1 {
		return fmt.Errorf("%w: control file identity changed", ErrUnsafe)
	}
	return nil
}

func syncRealDirectory(path string) error {
	before, err := os.Lstat(path)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.IsDir() {
		return fmt.Errorf("%w: sync target is not a real directory", ErrUnsafe)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	opened, err := file.Stat()
	after, afterErr := os.Lstat(path)
	if err != nil || afterErr != nil || !os.SameFile(before, opened) || !os.SameFile(opened, after) {
		return fmt.Errorf("%w: sync directory identity changed", ErrUnsafe)
	}
	if err := file.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	return nil
}

func linkCount(info os.FileInfo) uint64 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return uint64(stat.Nlink)
}
