package testkit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestFakeClockSupportsConcurrentObservationAndAdvance(t *testing.T) {
	start := time.Date(2026, 7, 20, 12, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	clock := NewFakeClock(start)
	if got := clock.Now(); !got.Equal(start) {
		t.Fatalf("Now() = %s, want %s", got, start)
	}
	clock.Set(start.Add(time.Minute))
	if got := clock.Advance(30 * time.Second); !got.Equal(start.Add(90 * time.Second)) {
		t.Fatalf("Advance() = %s", got)
	}

	const goroutines = 32
	var group sync.WaitGroup
	group.Add(goroutines * 2)
	for range goroutines {
		go func() {
			defer group.Done()
			_ = clock.Now()
		}()
		go func() {
			defer group.Done()
			clock.Advance(time.Second)
		}()
	}
	group.Wait()
	if clock.CallCount() != goroutines+1 {
		t.Fatalf("CallCount() = %d, want %d", clock.CallCount(), goroutines+1)
	}
	if got := clock.Peek(); !got.Equal(start.Add(90*time.Second + goroutines*time.Second)) {
		t.Fatalf("Peek() = %s", got)
	}
}

func TestFakeWaiterAdvancesClockAndReturnsNthOutcome(t *testing.T) {
	start := time.Date(2026, 7, 20, 4, 0, 0, 0, time.UTC)
	clock := NewFakeClock(start)
	wantError := errors.New("stop polling")
	waiter := NewFakeWaiter(clock,
		ExpectedWait(time.Second, nil),
		ExpectedWait(2*time.Second, wantError),
	)
	if err := waiter.Wait(context.Background(), time.Second); err != nil {
		t.Fatalf("Wait(1) error = %v", err)
	}
	if err := waiter.Wait(context.Background(), 2*time.Second); !errors.Is(err, wantError) {
		t.Fatalf("Wait(2) error = %v, want %v", err, wantError)
	}
	if got := clock.Peek(); !got.Equal(start.Add(3 * time.Second)) {
		t.Fatalf("clock = %s, want %s", got, start.Add(3*time.Second))
	}
	if got := waiter.Calls(); len(got) != 2 || got[0] != time.Second || got[1] != 2*time.Second {
		t.Fatalf("Calls() = %v", got)
	}
	waiter.AssertDone(t)
}

func TestFakeWaiterBlockCancellationAndStrictValidation(t *testing.T) {
	clock := NewFakeClock(time.Unix(0, 0))
	blocker := NewBlocker()
	waiter := NewFakeWaiter(clock, ExpectedWaitAfter(time.Minute, blocker, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- waiter.Wait(ctx, time.Minute) }()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), time.Second)
	defer waitCancel()
	if err := blocker.WaitStarted(waitCtx); err != nil {
		t.Fatalf("WaitStarted() error = %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked Wait() error = %v", err)
	}
	if !clock.Peek().Equal(time.Unix(0, 0)) {
		t.Fatalf("cancelled wait advanced clock to %s", clock.Peek())
	}
	waiter.AssertDone(t)

	mismatch := NewFakeWaiter(nil, ExpectedWait(time.Second, nil))
	if err := mismatch.Wait(context.Background(), 2*time.Second); err == nil {
		t.Fatal("duration mismatch succeeded")
	}
	if err := mismatch.Verify(); err == nil {
		t.Fatal("Verify() did not preserve duration mismatch")
	}

	extra := NewFakeWaiter(nil, ExpectedWait(time.Second, nil))
	if err := extra.Wait(context.Background(), time.Second); err != nil {
		t.Fatalf("expected Wait() error = %v", err)
	}
	if err := extra.Wait(context.Background(), time.Second); err == nil {
		t.Fatal("unexpected wait succeeded")
	}

	permissive := NewFakeWaiter(clock)
	if err := permissive.Wait(context.Background(), -time.Second); err == nil {
		t.Fatal("negative wait succeeded")
	}
}
