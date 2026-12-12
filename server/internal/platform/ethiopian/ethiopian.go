// Package ethiopian converts a Gregorian date to the Ethiopian calendar:
// twelve months of 30 days, then Pagume of 5 days, or 6 in the year before
// a Gregorian leap year. Meskerem 1, 2019 is 11 September 2026.
//
// It counts days by the Julian day number, as the usual Amete Mihret
// conversion does. Every day from 1950 to 2150 has the date Goom Verify
// gives it (GOO-98, goomverify_test.go), so both products name a day alike.
package ethiopian

import (
	"fmt"
	"time"
)

// epoch is the Julian day number of the day before Meskerem 1 of year 1,
// Amete Mihret.
const epoch = 1724220

// unixDay is the Julian day number of 1 January 1970.
const unixDay = 2440588

// Date is a date of the Ethiopian calendar. Month 13 is Pagume.
type Date struct {
	Year, Month, Day int
}

// String is the date as year-month-day, "2019-04-02": Tahsas 2, 2019.
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
}

// julian is the Julian day number of an Ethiopian date.
func julian(year, month, day int) int {
	return epoch + 365*(year-1) + year/4 + 30*(month-1) + day
}

// FromGregorian is the Ethiopian date of a Gregorian one.
func FromGregorian(year int, month time.Month, day int) Date {
	days := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / (24 * 60 * 60)
	jdn := int(days) + unixDay
	// The year begins on its Meskerem 1: the estimate is never more than
	// one year out, in either direction.
	y := (4*(jdn-epoch) + 1463) / 1461
	for julian(y, 1, 1) > jdn {
		y--
	}
	for julian(y+1, 1, 1) <= jdn {
		y++
	}
	n := jdn - julian(y, 1, 1)
	return Date{Year: y, Month: n/30 + 1, Day: n%30 + 1}
}

// Of is the Ethiopian date of t's own calendar day, in t's location.
func Of(t time.Time) Date {
	return FromGregorian(t.Year(), t.Month(), t.Day())
}
