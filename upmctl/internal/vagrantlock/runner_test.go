package vagrantlock

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

// This test models the observed vagrant-libvirt failure mode: two separate
// upmctl processes enter Vagrant in the same workspace at the same time.  The
// helper prints LOCKED only after NewSerializingRunner has admitted its Vagrant
// command, so the parent can prove that the second process waits for the first
// one instead of racing it.
func TestRunnerSerializesVagrantCommandsAcrossProcesses(t *testing.T) {
	workspace := t.TempDir()
	first := newLockHelper(t, workspace)
	firstIn, err := first.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	firstOut, err := first.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	first.Stderr = os.Stderr
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	firstReader := bufio.NewReader(firstOut)
	if line, err := firstReader.ReadString('\n'); err != nil || strings.TrimSpace(line) != "LOCKED" {
		_ = first.Process.Kill()
		t.Fatalf("first helper did not acquire Vagrant access lock: line=%q err=%v", line, err)
	}

	second := newLockHelper(t, workspace)
	secondIn, err := second.StdinPipe()
	if err != nil {
		_ = first.Process.Kill()
		t.Fatal(err)
	}
	secondOut, err := second.StdoutPipe()
	if err != nil {
		_ = first.Process.Kill()
		t.Fatal(err)
	}
	second.Stderr = os.Stderr
	if err := second.Start(); err != nil {
		_ = first.Process.Kill()
		t.Fatal(err)
	}
	secondReader := bufio.NewReader(secondOut)

	// If the second helper can call its delegate before the first helper is
	// released, it would reproduce the race that made vagrant status return a
	// partial/non-zero result on the real libvirt workspace.
	secondLine := make(chan string, 1)
	secondReadErr := make(chan error, 1)
	go func() {
		line, readErr := secondReader.ReadString('\n')
		if readErr == nil {
			secondLine <- line
			return
		}
		secondReadErr <- readErr
	}()
	select {
	case line := <-secondLine:
		_ = firstIn.Close()
		_ = secondIn.Close()
		_ = first.Wait()
		_ = second.Wait()
		t.Fatalf("second Vagrant command entered before first release: %q", line)
	case err := <-secondReadErr:
		_ = firstIn.Close()
		_ = secondIn.Close()
		_ = first.Wait()
		_ = second.Wait()
		t.Fatalf("second helper exited before acquiring access lock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}

	if err := firstIn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-secondLine:
		if strings.TrimSpace(line) != "LOCKED" {
			_ = secondIn.Close()
			_ = second.Wait()
			t.Fatalf("second helper acquired unexpected output: %q", line)
		}
	case err := <-secondReadErr:
		_ = secondIn.Close()
		_ = second.Wait()
		t.Fatalf("second helper did not acquire after release: %v", err)
	case <-time.After(2 * time.Second):
		_ = secondIn.Close()
		_ = second.Process.Kill()
		_ = second.Wait()
		t.Fatal("second helper did not acquire after first release")
	}
	if err := secondIn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerPassesNonVagrantCommandsThrough(t *testing.T) {
	called := false
	wrapped := NewSerializingRunner(runnerFunc(func(_ context.Context, command runner.Command) (runner.Result, error) {
		called = true
		if command.Executable != "/usr/bin/kubectl" {
			t.Fatalf("unexpected executable %q", command.Executable)
		}
		return runner.Result{Started: true, ExitCode: 0}, nil
	}))
	result, err := wrapped.Run(context.Background(), runner.Command{Executable: "/usr/bin/kubectl", Args: []string{"get", "nodes"}})
	if err != nil || !called || !result.Started || result.ExitCode != 0 {
		t.Fatalf("non-Vagrant result=%#v called=%t err=%v", result, called, err)
	}
}

func TestVagrantLockHelperProcess(t *testing.T) {
	if os.Getenv("UPMCTL_VAGRANT_LOCK_HELPER") != "1" {
		return
	}
	separator := -1
	for index, argument := range os.Args {
		if argument == "--" {
			separator = index
			break
		}
	}
	if separator < 0 || len(os.Args) != separator+2 {
		os.Exit(91)
	}
	workspace := os.Args[separator+1]
	wrapped := NewSerializingRunner(runnerFunc(func(context.Context, runner.Command) (runner.Result, error) {
		fmt.Println("LOCKED")
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return runner.Result{Started: true, ExitCode: 0}, nil
	}))
	_, err := wrapped.Run(context.Background(), runner.Command{Executable: "/usr/bin/vagrant", Args: []string{"status", "--machine-readable"}, Dir: workspace})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(92)
	}
	os.Exit(0)
}

func newLockHelper(t *testing.T, workspace string) *exec.Cmd {
	t.Helper()
	command := exec.Command(os.Args[0], "-test.run=^TestVagrantLockHelperProcess$", "--", workspace)
	command.Env = append(os.Environ(), "UPMCTL_VAGRANT_LOCK_HELPER=1")
	return command
}

type runnerFunc func(context.Context, runner.Command) (runner.Result, error)

func (f runnerFunc) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	return f(ctx, command)
}
