package testkit

import (
	"sync"
	"time"
)

// FakeClock is a manually controlled, thread-safe clock. Its Now method can be
// passed directly anywhere the existing code accepts func() time.Time.
type FakeClock struct {
	mu    sync.RWMutex
	now   time.Time
	calls int
}

func NewFakeClock(now time.Time) *FakeClock {
	return &FakeClock{now: now}
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.now
}

func (c *FakeClock) Peek() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *FakeClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func (c *FakeClock) Advance(duration time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(duration)
	return c.now
}

func (c *FakeClock) CallCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.calls
}
