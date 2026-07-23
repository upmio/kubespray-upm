package testkit

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

func TestScriptedRunnerConsumesNthResponsesInOrder(t *testing.T) {
	command := runner.Command{
		Executable: "/usr/bin/vagrant",
		Args:       []string{"up", "k8s-3", "--provider=libvirt", "--no-provision"},
		Dir:        "/workspace",
		Env:        []string{"HOME=/root", "PATH=/usr/bin"},
	}
	wantError := errors.New("third response")
	script := NewScriptedRunner(Expect(command,
		Respond(runner.Result{Stdout: "one", ExitCode: 0}, nil),
		Respond(runner.Result{Stdout: "two", ExitCode: 0}, nil),
		Respond(runner.Result{Stderr: "three", ExitCode: 9}, wantError),
	))

	for index, want := range []runner.Result{
		{Stdout: "one", ExitCode: 0},
		{Stdout: "two", ExitCode: 0},
		{Stderr: "three", ExitCode: 9},
	} {
		got, err := script.Run(context.Background(), command)
		if got != want {
			t.Fatalf("Run() response %d = %#v, want %#v", index+1, got, want)
		}
		if index < 2 && err != nil {
			t.Fatalf("Run() response %d error = %v", index+1, err)
		}
		if index == 2 && !errors.Is(err, wantError) {
			t.Fatalf("Run() response 3 error = %v, want %v", err, wantError)
		}
	}
	if script.CallCount() != 3 || script.RemainingCalls() != 0 {
		t.Fatalf("counts = calls %d remaining %d", script.CallCount(), script.RemainingCalls())
	}
	if err := script.Verify(); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestScriptedRunnerRequiresExactCommandAndCopiesSlices(t *testing.T) {
	want := runner.Command{Executable: "vagrant", Args: []string{"status"}, Env: nil}
	script := NewScriptedRunner(Expect(want, Respond(runner.Result{}, nil)))

	// Mutation after construction cannot change the installed expectation.
	want.Args[0] = "up"
	_, err := script.Run(context.Background(), runner.Command{Executable: "vagrant", Args: []string{"status"}, Env: []string{}})
	if err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("Run() error = %v, want exact nil-vs-empty mismatch", err)
	}

	calls := script.Calls()
	calls[0].Args[0] = "mutated"
	if got := script.Calls()[0].Args[0]; got != "status" {
		t.Fatalf("Calls() exposed internal slice, got %q", got)
	}
	if err := script.Verify(); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("Verify() error = %v, want recorded mismatch", err)
	}
}

func TestScriptedRunnerBlockReleaseAndCancellation(t *testing.T) {
	command := runner.Command{Executable: "/usr/bin/vagrant", Args: []string{"up", "k8s-3"}}
	blocker := NewBlocker()
	script := NewScriptedRunner(Expect(command,
		RespondAfter(blocker, runner.Result{Stdout: "released"}, nil),
	))
	resultChannel := make(chan runner.Result, 1)
	errorChannel := make(chan error, 1)
	go func() {
		result, err := script.Run(context.Background(), command)
		resultChannel <- result
		errorChannel <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := blocker.WaitStarted(ctx); err != nil {
		t.Fatalf("WaitStarted() error = %v", err)
	}
	select {
	case <-resultChannel:
		t.Fatal("Run() returned before release")
	default:
	}
	blocker.Release()
	blocker.Release()
	if got := <-resultChannel; got.Stdout != "released" {
		t.Fatalf("Run() result = %#v", got)
	}
	if err := <-errorChannel; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	script.AssertDone(t)

	cancelBlocker := NewBlocker()
	cancelScript := NewScriptedRunner(Expect(command,
		RespondAfter(cancelBlocker, runner.Result{Stdout: "must not escape", ExitCode: 0}, nil),
	))
	runCtx, runCancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var cancelled runner.Result
	var cancelledErr error
	go func() {
		cancelled, cancelledErr = cancelScript.Run(runCtx, command)
		close(done)
	}()
	if err := cancelBlocker.WaitStarted(ctx); err != nil {
		t.Fatalf("WaitStarted(cancel) error = %v", err)
	}
	runCancel()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("cancelled Run() did not return")
	}
	if !errors.Is(cancelledErr, context.Canceled) || cancelled.ExitCode != -1 {
		t.Fatalf("cancelled Run() = %#v, %v", cancelled, cancelledErr)
	}
	cancelScript.AssertDone(t)
}

func TestScriptedRunnerUnexpectedMissingAndWaitForCalls(t *testing.T) {
	script := NewScriptedRunner(Expect(runner.Command{Executable: "first"}))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	go func() {
		_, _ = script.Run(context.Background(), runner.Command{Executable: "wrong"})
	}()
	if err := script.WaitForCallCount(ctx, 1); err != nil {
		t.Fatalf("WaitForCallCount() error = %v", err)
	}
	if err := script.Verify(); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("Verify() after mismatch = %v", err)
	}

	if _, err := script.Run(context.Background(), runner.Command{Executable: "extra"}); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("extra Run() error = %v", err)
	}
	if err := script.WaitForCallCount(context.Background(), -1); err == nil {
		t.Fatal("WaitForCallCount(-1) succeeded")
	}

	missing := NewScriptedRunner(Expect(runner.Command{Executable: "never"}))
	if err := missing.Verify(); err == nil || !strings.Contains(err.Error(), "not made") {
		t.Fatalf("missing Verify() error = %v", err)
	}
}

func TestScriptedRunnerIsRaceSafe(t *testing.T) {
	const goroutines = 64
	command := runner.Command{Executable: "probe", Args: []string{"same"}}
	responses := make([]RunnerResponse, goroutines)
	for index := range responses {
		responses[index] = Respond(runner.Result{ExitCode: 0}, nil)
	}
	script := NewScriptedRunner(Expect(command, responses...))

	var group sync.WaitGroup
	group.Add(goroutines)
	for range goroutines {
		go func() {
			defer group.Done()
			if _, err := script.Run(context.Background(), command); err != nil {
				t.Errorf("Run() error = %v", err)
			}
			_ = script.CallCount()
			_ = script.Calls()
		}()
	}
	group.Wait()
	if script.CallCount() != goroutines {
		t.Fatalf("CallCount() = %d, want %d", script.CallCount(), goroutines)
	}
	script.AssertDone(t)
}
