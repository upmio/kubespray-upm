package testkit

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/upmio/kubespray-upm/upmctl/internal/runner"
)

// RunnerResponse is the result of one expected invocation. Multiple responses
// on a CommandExpectation are consumed in order, which makes nth-call behavior
// explicit without matching commands by a lossy string key.
type RunnerResponse struct {
	Result  runner.Result
	Err     error
	Blocker *Blocker
}

func Respond(result runner.Result, err error) RunnerResponse {
	return RunnerResponse{Result: result, Err: err}
}

func RespondAfter(blocker *Blocker, result runner.Result, err error) RunnerResponse {
	return RunnerResponse{Result: result, Err: err, Blocker: blocker}
}

// CommandExpectation requires an exact runner.Command match. Nil and empty
// slices are deliberately different because the mutation runner's environment
// contract depends on that distinction.
type CommandExpectation struct {
	Command   runner.Command
	Responses []RunnerResponse
}

func Expect(command runner.Command, responses ...RunnerResponse) CommandExpectation {
	return CommandExpectation{Command: cloneCommand(command), Responses: append([]RunnerResponse(nil), responses...)}
}

type commandMismatchError struct {
	call int
	want runner.Command
	got  runner.Command
}

func (e *commandMismatchError) Error() string {
	return fmt.Sprintf("testkit: command call %d mismatch: want %#v, got %#v", e.call, e.want, e.got)
}

// ScriptedRunner is a thread-safe runner.Runner with ordered, exact
// expectations. Use Verify or AssertDone after the subject under test exits so
// unexpected calls and unconsumed responses cannot be missed.
type ScriptedRunner struct {
	mu           sync.Mutex
	expectations []CommandExpectation
	expectation  int
	response     int
	calls        []runner.Command
	failures     []error
	changed      chan struct{}
}

var _ runner.Runner = (*ScriptedRunner)(nil)

func NewScriptedRunner(expectations ...CommandExpectation) *ScriptedRunner {
	r := &ScriptedRunner{changed: make(chan struct{})}
	r.Add(expectations...)
	return r
}

// Add appends expectations. It is safe to call concurrently, although tests
// are clearest when the complete script is installed before execution starts.
func (r *ScriptedRunner) Add(expectations ...CommandExpectation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, expectation := range expectations {
		copyExpectation := CommandExpectation{
			Command:   cloneCommand(expectation.Command),
			Responses: append([]RunnerResponse(nil), expectation.Responses...),
		}
		if len(copyExpectation.Responses) == 0 {
			copyExpectation.Responses = []RunnerResponse{{}}
		}
		r.expectations = append(r.expectations, copyExpectation)
	}
}

func (r *ScriptedRunner) Run(ctx context.Context, command runner.Command) (runner.Result, error) {
	got := cloneCommand(command)

	r.mu.Lock()
	r.calls = append(r.calls, got)
	call := len(r.calls)
	r.signalChangedLocked()

	if r.expectation >= len(r.expectations) {
		err := fmt.Errorf("testkit: unexpected command call %d: %#v", call, got)
		r.failures = append(r.failures, err)
		r.mu.Unlock()
		return runner.Result{}, err
	}

	expectation := r.expectations[r.expectation]
	response := expectation.Responses[r.response]
	r.response++
	if r.response == len(expectation.Responses) {
		r.expectation++
		r.response = 0
	}

	if !reflect.DeepEqual(expectation.Command, got) {
		err := &commandMismatchError{call: call, want: cloneCommand(expectation.Command), got: got}
		r.failures = append(r.failures, err)
		r.mu.Unlock()
		return runner.Result{}, err
	}
	r.mu.Unlock()

	if err := response.Blocker.wait(ctx); err != nil {
		cancelled := response.Result
		cancelled.ExitCode = -1
		return cancelled, err
	}
	if err := ctx.Err(); err != nil {
		cancelled := response.Result
		cancelled.ExitCode = -1
		return cancelled, err
	}
	return response.Result, response.Err
}

func (r *ScriptedRunner) CallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *ScriptedRunner) Calls() []runner.Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := make([]runner.Command, len(r.calls))
	for i := range r.calls {
		calls[i] = cloneCommand(r.calls[i])
	}
	return calls
}

// WaitForCallCount is useful for coordinating tests without polling or sleeps.
func (r *ScriptedRunner) WaitForCallCount(ctx context.Context, count int) error {
	if count < 0 {
		return errors.New("testkit: call count must not be negative")
	}
	for {
		r.mu.Lock()
		if len(r.calls) >= count {
			r.mu.Unlock()
			return nil
		}
		changed := r.changed
		r.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (r *ScriptedRunner) RemainingCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.remainingCallsLocked()
}

func (r *ScriptedRunner) Verify() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	problems := append([]error(nil), r.failures...)
	if remaining := r.remainingCallsLocked(); remaining != 0 {
		problems = append(problems, fmt.Errorf("testkit: %d scripted command call(s) were not made", remaining))
	}
	return errors.Join(problems...)
}

func (r *ScriptedRunner) AssertDone(t testing.TB) {
	t.Helper()
	if err := r.Verify(); err != nil {
		t.Errorf("scripted runner verification failed: %v", err)
	}
}

func (r *ScriptedRunner) remainingCallsLocked() int {
	if r.expectation >= len(r.expectations) {
		return 0
	}
	remaining := len(r.expectations[r.expectation].Responses) - r.response
	for i := r.expectation + 1; i < len(r.expectations); i++ {
		remaining += len(r.expectations[i].Responses)
	}
	return remaining
}

func (r *ScriptedRunner) signalChangedLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func cloneCommand(command runner.Command) runner.Command {
	command.Args = cloneStrings(command.Args)
	command.Env = cloneStrings(command.Env)
	return command
}

func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	cloned := make([]string, len(values))
	copy(cloned, values)
	return cloned
}
