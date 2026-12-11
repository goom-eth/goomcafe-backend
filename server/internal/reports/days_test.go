package reports

import (
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestADayEndsAtTheClosingTime(t *testing.T) {
	june4 := dateOf(2026, time.June, 4)
	for _, c := range []struct {
		closing int16
		want    string
	}{
		{0, "2026-06-04T21:00:00Z"},       // midnight: 00:00 on the 5th, Addis time
		{23 * 60, "2026-06-04T20:00:00Z"}, // 23:00 on the 4th
		{12 * 60, "2026-06-04T09:00:00Z"}, // noon, the earliest on its own date
		{2 * 60, "2026-06-04T23:00:00Z"},  // 02:00 on the 5th: before noon, the next morning
		{11*60 + 59, "2026-06-05T08:59:00Z"},
	} {
		if got := endOf(june4, c.closing); !got.Equal(utc(c.want)) {
			t.Errorf("closing %d: %s, want %s", c.closing, got, c.want)
		}
	}
}

func TestTheDayThatHoldsAMoment(t *testing.T) {
	for _, c := range []struct {
		at      string
		closing int16
		want    string
	}{
		{"2026-06-04T20:59:59Z", 0, "2026-06-04"},
		{"2026-06-04T21:00:00Z", 0, "2026-06-05"}, // a day ends before its closing time
		{"2026-06-04T22:30:00Z", 2 * 60, "2026-06-04"},
		{"2026-06-04T23:00:00Z", 2 * 60, "2026-06-05"},
		{"2026-06-04T20:30:00Z", 23 * 60, "2026-06-05"}, // 23:30 Addis time, after closing
		{"2026-06-04T03:00:00Z", 23 * 60, "2026-06-04"},
	} {
		d := dayAt(utc(c.at), c.closing)
		if got := d.Date.Format(time.DateOnly); got != c.want {
			t.Errorf("%s at %d: %s, want %s", c.at, c.closing, got, c.want)
		}
		if at := utc(c.at); at.Before(d.Start) || !at.Before(d.End) {
			t.Errorf("%s at %d: not in %s to %s", c.at, c.closing, d.Start, d.End)
		}
		if !d.End.Equal(endOf(d.Date, c.closing)) || !d.Start.Equal(endOf(d.Date.AddDate(0, 0, -1), c.closing)) {
			t.Errorf("%s at %d: %+v", c.at, c.closing, d)
		}
	}
}

// A new closing time counts from the day after the last that ended: that
// day begins where the last ended, and ends at the new time.
func TestANewClosingTime(t *testing.T) {
	ended := dayAt(utc("2026-06-04T12:00:00Z"), 23*60)
	for _, c := range []struct {
		closing int16
		end     string
	}{
		{2 * 60, "2026-06-05T23:00:00Z"},  // later: 02:00 on the 6th
		{12 * 60, "2026-06-05T09:00:00Z"}, // earlier: noon on the 5th
		{0, "2026-06-05T21:00:00Z"},
	} {
		next := ended.next(c.closing)
		if next.Date != dateOf(2026, time.June, 5) || !next.Start.Equal(ended.End) || !next.End.Equal(utc(c.end)) {
			t.Errorf("closing %d: %+v, want the 5th from %s to %s", c.closing, next, ended.End, c.end)
		}
	}
}

func TestAReportIsMadeAMinuteAfterTheDayEnds(t *testing.T) {
	d := dayAt(utc("2026-06-04T12:00:00Z"), 0)
	if d.ready(d.End) || d.ready(d.End.Add(settle-time.Nanosecond)) || !d.ready(d.End.Add(settle)) {
		t.Errorf("%+v is ready too soon or too late", d)
	}
}
