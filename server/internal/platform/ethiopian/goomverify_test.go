package ethiopian_test

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/ethiopian"
)

// TestGoomVerifysDates is GOO-98's "done when": every day from 1950 to 2150
// has the Ethiopian date Goom Verify gives it, so a receipt, a report and
// a page of either product name a day alike.
//
// testdata/goomverify-month-starts.txt is the output of Goom Verify's own
// ethiopian() (its backend/app/reports/period_text.py), made by
// testdata/goomverify_month_starts.py: the day that begins each month. The
// days between two starts are that month's 1st, 2nd and so on, so every
// day is checked, and each month's length is Goom Verify's too.
func TestGoomVerifysDates(t *testing.T) {
	f, err := os.Open("testdata/goomverify-month-starts.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	type start struct {
		day         time.Time
		year, month int
	}
	var starts []start
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		var g string
		var s start
		if _, err := fmt.Sscanf(line, "%s %d-%d-01", &g, &s.year, &s.month); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if s.day, err = time.Parse(time.DateOnly, g); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		starts = append(starts, s)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if len(starts) < 2600 {
		t.Fatalf("only %d month starts", len(starts))
	}

	days := 0
	for i := 0; i+1 < len(starts); i++ {
		s := starts[i]
		for d, n := s.day, 1; d.Before(starts[i+1].day); d, n = d.AddDate(0, 0, 1), n+1 {
			want := ethiopian.Date{Year: s.year, Month: s.month, Day: n}
			if got := ethiopian.Of(d); got != want {
				t.Fatalf("%s: we say %s, Goom Verify says %s", d.Format(time.DateOnly), got, want)
			}
			days++
		}
	}
	t.Logf("%d days agree with Goom Verify, %s to %s", days,
		starts[0].day.Format(time.DateOnly), starts[len(starts)-1].day.Format(time.DateOnly))
}
