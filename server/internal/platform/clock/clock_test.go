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

// 20:00 in Addis Ababa on 10 Dec is 17:00 UTC: the day began at 21:00 UTC
// on 9 Dec. Half past midnight there, on 11 Dec, is still 10 Dec in UTC.
func TestTheCafesDay(t *testing.T) {
	utc := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	for _, tc := range []struct {
		at       time.Time
		back     int
		from, to time.Time
	}{
		{utc(10, 17, 0), 0, utc(9, 21, 0), utc(10, 21, 0)},
		{utc(10, 17, 0), 1, utc(8, 21, 0), utc(9, 21, 0)},
		{utc(10, 21, 30), 0, utc(10, 21, 0), utc(11, 21, 0)},
		{utc(10, 20, 59), 0, utc(9, 21, 0), utc(10, 21, 0)},
	} {
		from, to := Day(tc.at, tc.back)
		if !from.Equal(tc.from) || !to.Equal(tc.to) || from.Location() != time.UTC {
			t.Errorf("Day(%v, %d) = %v, %v; want %v, %v", tc.at, tc.back, from, to, tc.from, tc.to)
		}
	}
}
