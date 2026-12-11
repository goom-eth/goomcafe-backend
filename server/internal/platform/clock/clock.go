// Package clock is the server's clock. Code that needs the time asks a Clock
// instead of calling time.Now, so that a test can set the time: the life of a
// token today; of a join code, the 2-minute rest and the 30 days later.
package clock

import (
	"sync"
	"time"
)

// Clock tells the time, in UTC.
type Clock interface {
	Now() time.Time
}

type system struct{}

func (system) Now() time.Time { return time.Now().UTC() }

// System is the real clock.
func System() Clock { return system{} }

// Fake is a clock that a test sets. It only moves when told to.
type Fake struct {
	mu  sync.Mutex
	now time.Time
}

// NewFake returns a clock that stands at t.
func NewFake(t time.Time) *Fake { return &Fake{now: t.UTC()} }

// Now returns the time the clock stands at.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// Set moves the clock to t.
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	f.now = t.UTC()
	f.mu.Unlock()
}

// Advance moves the clock forward by d.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

// CafeZone is the cafe's time: Africa/Addis_Ababa, three hours ahead of UTC
// all year, with no summer time.
var CafeZone = time.FixedZone("EAT", 3*60*60)

// Day is the cafe's day that holds t, or one so many days back: from its
// midnight to the next, in UTC.
func Day(t time.Time, back int) (from, to time.Time) {
	local := t.In(CafeZone)
	start := time.Date(local.Year(), local.Month(), local.Day()-back, 0, 0, 0, 0, CafeZone)
	return start.UTC(), start.AddDate(0, 0, 1).UTC()
}
