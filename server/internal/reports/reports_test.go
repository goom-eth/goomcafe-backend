package reports_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/reports"
)

// A test day: the cafe's 4 June 2026, midnight to midnight in Addis Ababa.
var (
	dayFrom = time.Date(2026, 6, 3, 21, 0, 0, 0, time.UTC)
	dayTo   = dayFrom.AddDate(0, 0, 1)
)

// at is a time of the test day, Addis time.
func at(hour, minute int) time.Time {
	return dayFrom.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

// testDay is what the test day holds.
type testDay struct {
	bole, piassa               uuid.UUID // the branches
	abebe, bethel, manager, ch uuid.UUID // waiters of Bole, its manager, a waiter of Piassa
	t1, t2                     uuid.UUID // Bole's tables
	v1, v2, v3, v4             uuid.UUID // Bole's visits
}

// makeDay writes the test day, as the features would have:
//
//   - v1, table 1: a guest's order confirmed by Abebe two minutes after
//     it was sent, 2 tibs at 430 and a coffee taken off. Paid 900 by
//     telebirr, a tip of 40, and 200 in cash, which was then moved to v2.
//     A guest called Abebe twice. Abebe settled it.
//   - v2, table 2: an order Bethel added by mouth, 540. Its printed receipt
//     says 500, and the manager gave a discount of 50: it owed 450. Paid 455
//     in cash, a rounding of 5, and the 200 moved from v1. Bethel settled it.
//   - v3, table 1: closed unpaid by the manager.
//   - v4, table 2: opened at 8 at night, still open at midnight.
//
// Besides: a cash payment of Abebe's the day before, and one at Piassa.
func makeDay(t *testing.T, database *db.DB) testDay {
	t.Helper()
	d := testDay{
		bole: uuid.New(), piassa: uuid.New(),
		abebe: uuid.New(), bethel: uuid.New(), manager: uuid.New(), ch: uuid.New(),
		t1: uuid.New(), t2: uuid.New(),
		v1: uuid.New(), v2: uuid.New(), v3: uuid.New(), v4: uuid.New(),
	}
	menu, item := uuid.New(), uuid.New()
	piassaTable, piassaVisit := uuid.New(), uuid.New()
	o1, o2, guest := uuid.New(), uuid.New(), uuid.New()
	p3 := uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, d.bole, d.piassa)
	exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
	        ($1, $5, 'waiter', 'Abebe', 'abebe', 'h'), ($2, $5, 'waiter', 'Bethel', 'bethel', 'h'),
	        ($3, $5, 'manager', 'Meron', 'meron', 'h'), ($4, $6, 'waiter', 'Chala', 'chala', 'h')`,
		d.abebe, d.bethel, d.manager, d.ch, d.bole, d.piassa)
	exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $1, 'Hall'), ($2, $2, 'Hall')`, d.bole, d.piassa)
	exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES
	        ($1, $4, $4, 1, 'sticker-bole-1'), ($2, $4, $4, 2, 'sticker-bole-2'), ($3, $5, $5, 1, 'sticker-piassa-1')`,
		d.t1, d.t2, piassaTable, d.bole, d.piassa)
	exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Menu')`, menu, d.bole)
	exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $1, 'Food')`, menu)
	exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $2, 'Tibs', 43000)`, item, menu)

	exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by, bill_asked_at, closed_at, closed_by) VALUES
	        ($1, $5, $6, 'settled', $9, $10, $11, $12, $10),
	        ($2, $5, $7, 'settled', $13, $14, $15, $16, $14),
	        ($3, $5, $6, 'closed_unpaid', $17, $10, NULL, $18, $19),
	        ($4, $5, $7, 'open', $20, $14, NULL, NULL, NULL),
	        ($8, $21, $22, 'settled', $13, $23, $15, $16, $23)`,
		d.v1, d.v2, d.v3, d.v4, d.bole, d.t1, d.t2, piassaVisit,
		at(10, 0), d.abebe, at(10, 50), at(11, 0),
		at(12, 0), d.bethel, at(12, 50), at(13, 0),
		at(14, 0), at(15, 0), d.manager,
		at(20, 0), d.piassa, piassaTable, d.ch)

	exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
	      VALUES ($1, 'hash', $2, $3, 'sticker-bole-1', $4, $5)`, guest, d.bole, d.t1, d.v1, at(10, 0))
	exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, sent_by, state, sent_at, handled_by, handled_at) VALUES
	        ($1, $3, $4, $5, 'guest', gen_random_uuid(), $6, NULL, 'confirmed', $7, $8, $9),
	        ($2, $3, $10, $11, 'waiter', gen_random_uuid(), NULL, $12, 'confirmed', $13, $12, $13)`,
		o1, o2, d.bole, d.t1, d.v1, guest, at(10, 0), d.abebe, at(10, 2),
		d.t2, d.v2, d.bethel, at(12, 5))
	exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state, cancelled_by, cancelled_at, cancel_reason) VALUES
	        ($1, 0, $3, 'Tibs', 2, 43000, 'confirmed', NULL, NULL, NULL),
	        ($1, 1, $3, 'Coffee', 1, 10000, 'cancelled', $4, $5, 'Spilt'),
	        ($2, 0, $3, 'Kitfo', 1, 54000, 'confirmed', NULL, NULL, NULL)`,
		o1, o2, item, d.manager, at(10, 30))
	exec(`INSERT INTO requests (branch_id, table_id, visit_id, kind, waiter_id, taps, state, opened_at, last_tap_at, reminded_at, ended_at, end_reason) VALUES
	        ($1, $2, $3, 'call', $4, 2, 'ended', $5, $6, $6, $7, 'handled'),
	        ($1, $8, $9, 'call', $10, 1, 'ended', $5, $5, NULL, $7, 'handled')`,
		d.bole, d.t1, d.v1, d.abebe, at(10, 20), at(10, 22), at(10, 25), d.t2, d.v2, d.bethel)

	exec(`INSERT INTO discounts (id, branch_id, visit_id, amount_cents, reason, given_by, asked_by, given_at)
	      VALUES (gen_random_uuid(), $1, $2, 5000, 'Regular guest', $3, $4, $5)`, d.bole, d.v2, d.manager, d.bethel, at(12, 45))
	exec(`INSERT INTO printed_receipts (visit_id, branch_id, number, total_cents, order_cents, saved_by, saved_at) VALUES
	        ($1, $3, 'R1', 86000, 86000, $4, $6), ($2, $3, 'R2', 50000, 54000, $5, $7)`,
		d.v1, d.v2, d.bole, d.abebe, d.bethel, at(10, 45), at(12, 40))

	pay := `INSERT INTO payments (id, branch_id, visit_id, kind, client_id, amount_cents, sales_cents, rounding_cents, tip_cents,
	                              bank, reference, paid_at, taken_by, taken_at)
	        VALUES (coalesce($1, gen_random_uuid()), $2, $3, $4, gen_random_uuid(), $5, $6, $7, $8, $9, $10, $11, $12, $13)`
	exec(pay, nil, d.bole, d.v1, "bank_checked", 90000, 86000, 0, 4000, "telebirr", "FT1", at(10, 54), d.abebe, at(10, 55))
	exec(pay, p3, d.bole, d.v1, "cash", 20000, 20000, 0, 0, nil, nil, nil, d.abebe, at(10, 56))
	exec(pay, nil, d.bole, d.v2, "cash", 45500, 45000, 500, 0, nil, nil, nil, d.bethel, at(12, 55))
	exec(pay, nil, d.bole, d.v1, "cash", 1000, 1000, 0, 0, nil, nil, nil, d.abebe, dayFrom.Add(-time.Hour))
	exec(pay, nil, d.piassa, piassaVisit, "cash", 7000, 7000, 0, 0, nil, nil, nil, d.ch, at(12, 55))
	// The 200 moves from v1 to v2: two rows, at the time it was taken.
	move := `INSERT INTO payments (branch_id, visit_id, kind, amount_cents, sales_cents, rounding_cents, tip_cents,
	                               taken_by, taken_at, moved_payment_id, moved_by, moved_at, move_reason)
	         VALUES ($1, $2, 'cash', $3, $3, 0, 0, $4, $5, $6, $7, $8, 'Wrong table')`
	exec(move, d.bole, d.v1, -20000, d.abebe, at(10, 56), p3, d.manager, at(12, 0))
	exec(move, d.bole, d.v2, 20000, d.abebe, at(10, 56), p3, d.manager, at(12, 0))
	return d
}

// read runs fn in a snapshot, as a report reads.
func read[T any](t *testing.T, database *db.DB, fn func(tx db.Tx) (T, error)) T {
	t.Helper()
	var out T
	err := database.InSnapshot(context.Background(), func(tx db.Tx) error {
		var err error
		out, err = fn(tx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMoney(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	d := makeDay(t, database)
	bole := reports.Range{Branches: []uuid.UUID{d.bole}, From: dayFrom, To: dayTo}

	lines := read(t, database, func(tx db.Tx) ([]reports.MoneyLine, error) { return reports.Money(ctx, tx, bole) })
	if len(lines) != 2 {
		t.Fatalf("lines: %+v, want cash and telebirr", lines)
	}
	// By way: bank-checked, then cash. Cash: 455 and 200 taken, the 200
	// moved within the day.
	bank, cash := lines[0], lines[1]
	if cash.Kind != reports.KindCash || cash.Bank != nil || cash.Payments != 2 || cash.AmountCents != 65500 ||
		cash.SalesCents != 65000 || cash.RoundingCents != 500 || cash.TipCents != 0 {
		t.Errorf("cash: %+v", cash)
	}
	if bank.Kind != reports.KindBankChecked || *bank.Bank != "telebirr" || bank.IntoBank != nil || bank.Payments != 1 ||
		bank.AmountCents != 90000 || bank.SalesCents != 86000 || bank.TipCents != 4000 {
		t.Errorf("telebirr: %+v", bank)
	}

	byBranch, all := reports.Sum(lines)
	want := reports.Totals{Payments: 3, BankCents: 90000, CashCents: 65500, TipCents: 4000, SalesCents: 151500, RoundingCents: 500}
	if all != want || byBranch[d.bole] != want || !all.Balanced() || all.TakenCents() != 155500 {
		t.Errorf("totals: %+v, want %+v", all, want)
	}

	// The owner's view adds Piassa.
	both := bole
	both.Branches = []uuid.UUID{d.bole, d.piassa}
	byBranch, all = reports.Sum(read(t, database, func(tx db.Tx) ([]reports.MoneyLine, error) { return reports.Money(ctx, tx, both) }))
	if len(byBranch) != 2 || byBranch[d.piassa].CashCents != 7000 || all.CashCents != 72500 || !all.Balanced() {
		t.Errorf("both branches: %+v, total %+v", byBranch, all)
	}

	// A day before holds only the 10 taken then.
	before := reports.Range{Branches: bole.Branches, From: dayFrom.AddDate(0, 0, -1), To: dayFrom}
	_, all = reports.Sum(read(t, database, func(tx db.Tx) ([]reports.MoneyLine, error) { return reports.Money(ctx, tx, before) }))
	if all.CashCents != 1000 || all.Payments != 1 {
		t.Errorf("the day before: %+v", all)
	}
}

func TestPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	d := makeDay(t, database)
	bole := reports.Range{Branches: []uuid.UUID{d.bole}, From: dayFrom, To: dayTo}

	people := read(t, database, func(tx db.Tx) ([]reports.Person, error) { return reports.People(ctx, tx, bole) })
	// The manager confirmed, settled, took and was called for nothing.
	want := []reports.Person{
		{BranchID: d.bole, StaffID: d.abebe, Name: "Abebe", Role: "waiter", OrdersConfirmed: 1, ConfirmedCents: 86000,
			AverageConfirmSeconds: 120, TablesSettled: 1, CalledAgain: 1, Payments: 2, AmountCents: 110000, TipCents: 4000, CashCents: 20000},
		{BranchID: d.bole, StaffID: d.bethel, Name: "Bethel", Role: "waiter", OrdersConfirmed: 1, ConfirmedCents: 54000,
			TablesSettled: 1, Payments: 1, AmountCents: 45500, CashCents: 45500},
	}
	if len(people) != len(want) {
		t.Fatalf("people: %+v", people)
	}
	for i := range want {
		if people[i] != want[i] {
			t.Errorf("person %d:\n got %+v\nwant %+v", i, people[i], want[i])
		}
	}
}

func TestTheDaysLists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	d := makeDay(t, database)
	bole := reports.Range{Branches: []uuid.UUID{d.bole}, From: dayFrom, To: dayTo}

	discounts := read(t, database, func(tx db.Tx) ([]reports.Discount, error) { return reports.Discounts(ctx, tx, bole) })
	if len(discounts) != 1 || discounts[0].VisitID != d.v2 || discounts[0].TableName != "T2" || discounts[0].AmountCents != 5000 ||
		discounts[0].GivenByName != "Meron" || discounts[0].AskedByName != "Bethel" || discounts[0].OrderItemID != nil {
		t.Errorf("discounts: %+v", discounts)
	}

	// v1's receipt matches its order, so only v2's is listed.
	receipts := read(t, database, func(tx db.Tx) ([]reports.ReceiptDifference, error) {
		return reports.ReceiptDifferences(ctx, tx, bole)
	})
	if len(receipts) != 1 || receipts[0].VisitID != d.v2 || receipts[0].Number != "R2" || receipts[0].DifferenceCents != -4000 ||
		receipts[0].VisitState != "settled" || receipts[0].SavedByName != "Bethel" {
		t.Errorf("receipt differences: %+v", receipts)
	}

	closed := read(t, database, func(tx db.Tx) ([]reports.ClosedVisit, error) { return reports.ClosedUnpaid(ctx, tx, bole) })
	if len(closed) != 1 || closed[0].VisitID != d.v3 || *closed[0].ClosedByName != "Meron" {
		t.Errorf("closed unpaid: %+v", closed)
	}

	// At midnight only v4 is open; at ten past ten, only v1. Piassa's
	// visit is not Bole's.
	for _, c := range []struct {
		at   time.Time
		want uuid.UUID
	}{{dayTo, d.v4}, {at(10, 10), d.v1}} {
		open := read(t, database, func(tx db.Tx) ([]reports.OpenVisit, error) { return reports.OpenAt(ctx, tx, bole.Branches, c.at) })
		if len(open) != 1 || open[0].VisitID != c.want {
			t.Errorf("open at %s: %+v", c.at, open)
		}
	}
	// A visit closed at a moment is no longer open at it.
	if open := read(t, database, func(tx db.Tx) ([]reports.OpenVisit, error) {
		return reports.OpenAt(ctx, tx, bole.Branches, at(11, 0))
	}); len(open) != 0 {
		t.Errorf("open at 11, when v1 closed: %+v", open)
	}
}

func TestARangeNeedsABranchAndATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	for _, r := range []reports.Range{
		{From: dayFrom, To: dayTo},
		{Branches: []uuid.UUID{uuid.New()}, From: dayTo, To: dayFrom},
		{Branches: []uuid.UUID{uuid.New()}, From: dayFrom, To: dayFrom},
	} {
		err := database.InSnapshot(ctx, func(tx db.Tx) error {
			_, err := reports.Money(ctx, tx, r)
			return err
		})
		if !errors.Is(err, reports.ErrRange) {
			t.Errorf("%+v: %v, want ErrRange", r, err)
		}
	}
}

// A visit closed before it opened, as when the server's clock was moved
// back, can still close: the index of open times takes it. It was open at
// no moment.
func TestAVisitClosedBeforeItOpened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := dbtest.New(t)
	d := makeDay(t, database)
	if _, err := database.Exec(ctx, `UPDATE table_visits SET state = 'closed_unpaid', closed_at = $2, closed_by = $3 WHERE id = $1`,
		d.v4, at(19, 0), d.manager); err != nil {
		t.Fatal(err)
	}
	for _, moment := range []time.Time{at(19, 30), at(20, 0), dayTo} {
		open := read(t, database, func(tx db.Tx) ([]reports.OpenVisit, error) {
			return reports.OpenAt(ctx, tx, []uuid.UUID{d.bole}, moment)
		})
		if len(open) != 0 {
			t.Errorf("open at %s: %+v", moment, open)
		}
	}
}
