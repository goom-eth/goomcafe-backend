package ethiopian_test

import (
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/ethiopian"
)

func TestKnownDates(t *testing.T) {
	for _, c := range []struct {
		gregorian string
		want      string
	}{
		{"2026-09-11", "2019-01-01"}, // Enkutatash, 2019
		{"2026-12-11", "2019-04-02"},
		{"2026-12-10", "2019-04-01"},
		{"2025-01-07", "2017-04-29"}, // Genna
		{"2024-01-07", "2016-04-28"}, // Genna, in the year after a Pagume 6
		{"2023-09-12", "2016-01-01"}, // the year before a leap year begins a day later
		{"2023-09-11", "2015-13-06"}, // Pagume 6
		{"2023-09-06", "2015-13-01"},
		{"2000-01-01", "1992-04-22"},
		{"2027-01-19", "2019-05-11"}, // Timket
	} {
		g, err := time.Parse(time.DateOnly, c.gregorian)
		if err != nil {
			t.Fatal(err)
		}
		if got := ethiopian.Of(g).String(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.gregorian, got, c.want)
		}
	}
}

// TestEveryDay walks day by day through 30 years: each date follows the
// one before, months have 30 days, and Pagume 5, or 6 in the year before a
// Gregorian leap year.
func TestEveryDay(t *testing.T) {
	g := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	prev := ethiopian.Of(g)
	for range 30 * 366 {
		g = g.AddDate(0, 0, 1)
		d := ethiopian.Of(g)
		var want ethiopian.Date
		last := 30
		if prev.Month == 13 {
			last = 5
			if prev.Year%4 == 3 {
				last = 6
			}
		}
		switch {
		case prev.Day < last:
			want = ethiopian.Date{Year: prev.Year, Month: prev.Month, Day: prev.Day + 1}
		case prev.Month < 13:
			want = ethiopian.Date{Year: prev.Year, Month: prev.Month + 1, Day: 1}
		default:
			want = ethiopian.Date{Year: prev.Year + 1, Month: 1, Day: 1}
			// A new year begins on 11 September, or 12 before a leap year.
			day := 11
			if (g.Year()+1)%4 == 0 {
				day = 12
			}
			if g.Month() != time.September || g.Day() != day {
				t.Errorf("year %d began on %s", want.Year, g.Format(time.DateOnly))
			}
		}
		if d != want {
			t.Fatalf("%s: got %s after %s, want %s", g.Format(time.DateOnly), d, prev, want)
		}
		prev = d
	}
}
