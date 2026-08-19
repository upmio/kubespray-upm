package envlock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAcquireIssuesPositiveMonotonicFencingTokens(t *testing.T) {
	workspace := t.TempDir()
	locker, err := New(workspace, "env-lock-test")
	if err != nil {
		t.Fatal(err)
	}
	if locker.CanonicalWorkspace() == "" || locker.EnvironmentID() != "env-lock-test" {
		t.Fatalf("unexpected locker identity: workspace=%q environment=%q", locker.CanonicalWorkspace(), locker.EnvironmentID())
	}

	first, err := locker.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Token != 1 || !regexp.MustCompile(`^lock-[0-9a-f]{64}$`).MatchString(first.LockID) || first.Workspace != locker.CanonicalWorkspace() || first.EnvironmentID != "env-lock-test" {
		t.Fatalf("unexpected first lease: %+v", first)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("idempotent Release() error = %v", err)
	}

	second, err := locker.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	if second.Token != 2 {
		t.Fatalf("second token = %d, want 2", second.Token)
	}
	if second.LockID != first.LockID {
		t.Fatalf("lock ID changed for the same canonical environment: first=%q second=%q", first.LockID, second.LockID)
	}

	environmentDir := filepath.Join(locker.CanonicalWorkspace(), ".upmctl", "locks", "env-lock-test")
	for _, directory := range []string{
		filepath.Join(locker.CanonicalWorkspace(), ".upmctl"),
		filepath.Join(locker.CanonicalWorkspace(), ".upmctl", "locks"),
		environmentDir,
		filepath.Join(environmentDir, fencingDirectory),
	} {
		assertMode(t, directory, directoryMode)
	}
	assertMode(t, filepath.Join(environmentDir, lockFilename), fileMode)
	assertMode(t, filepath.Join(environmentDir, fencingDirectory, "00000000000000000001.token"), fileMode)
	assertMode(t, filepath.Join(environmentDir, fencingDirectory, "00000000000000000002.token"), fileMode)
}

func TestProbeLeaseSerializesWithoutFencingUntilPromotion(t *testing.T) {
	workspace := t.TempDir()
	locker, err := New(workspace, "env-probe-promote")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := locker.AcquireProbe(context.Background())
	if err != nil {
		t.Fatalf("AcquireProbe() error = %v", err)
	}
	defer probe.Release()

	if got := tokenNames(t, workspace, "env-probe-promote"); len(got) != 0 {
		t.Fatalf("AcquireProbe() issued fencing tokens: %v", got)
	}

	waitContext, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := locker.AcquireProbe(waitContext); !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended AcquireProbe() error = %v, want busy deadline", err)
	}

	lease, err := probe.Promote()
	if err != nil {
		t.Fatalf("Promote() error = %v", err)
	}
	defer lease.Release()
	if lease.Token != 1 || lease.LockID != probe.LockID || lease.Workspace != probe.Workspace || lease.EnvironmentID != probe.EnvironmentID {
		t.Fatalf("promoted lease = %#v, probe = %#v", lease, probe)
	}
	if err := lease.Validate(); err != nil {
		t.Fatalf("promoted lease Validate() error = %v", err)
	}
	if got := tokenNames(t, workspace, "env-probe-promote"); len(got) != 1 || got[0] != "00000000000000000001.token" {
		t.Fatalf("Promote() fencing tokens = %v", got)
	}
}

func TestLeaseValidateDetectsReleasedOrReplacedIdentity(t *testing.T) {
	workspace := t.TempDir()
	lease, err := Acquire(context.Background(), workspace, "env-validate")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Validate(); err != nil {
		t.Fatalf("Validate() while held = %v", err)
	}
	tokenPath := filepath.Join(workspace, ".upmctl", "locks", "env-validate", fencingDirectory, "00000000000000000001.token")
	if err := os.Chmod(tokenPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := lease.Validate(); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Validate() after token permission drift = %v, want ErrUnsafe", err)
	}
	if err := os.Chmod(tokenPath, fileMode); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Validate(); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Validate() after release = %v, want ErrUnsafe", err)
	}
}

func TestSameEnvironmentIsMutuallyExclusiveAndTimeoutIssuesNoToken(t *testing.T) {
	workspace := t.TempDir()
	first, err := Acquire(context.Background(), workspace, "env-exclusive")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	_, err = Acquire(ctx, workspace, "env-exclusive")
	if !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contended Acquire() error = %v, want ErrBusy and DeadlineExceeded", err)
	}
	if got := tokenNames(t, first.Workspace, "env-exclusive"); len(got) != 1 {
		t.Fatalf("timed out waiter issued fencing token: %v", got)
	}
}

func TestCanonicalWorkspaceAliasesShareOneLock(t *testing.T) {
	realParent := t.TempDir()
	realWorkspace := filepath.Join(realParent, "workspace")
	if err := os.Mkdir(realWorkspace, 0o755); err != nil {
		t.Fatal(err)
	}
	aliasRoot := t.TempDir()
	aliasParent := filepath.Join(aliasRoot, "parent-alias")
	if err := os.Symlink(realParent, aliasParent); err != nil {
		t.Fatal(err)
	}
	aliasWorkspace := filepath.Join(aliasParent, "workspace")

	firstLocker, err := New(realWorkspace, "env-canonical")
	if err != nil {
		t.Fatal(err)
	}
	aliasLocker, err := New(aliasWorkspace, "env-canonical")
	if err != nil {
		t.Fatal(err)
	}
	if firstLocker.CanonicalWorkspace() != aliasLocker.CanonicalWorkspace() {
		t.Fatalf("canonical identities differ: real=%q alias=%q", firstLocker.CanonicalWorkspace(), aliasLocker.CanonicalWorkspace())
	}
	first, err := firstLocker.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := aliasLocker.Acquire(ctx); !errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("alias workspace did not contend on the canonical lock: %v", err)
	}
}

func TestCanceledWaitReturnsPromptly(t *testing.T) {
	workspace := t.TempDir()
	first, err := Acquire(context.Background(), workspace, "env-cancel")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Acquire(ctx, workspace, "env-cancel")
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBusy) || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Acquire() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Acquire did not observe context cancellation")
	}
}

func TestDifferentEnvironmentsCanRunConcurrently(t *testing.T) {
	workspace := t.TempDir()
	first, err := Acquire(context.Background(), workspace, "env-parallel-a")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	second, err := Acquire(ctx, workspace, "env-parallel-b")
	if err != nil {
		t.Fatalf("different environment was unexpectedly blocked: %v", err)
	}
	defer second.Release()
	if first.Token != 1 || second.Token != 1 {
		t.Fatalf("tokens are not independently scoped: first=%d second=%d", first.Token, second.Token)
	}
	if first.LockID == second.LockID {
		t.Fatalf("different environments share lock ID %q", first.LockID)
	}
}

func TestConcurrentAcquisitionsAreSerializedWithUniqueTokens(t *testing.T) {
	workspace := t.TempDir()
	locker, err := New(workspace, "env-concurrent")
	if err != nil {
		t.Fatal(err)
	}
	const count = 16
	start := make(chan struct{})
	tokens := make([]uint64, count)
	errorsByIndex := make([]error, count)
	var wait sync.WaitGroup
	for index := 0; index < count; index++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lease, err := locker.Acquire(ctx)
			if err != nil {
				errorsByIndex[index] = err
				return
			}
			tokens[index] = lease.Token
			errorsByIndex[index] = lease.Release()
		}(index)
	}
	close(start)
	wait.Wait()
	for _, err := range errorsByIndex {
		if err != nil {
			t.Fatalf("concurrent acquisition error = %v", err)
		}
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i] < tokens[j] })
	for index, token := range tokens {
		if token != uint64(index+1) {
			t.Fatalf("tokens = %v, want contiguous 1..%d", tokens, count)
		}
	}
}

func TestReleaseIsConcurrentAndIdempotent(t *testing.T) {
	lease, err := Acquire(context.Background(), t.TempDir(), "env-release")
	if err != nil {
		t.Fatal(err)
	}
	const count = 32
	errorsByIndex := make([]error, count)
	var wait sync.WaitGroup
	for index := range errorsByIndex {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			errorsByIndex[index] = lease.Release()
		}(index)
	}
	wait.Wait()
	for _, err := range errorsByIndex {
		if err != nil {
			t.Fatalf("Release() error = %v", err)
		}
	}
}

func TestFlockExcludesAnotherProcess(t *testing.T) {
	workspace := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=^TestEnvLockHelperProcess$", "--", workspace, "env-process")
	command.Env = append(os.Environ(), "UPMCTL_ENVLOCK_HELPER=1")
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ACQUIRED" {
		_ = command.Process.Kill()
		t.Fatalf("helper handshake = %q, %v", line, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	_, acquireErr := Acquire(ctx, workspace, "env-process")
	cancel()
	if !errors.Is(acquireErr, ErrBusy) || !errors.Is(acquireErr, context.DeadlineExceeded) {
		_ = command.Process.Kill()
		t.Fatalf("cross-process Acquire() error = %v", acquireErr)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("helper process error = %v", err)
	}

	lease, err := Acquire(context.Background(), workspace, "env-process")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if lease.Token != 2 {
		t.Fatalf("post-process token = %d, want 2", lease.Token)
	}
}

func TestEnvLockHelperProcess(t *testing.T) {
	if os.Getenv("UPMCTL_ENVLOCK_HELPER") != "1" {
		return
	}
	separator := -1
	for index, argument := range os.Args {
		if argument == "--" {
			separator = index
			break
		}
	}
	if separator < 0 || len(os.Args) != separator+3 {
		os.Exit(91)
	}
	lease, err := Acquire(context.Background(), os.Args[separator+1], os.Args[separator+2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(92)
	}
	fmt.Println("ACQUIRED")
	_, _ = bufio.NewReader(os.Stdin).ReadByte()
	if err := lease.Release(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(93)
	}
	os.Exit(0)
}

func TestInvalidWorkspaceEnvironmentAndContextAreRejected(t *testing.T) {
	workspace := t.TempDir()
	invalidIDs := []string{"", "env-A", "env-a/../b", "env-a_", "other-a", "env-" + strings.Repeat("a", 64)}
	for _, environmentID := range invalidIDs {
		if _, err := New(workspace, environmentID); !errors.Is(err, ErrUnsafe) {
			t.Fatalf("New(%q) error = %v, want ErrUnsafe", environmentID, err)
		}
	}
	if _, err := New("", "env-test"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("empty workspace error = %v, want ErrUnsafe", err)
	}
	file := filepath.Join(t.TempDir(), "workspace-file")
	if err := os.WriteFile(file, []byte("x"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, err := New(file, "env-test"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("file workspace error = %v, want ErrUnsafe", err)
	}
	locker, err := New(workspace, "env-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := locker.Acquire(nil); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("nil context error = %v, want ErrUnsafe", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := locker.Acquire(canceled); !errors.Is(err, ErrBusy) || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled context error = %v", err)
	}
}

func TestSymlinksNonRegularEntriesAndUnsafeModesAreRejected(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, workspace, environmentDir string)
	}{
		{
			name: "upmctl symlink",
			mutate: func(t *testing.T, workspace, _ string) {
				mustRemoveAll(t, filepath.Join(workspace, ".upmctl"))
				if err := os.Symlink(t.TempDir(), filepath.Join(workspace, ".upmctl")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "locks unsafe mode",
			mutate: func(t *testing.T, workspace, _ string) {
				if err := os.Chmod(filepath.Join(workspace, ".upmctl", "locks"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "environment directory is file",
			mutate: func(t *testing.T, _, environmentDir string) {
				mustRemoveAll(t, environmentDir)
				if err := os.WriteFile(environmentDir, []byte("x"), fileMode); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "fencing directory symlink",
			mutate: func(t *testing.T, _, environmentDir string) {
				mustRemoveAll(t, filepath.Join(environmentDir, fencingDirectory))
				if err := os.Symlink(t.TempDir(), filepath.Join(environmentDir, fencingDirectory)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "lock symlink",
			mutate: func(t *testing.T, _, environmentDir string) {
				if err := os.Remove(filepath.Join(environmentDir, lockFilename)); err != nil {
					t.Fatal(err)
				}
				outside := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(outside, nil, fileMode); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(environmentDir, lockFilename)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "lock is directory",
			mutate: func(t *testing.T, _, environmentDir string) {
				if err := os.Remove(filepath.Join(environmentDir, lockFilename)); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(environmentDir, lockFilename), directoryMode); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "lock unsafe mode",
			mutate: func(t *testing.T, _, environmentDir string) {
				if err := os.Chmod(filepath.Join(environmentDir, lockFilename), 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "lock has second hard link",
			mutate: func(t *testing.T, _, environmentDir string) {
				if err := os.Link(filepath.Join(environmentDir, lockFilename), filepath.Join(t.TempDir(), "second-link")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "token unsafe mode",
			mutate: func(t *testing.T, _, environmentDir string) {
				path := filepath.Join(environmentDir, fencingDirectory, "00000000000000000001.token")
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "unexpected fencing entry",
			mutate: func(t *testing.T, _, environmentDir string) {
				path := filepath.Join(environmentDir, fencingDirectory, "unexpected")
				if err := os.WriteFile(path, []byte("x"), fileMode); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workspace := t.TempDir()
			lease, err := Acquire(context.Background(), workspace, "env-negative")
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			environmentDir := filepath.Join(lease.Workspace, ".upmctl", "locks", "env-negative")
			test.mutate(t, lease.Workspace, environmentDir)
			if _, err := Acquire(context.Background(), lease.Workspace, "env-negative"); !errors.Is(err, ErrUnsafe) {
				t.Fatalf("Acquire() error = %v, want ErrUnsafe", err)
			}
		})
	}
}

func TestWorkspaceSymlinkIsRejectedWithoutWritingTarget(t *testing.T) {
	target := t.TempDir()
	parent := t.TempDir()
	workspace := filepath.Join(parent, "workspace")
	if err := os.Symlink(target, workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(context.Background(), workspace, "env-symlink"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Acquire() error = %v, want ErrUnsafe", err)
	}
	if _, err := os.Lstat(filepath.Join(target, ".upmctl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink target was modified: %v", err)
	}
}

func TestTamperedFencingTokenContentsAreRejectedWithoutNewToken(t *testing.T) {
	workspace := t.TempDir()
	lease, err := Acquire(context.Background(), workspace, "env-token-tamper")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(lease.Workspace, ".upmctl", "locks", "env-token-tamper", fencingDirectory, "00000000000000000001.token")
	if err := os.WriteFile(tokenPath, []byte("2\n"), fileMode); err != nil {
		t.Fatal(err)
	}
	if _, err := Acquire(context.Background(), lease.Workspace, "env-token-tamper"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("Acquire() error = %v, want ErrUnsafe", err)
	}
	if got := tokenNames(t, lease.Workspace, "env-token-tamper"); len(got) != 1 {
		t.Fatalf("tampered state produced another token: %v", got)
	}
}

func tokenNames(t *testing.T, workspace, environmentID string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workspace, ".upmctl", "locks", environmentID, fencingDirectory))
	if err != nil {
		t.Fatal(err)
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		if tokenNamePattern.MatchString(entry.Name()) {
			result = append(result, entry.Name())
		}
	}
	sort.Strings(result)
	return result
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode = %04o, want %04o", path, info.Mode().Perm(), want)
	}
}

func mustRemoveAll(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
