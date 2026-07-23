package testkit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// WaitExpectation describes one expected wait. A nil duration accepts any
// non-negative duration; ExpectedWait provides an exact-duration expectation.
type WaitExpectation struct {
	Duration *time.Duration
	Err      error
	Blocker  *Blocker
}

func ExpectedWait(duration time.Duration, err error) WaitExpectation {
	return WaitExpectation{Duration: &duration, Err: err}
}

func ExpectedWaitAfter(duration time.Duration, blocker *Blocker, err error) WaitExpectation {
	return WaitExpectation{Duration: &duration, Err: err, Blocker: blocker}
}

// FakeWaiter replaces wall-clock sleeping with deterministic fake-clock
// advancement. With expectations it is strict and ordered; with none it accepts
// any waits. Wait has the conventional signature expected by polling loops.
type FakeWaiter struct {
	mu           sync.Mutex
	clock        *FakeClock
	expectations []WaitExpectation
	next         int
	calls        []time.Duration
	failures     []error
}

func NewFakeWaiter(clock *FakeClock, expectations ...WaitExpectation) *FakeWaiter {
	return &FakeWaiter{clock: clock, expectations: append([]WaitExpectation(nil), expectations...)}
}

func (w *FakeWaiter) Wait(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	w.mu.Lock()
	w.calls = append(w.calls, duration)
	call := len(w.calls)
	var expectation WaitExpectation
	strict := len(w.expectations) != 0
	if strict {
		if w.next >= len(w.expectations) {
			err := fmt.Errorf("testkit: unexpected wait call %d with duration %s", call, duration)
			w.failures = append(w.failures, err)
			w.mu.Unlock()
			return err
		}
		expectation = w.expectations[w.next]
		w.next++
		if expectation.Duration != nil && *expectation.Duration != duration {
			err := fmt.Errorf("testkit: wait call %d duration mismatch: want %s, got %s", call, *expectation.Duration, duration)
			w.failures = append(w.failures, err)
			w.mu.Unlock()
			return err
		}
	}
	w.mu.Unlock()

	if duration < 0 {
		err := errors.New("testkit: wait duration must not be negative")
		w.mu.Lock()
		w.failures = append(w.failures, err)
		w.mu.Unlock()
		return err
	}
	if err := expectation.Blocker.wait(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.clock != nil {
		w.clock.Advance(duration)
	}
	return expectation.Err
}

func (w *FakeWaiter) Calls() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.calls...)
}

func (w *FakeWaiter) CallCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

func (w *FakeWaiter) Verify() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	problems := append([]error(nil), w.failures...)
	if remaining := len(w.expectations) - w.next; remaining > 0 {
		problems = append(problems, fmt.Errorf("testkit: %d expected wait call(s) were not made", remaining))
	}
	return errors.Join(problems...)
}

func (w *FakeWaiter) AssertDone(t testing.TB) {
	t.Helper()
	if err := w.Verify(); err != nil {
		t.Errorf("fake waiter verification failed: %v", err)
	}
}
