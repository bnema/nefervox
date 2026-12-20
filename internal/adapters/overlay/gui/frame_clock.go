package gui

import "time"

// frameClock keeps an armed deadline across wakes that do not consume it.
// New work may pull the deadline earlier; idle disables the timer entirely.
type frameClock struct {
	timer    *time.Timer
	deadline time.Time
}

func (c *frameClock) arm(now time.Time, wait time.Duration) <-chan time.Time {
	if wait <= 0 {
		c.stop()
		return nil
	}
	deadline := now.Add(wait)
	if c.timer == nil {
		c.timer = time.NewTimer(wait)
		c.deadline = deadline
	} else if c.deadline.IsZero() || deadline.Before(c.deadline) {
		c.timer.Reset(wait)
		c.deadline = deadline
	}
	return c.timer.C
}

func (c *frameClock) fired() { c.deadline = time.Time{} }

func (c *frameClock) stop() {
	if c.timer != nil {
		c.timer.Stop()
	}
	c.deadline = time.Time{}
}
