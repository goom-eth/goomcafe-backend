package yeardata_test

import (
	"context"
	"testing"

	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/yeardata"
)

// A few days, made with every foreign key checked: the rows the year is
// made of keep every rule of the schema, and each settled visit was paid
// what it owed.
func TestAFewDaysKeepEveryRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	o := yeardata.Options{Days: 3, VisitsPerDay: 60, CheckKeys: true}
	made, err := yeardata.Make(ctx, database, o)
	if err != nil {
		t.Fatal(err)
	}

	if len(made.Branches) != yeardata.Default.Branches || !made.To.Equal(yeardata.Default.End) ||
		!made.From.Equal(made.To.AddDate(0, 0, -3)) {
		t.Errorf("made %d branches, from %s to %s", len(made.Branches), made.From, made.To)
	}
	// 2 branches, 3 days, 60 visits a day, and 5 still open in each.
	if got := made.Rows["table_visits"]; got != 2*3*60+2*5 {
		t.Errorf("visits: %d", got)
	}
	for _, table := range []string{"orders", "order_items", "requests", "payments", "discounts", "printed_receipts"} {
		if made.Rows[table] == 0 {
			t.Errorf("no %s: %v", table, made.Rows)
		}
	}

	// Every settled visit's sales parts are what it owed: its confirmed
	// items, or its printed receipt's total, less its discount.
	var wrong int
	err = database.QueryRow(ctx, `
SELECT count(*) FROM (
    SELECT v.id,
           greatest(coalesce(r.total_cents, (SELECT coalesce(sum(i.quantity * i.unit_price_cents), 0)
                                             FROM orders o JOIN order_items i ON i.order_id = o.id
                                             WHERE o.visit_id = v.id AND i.state = 'confirmed'))
                    - coalesce(d.amount_cents, 0), 0) AS owed,
           (SELECT coalesce(sum(p.sales_cents), 0) FROM payments p WHERE p.visit_id = v.id) AS paid
    FROM table_visits v
    LEFT JOIN printed_receipts r ON r.visit_id = v.id
    LEFT JOIN discounts d ON d.visit_id = v.id
    WHERE v.state = 'settled') x
WHERE owed <> paid`).Scan(&wrong)
	if err != nil {
		t.Fatal(err)
	}
	if wrong != 0 {
		t.Errorf("%d settled visits were not paid what they owed", wrong)
	}

	// Every closed visit falls inside its day, open between 7 in the
	// morning and half past ten at night, Addis time.
	var outside int
	err = database.QueryRow(ctx, `
SELECT count(*) FROM table_visits
WHERE closed_at IS NOT NULL
  AND (opened_at < $1 OR closed_at >= $2
       OR (opened_at AT TIME ZONE 'Africa/Addis_Ababa')::time < '07:00'
       OR (closed_at AT TIME ZONE 'Africa/Addis_Ababa')::time > '22:30')`,
		made.From, made.To).Scan(&outside)
	if err != nil {
		t.Fatal(err)
	}
	if outside != 0 {
		t.Errorf("%d visits outside their day", outside)
	}
}

// The same options make the same service.
func TestTheSameOptionsMakeTheSameRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := yeardata.Options{Days: 2, VisitsPerDay: 30}
	var sums [2]int64
	for i := range sums {
		database := dbtest.New(t)
		if _, err := yeardata.Make(ctx, database, o); err != nil {
			t.Fatal(err)
		}
		if err := database.QueryRow(ctx, `SELECT sum(amount_cents) FROM payments`).Scan(&sums[i]); err != nil {
			t.Fatal(err)
		}
	}
	if sums[0] != sums[1] || sums[0] == 0 {
		t.Errorf("the money taken: %d, then %d", sums[0], sums[1])
	}
}
