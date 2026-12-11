package reports_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/reports"
	"goomcafe.et/server/internal/yeardata"
)

// budget is the time each report query may take for a day, on a year of
// two busy branches (GOO-49's "done when"). It is the median of a few runs,
// so that one slow moment of a shared CI machine does not fail it. The
// slowest query takes under 20 ms with the indexes of migration 00026, and
// 170 ms without them: a lost index fails the budget.
const budget = 100 * time.Millisecond

// The report queries on a year of generated data: each one answers a day
// within the budget, for one branch and for every branch, and the money
// balances. go test -short leaves it out.
func TestReportsOnAYear(t *testing.T) {
	if testing.Short() {
		t.Skip("it makes a year of service")
	}
	ctx := context.Background()
	database := dbtest.New(t)
	start := time.Now()
	made, err := yeardata.Make(ctx, database, yeardata.Default)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a year made in %s: %v", time.Since(start).Round(time.Second), made.Rows)
	for _, s := range made.Took[:3] {
		t.Logf("  of which %s: %s", s.Step, s.Time.Round(time.Millisecond))
	}

	// A day in the middle of the year, as the cafe counts it (midnight to
	// midnight, Addis time), for one branch and for both.
	from := made.To.AddDate(0, 0, -180)
	day := reports.Range{Branches: made.Branches[:1], From: from, To: from.AddDate(0, 0, 1)}
	both := reports.Range{Branches: made.Branches, From: day.From, To: day.To}

	queries := []struct {
		name string
		run  func(tx db.Tx, r reports.Range) (int, error)
	}{
		{"Money", func(tx db.Tx, r reports.Range) (int, error) { l, err := reports.Money(ctx, tx, r); return len(l), err }},
		{"People", func(tx db.Tx, r reports.Range) (int, error) { l, err := reports.People(ctx, tx, r); return len(l), err }},
		{"Discounts", func(tx db.Tx, r reports.Range) (int, error) {
			l, err := reports.Discounts(ctx, tx, r)
			return len(l), err
		}},
		{"ReceiptDifferences", func(tx db.Tx, r reports.Range) (int, error) {
			l, err := reports.ReceiptDifferences(ctx, tx, r)
			return len(l), err
		}},
		{"ClosedUnpaid", func(tx db.Tx, r reports.Range) (int, error) {
			l, err := reports.ClosedUnpaid(ctx, tx, r)
			return len(l), err
		}},
		// At one in the afternoon, Addis time, when tables are busy: the
		// year's visits all close by night.
		{"OpenAt", func(tx db.Tx, r reports.Range) (int, error) {
			l, err := reports.OpenAt(ctx, tx, r.Branches, r.From.Add(13*time.Hour))
			return len(l), err
		}},
	}
	for _, q := range queries {
		for _, c := range []struct {
			name string
			r    reports.Range
		}{{"one branch", day}, {"both branches", both}} {
			took, n := median(t, database, func(tx db.Tx) (int, error) { return q.run(tx, c.r) })
			t.Logf("%-26s %-13s %4d rows in %s", q.name, c.name, n, took)
			// One branch may have none of a rare thing on a day (a table
			// closed unpaid); both together must, or the time says nothing.
			if n == 0 && c.name == "both branches" {
				t.Errorf("%s, %s: no rows: the year has none to read", q.name, c.name)
			}
			if took > budget {
				t.Errorf("%s, %s: %s, over the budget of %s", q.name, c.name, took, budget)
			}
		}
	}

	// The tables open at a moment are found through their index. A full
	// read of the visits takes 40 ms, inside the budget, so the time alone
	// would not show that the query and the index no longer match. The
	// expression is OpenAt's.
	var plan string
	err = database.QueryRow(ctx, `EXPLAIN (FORMAT JSON) SELECT 1 FROM table_visits v WHERE v.branch_id = ANY ($1::uuid[])
  AND tstzrange(v.opened_at, CASE WHEN v.closed_at < v.opened_at THEN v.opened_at ELSE v.closed_at END, '[)') @> $2::timestamptz`,
		made.Branches, day.From.Add(13*time.Hour)).Scan(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "table_visits_open_range_idx") {
		t.Errorf("OpenAt does not use its index: %s", plan)
	}

	// The day's money balances, branch by branch and in total, and so does
	// the whole year's.
	for _, r := range []reports.Range{both, {Branches: made.Branches, From: made.From, To: made.To}} {
		var lines []reports.MoneyLine
		err := database.InSnapshot(ctx, func(tx db.Tx) error {
			lines, err = reports.Money(ctx, tx, r)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		byBranch, all := reports.Sum(lines)
		if len(byBranch) != len(made.Branches) || !all.Balanced() {
			t.Errorf("%s to %s: %d branches, %+v: does not balance", r.From, r.To, len(byBranch), all)
		}
		for b, tot := range byBranch {
			if !tot.Balanced() {
				t.Errorf("branch %s: %+v: does not balance", b, tot)
			}
		}
	}

	// The tables still open at the end of the year: five in each branch.
	var open []reports.OpenVisit
	err = database.InSnapshot(ctx, func(tx db.Tx) error {
		open, err = reports.OpenAt(ctx, tx, made.Branches, made.To)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := 5 * len(made.Branches); len(open) != want || !slices.IsSortedFunc(open, byBranchAndTable) {
		t.Errorf("open at the end of the year: %d visits, want %d, by branch and table", len(open), want)
	}
}

func byBranchAndTable(a, b reports.OpenVisit) int {
	if c := slices.Compare(a.BranchID[:], b.BranchID[:]); c != 0 {
		return c
	}
	return int(a.TableNumber - b.TableNumber)
}

// median runs a query five times, each in a snapshot of its own, and
// returns the middle time and how many rows it gave.
func median(t *testing.T, database *db.DB, run func(tx db.Tx) (int, error)) (time.Duration, int) {
	t.Helper()
	var times []time.Duration
	n := 0
	for range 5 {
		start := time.Now()
		err := database.InSnapshot(context.Background(), func(tx db.Tx) error {
			var err error
			n, err = run(tx)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, time.Since(start))
	}
	slices.Sort(times)
	return times[len(times)/2].Round(100 * time.Microsecond), n
}
