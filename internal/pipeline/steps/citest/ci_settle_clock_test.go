package citest

import (
	"context"
	"time"
)

// settleClock is the fake clock for a CI step that ends at a green. Such a step
// must read the checks once more, at least ciGreenSettleWindow after the first
// green read, before it ends, and the fake poll wait passes no time on its own:
// wait advances the clock by the interval the step asked to sleep, so the next
// read lands after the window exactly as a real wait would.
type settleClock struct {
	current time.Time
	waits   int
}

func newSettleClock() *settleClock {
	return &settleClock{current: time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *settleClock) now() time.Time { return c.current }

func (c *settleClock) wait(_ context.Context, interval time.Duration) error {
	c.waits++
	c.current = c.current.Add(interval)
	return nil
}
