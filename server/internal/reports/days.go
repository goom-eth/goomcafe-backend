package reports

import (
	"context"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/clock"
)

// A branch's day (point 24, as the phase 5 contract writes it). Its date
// names it: Monday's day ends at Monday's closing time or, for a closing
// time before noon, at that time on Tuesday morning. It begins where the
// day before ended: for a day after a night report, at that report's end,
// so that a new closing time changes no day that has ended.

// Day is one day of a branch: its date, at midnight UTC, and its time.
type Day struct {
	Date       time.Time
	Start, End time.Time
}

// noon is the first closing time that ends a day on its own date.
const noon = 12 * 60

// endOf is where the day of date ends, at a closing time given in minutes
// after midnight, Addis time.
func endOf(date time.Time, closing int16) time.Time {
	y, m, d := date.Date()
	end := time.Date(y, m, d, 0, int(closing), 0, 0, clock.CafeZone)
	if closing < noon {
		end = end.AddDate(0, 0, 1)
	}
	return end.UTC()
}

// dateOf is a date as midnight UTC, the form Day keeps it in.
func dateOf(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// dayAt is the day that holds t, at a closing time, as it would be with
// that closing time on every day.
func dayAt(t time.Time, closing int16) Day {
	local := t.In(clock.CafeZone)
	date := dateOf(local.Year(), local.Month(), local.Day())
	for !endOf(date.AddDate(0, 0, -1), closing).After(t) {
		date = date.AddDate(0, 0, 1)
	}
	for endOf(date.AddDate(0, 0, -1), closing).After(t) {
		date = date.AddDate(0, 0, -1)
	}
	return Day{Date: date, Start: endOf(date.AddDate(0, 0, -1), closing), End: endOf(date, closing)}
}

// next is the day after d, at a closing time: it begins where d ended.
// Its end is after its start whatever the two closing times: a day's end
// falls from noon on its date to before noon on the next.
func (d Day) next(closing int16) Day {
	date := d.Date.AddDate(0, 0, 1)
	return Day{Date: date, Start: d.End, End: endOf(date, closing)}
}

// settle is how long after a day's end its night report is made: long
// enough for a payment taken at the last moment to have been saved.
const settle = time.Minute

// ready reports whether the night report of d can be made at now.
func (d Day) ready(now time.Time) bool {
	return !now.Before(d.End.Add(settle))
}

// Days is a branch's days from first to last, dates at midnight UTC: each
// as it was reported once it has ended, else at today's closing time. The
// ended days are reported first, so that each has the start and end it
// was reported with (the staff pages' reports, package liveboard).
func (s *Reports) Days(ctx context.Context, branchID uuid.UUID, first, last time.Time) ([]Day, error) {
	if err := s.catchUp(ctx, branchID); err != nil {
		return nil, err
	}
	b, err := s.q.DayBranch(ctx, branchID)
	if err != nil {
		return nil, err
	}
	progress, err := days(ctx, s.q, b, s.clock.Now())
	if err != nil {
		return nil, err
	}
	var out []Day
	for date := first; !date.After(last); date = date.AddDate(0, 0, 1) {
		d, err := s.dayOf(ctx, b, progress, date)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}
