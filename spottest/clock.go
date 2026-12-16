// Package spottest holds a fake Sonos household and a fake Spotify Web API
// for tests and demos. Nothing here talks to a real speaker or to Spotify:
// every room, artist, album and track is invented.
package spottest

import (
	"sync"
	"time"
)

// Clock is the time both fakes run on. A test moves it forward by hand; a
// demo lets it follow the wall clock.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	manual bool
}

// NewClock returns a clock that stands still at start until Advance.
func NewClock(start time.Time) *Clock { return &Clock{now: start, manual: true} }

// WallClock returns a clock that follows real time.
func WallClock() *Clock { return &Clock{} }

// Now is the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.manual {
		return time.Now()
	}
	return c.now
}

// Advance moves a standing clock forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
