package testkit

import (
	"context"
	"sync"
)

// Blocker is a reusable, one-shot synchronization point for deterministic
// concurrency tests. Calls blocked on it announce that they have started and
// remain blocked until Release is called or their context is cancelled.
type Blocker struct {
	started     chan struct{}
	release     chan struct{}
	startedOnce sync.Once
	releaseOnce sync.Once
}

func NewBlocker() *Blocker {
	return &Blocker{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

// Started is closed when the first caller reaches the blocker.
func (b *Blocker) Started() <-chan struct{} {
	if b == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return b.started
}

// WaitStarted waits until a caller reaches the blocker.
func (b *Blocker) WaitStarted(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.Started():
		return nil
	}
}

// Release unblocks all current and future callers. It is safe to call more
// than once and from multiple goroutines.
func (b *Blocker) Release() {
	if b == nil {
		return
	}
	b.releaseOnce.Do(func() { close(b.release) })
}

func (b *Blocker) wait(ctx context.Context) error {
	if b == nil {
		return nil
	}
	b.startedOnce.Do(func() { close(b.started) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}
