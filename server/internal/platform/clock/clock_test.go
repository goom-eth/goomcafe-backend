package clock

import (
	"testing"
	"time"
)

func TestSystemClockIsUTC(t *testing.T) {
	now := System().Now()
	if now.Location() != time.UTC || time.Since(now) > time.Minute {
		t.Errorf("System().Now() = %v, want now, in UTC", now)
	}
}

func TestFakeClockMovesOnlyWhenTold(t *testing.T) {
	addis := time.FixedZone("EAT", 3*60*60)
	c := NewFake(time.Date(2026, 3, 1, 12, 0, 0, 0, addis))
	want := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	if got := c.Now(); !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("Now = %v, want %v in UTC", got, want)
	}
	c.Advance(90 * time.Minute)
	if got := c.Now(); !got.Equal(want.Add(90 * time.Minute)) {
		t.Errorf("after Advance: %v", got)
	}
	c.Set(want)
	if got := c.Now(); !got.Equal(want) {
		t.Errorf("after Set: %v", got)
	}
}
