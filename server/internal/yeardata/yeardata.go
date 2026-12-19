// Package yeardata fills a test database with a year of a cafe's service
// (GOO-49): branches with their staff, tables and menu, and every day's
// visits, orders, calls, discounts, printed receipts and payments. The
// report queries are timed on it, and the rush-hour test of B6 uses it
// again.
//
// It is for tests only. It writes the rows straight into the tables, one
// statement at a time, inside one transaction: the database's own rules
// (its constraints and triggers) still hold, but no feature's code runs, so
// nothing is audited and no event is written.
//
// The same Options give the same rows: the random numbers come from a
// seed, and so do the IDs it makes. The rows' own defaults (the IDs of
// order lines and requests) are still random. Each settled visit is paid what it owed (its items, or its printed
// receipt's total, less its discount), so a day's money balances.
package yeardata

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
)

// Options is how much service to make.
type Options struct {
	Branches     int       // default 2
	Days         int       // default 365
	VisitsPerDay int       // per branch; default 300, a busy branch
	End          time.Time // the end of the last day; default Default.End
	// CheckKeys checks every foreign key as the rows go in. Without it,
	// when the database's user may (a superuser, as in development and
	// CI), the year is made with them unchecked: five times faster. The
	// CHECK and UNIQUE constraints hold either way, and yeardata's own
	// test makes a few days with the keys checked.
	CheckKeys bool
}

// Default is a year of two busy branches, ending at midnight in Addis
// Ababa on 1 December 2026.
var Default = Options{
	Branches:     2,
	Days:         365,
	VisitsPerDay: 300,
	End:          time.Date(2026, 11, 30, 21, 0, 0, 0, time.UTC),
}

// The shape of each branch.
const (
	waitersPerBranch = 8
	tablesPerBranch  = 30
	itemsPerMenu     = 40
	// Visits still open when the year ends, per branch, on tables 1 to 5.
	openAtTheEnd = 5
)

// Made is what Make made.
type Made struct {
	Branches []uuid.UUID
	// From is the first day's start; To is Options.End.
	From, To time.Time
	// Rows made, by table.
	Rows map[string]int64
	// How long each step took, the slowest first.
	Took []Took
}

// Took is how long a step of Make took.
type Took struct {
	Step string
	Time time.Duration
}

// Make fills database with the service of Options, and analyses it.
func Make(ctx context.Context, database *db.DB, o Options) (Made, error) {
	if o.Branches == 0 {
		o.Branches = Default.Branches
	}
	if o.Days == 0 {
		o.Days = Default.Days
	}
	if o.VisitsPerDay == 0 {
		o.VisitsPerDay = Default.VisitsPerDay
	}
	if o.End.IsZero() {
		o.End = Default.End
	}
	made := Made{From: o.End.AddDate(0, 0, -o.Days), To: o.End, Rows: map[string]int64{}}
	err := database.InTx(ctx, func(tx db.Tx) error {
		if !o.CheckKeys {
			// A foreign key is checked by a trigger, which the replica
			// role does not fire. Only a superuser may take it.
			var super bool
			err := tx.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&super)
			if err != nil {
				return err
			}
			if super {
				if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
					return err
				}
			}
		}
		for _, s := range steps {
			start := time.Now()
			tag, err := tx.Exec(ctx, s.sql, s.args(o)...)
			if err != nil {
				return fmt.Errorf("yeardata: %s: %w", s.name, err)
			}
			made.Took = append(made.Took, Took{s.name, time.Since(start)})
			if s.table != "" {
				made.Rows[s.table] += tag.RowsAffected()
			}
		}
		slices.SortStableFunc(made.Took, func(a, b Took) int { return cmp.Compare(b.Time, a.Time) })
		rows, err := tx.Query(ctx, `SELECT id FROM yd_branches ORDER BY n`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			made.Branches = append(made.Branches, id)
		}
		return rows.Err()
	})
	if err != nil {
		return Made{}, err
	}
	// The planner needs to know the tables' sizes to choose the indexes a
	// real installation would.
	if _, err := database.Exec(ctx, `ANALYZE`); err != nil {
		return Made{}, err
	}
	return made, nil
}

type step struct {
	name  string
	table string // the table whose rows it adds, to count them
	sql   string
	args  func(Options) []any
}

func none(Options) []any { return nil }

// steps make the year, in order. The yd_* tables are this transaction's
// own, dropped at its end. A visit's random choices are drawn once, into
// yd_visits, so that every later step agrees with them.
var steps = []step{
	{name: "seed", sql: `SELECT setseed(0.49)`, args: none},

	{name: "branches", args: func(o Options) []any { return []any{o.Branches} }, sql: `
CREATE TEMP TABLE yd_branches ON COMMIT DROP AS
SELECT n, md5(random()::text)::uuid AS id FROM generate_series(1, $1::int) n;
`},
	{name: "insert branches", table: "branches", args: none, sql: `
INSERT INTO branches (id, name) SELECT id, 'Year branch ' || n FROM yd_branches`},

	{name: "staff", args: func(Options) []any { return []any{waitersPerBranch} }, sql: `
CREATE TEMP TABLE yd_staff ON COMMIT DROP AS
SELECT b.id AS branch_id, b.n AS branch_n, w AS n, md5(random()::text)::uuid AS id,
       CASE WHEN w = 0 THEN 'manager' ELSE 'waiter' END AS role
FROM yd_branches b, generate_series(0, $1::int) w`},
	{name: "insert staff", table: "staff", args: none, sql: `
INSERT INTO staff (id, branch_id, role, name, login, secret_hash)
SELECT id, branch_id, role, initcap(role) || ' ' || branch_n || '-' || n, 'yd-' || branch_n || '-' || n, 'not-a-hash'
FROM yd_staff`},

	{name: "areas", table: "areas", args: none, sql: `
INSERT INTO areas (id, branch_id, name) SELECT id, id, 'Hall' FROM yd_branches`},
	{name: "tables", args: func(Options) []any { return []any{tablesPerBranch} }, sql: `
CREATE TEMP TABLE yd_tables ON COMMIT DROP AS
SELECT b.id AS branch_id, t AS n, md5(random()::text)::uuid AS id, 'yd' || md5(b.id::text || t) AS sticker_code
FROM yd_branches b, generate_series(1, $1::int) t`},
	{name: "insert tables", table: "tables", args: none, sql: `
INSERT INTO tables (id, branch_id, area_id, number, sticker_code)
SELECT id, branch_id, branch_id, n, sticker_code FROM yd_tables`},

	{name: "menus", table: "menus", args: none, sql: `
INSERT INTO menus (id, branch_id, name) SELECT id, id, 'Menu' FROM yd_branches`},
	{name: "categories", table: "menu_categories", args: none, sql: `
INSERT INTO menu_categories (id, menu_id, name) SELECT id, id, 'Food' FROM yd_branches`},
	{name: "items", args: func(Options) []any { return []any{itemsPerMenu} }, sql: `
CREATE TEMP TABLE yd_items ON COMMIT DROP AS
SELECT b.id AS branch_id, i AS n, md5(random()::text)::uuid AS id, 'Dish ' || i AS name,
       (30 + (i * 37) % 570) * 100 AS price_cents
FROM yd_branches b, generate_series(1, $1::int) i`},
	{name: "insert items", table: "menu_items", args: none, sql: `
INSERT INTO menu_items (id, menu_id, category_id, name, price_cents)
SELECT id, branch_id, branch_id, name, price_cents FROM yd_items`},

	// Every visit of the year: its table, its waiter, when it opened and
	// closed, and how it ended. One in a hundred is closed unpaid.
	{name: "visits", args: func(o Options) []any {
		return []any{o.Days, o.VisitsPerDay, o.End, waitersPerBranch, tablesPerBranch}
	}, sql: `
CREATE TEMP TABLE yd_visits ON COMMIT DROP AS
SELECT md5(random()::text)::uuid AS id, x.branch_id,
       1 + floor(random() * $5::int)::int AS table_n,
       1 + floor(random() * $4::int)::int AS waiter_n,
       x.opened_at,
       x.opened_at + interval '20 minutes' + random() * interval '70 minutes' AS closed_at,
       CASE WHEN random() < 0.01 THEN 'closed_unpaid' ELSE 'settled' END AS state,
       1 + floor(random() * 3)::int AS orders
FROM (SELECT b.id AS branch_id,
             -- Between 7 in the morning and 9 at night, Addis time.
             $3::timestamptz - ($1::int - d + 1) * interval '1 day'
                 + interval '7 hours' + random() * interval '14 hours' AS opened_at
      FROM yd_branches b, generate_series(1, $1::int) d, generate_series(1, $2::int) k) x`},
	{name: "insert visits", table: "table_visits", args: none, sql: `
INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by, bill_asked_at, closed_at, closed_by)
SELECT v.id, v.branch_id, t.id, v.state, v.opened_at, w.id,
       CASE WHEN v.state = 'settled' THEN v.closed_at - interval '5 minutes' END,
       v.closed_at,
       CASE WHEN v.state = 'settled' THEN w.id ELSE m.id END
FROM yd_visits v
JOIN yd_tables t ON t.branch_id = v.branch_id AND t.n = v.table_n
JOIN yd_staff w ON w.branch_id = v.branch_id AND w.n = v.waiter_n
JOIN yd_staff m ON m.branch_id = v.branch_id AND m.n = 0`},

	// One guest phone for each visit, which sends its guests' orders.
	{name: "guest phones", table: "guest_devices", args: none, sql: `
INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
SELECT v.id, md5(v.id::text), v.branch_id, t.id, t.sticker_code, v.id, v.opened_at
FROM yd_visits v JOIN yd_tables t ON t.branch_id = v.branch_id AND t.n = v.table_n`},

	// One to three orders a visit, a quarter of them added by mouth; one in
	// twenty refused.
	{name: "orders", args: none, sql: `
CREATE TEMP TABLE yd_orders ON COMMIT DROP AS
SELECT md5(random()::text)::uuid AS id, v.id AS visit_id, v.branch_id, v.table_n, v.waiter_n,
       CASE WHEN random() < 0.25 THEN 'waiter' ELSE 'guest' END AS source,
       CASE WHEN random() < 0.05 THEN 'refused' ELSE 'confirmed' END AS state,
       v.opened_at + (k - 1) * interval '15 minutes' AS sent_at,
       interval '20 seconds' + random() * interval '4 minutes' AS wait,
       1 + floor(random() * 4)::int AS lines
FROM yd_visits v, generate_series(1, v.orders) k`},
	{name: "insert orders", table: "orders", args: none, sql: `
INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, sent_by, state,
                    sent_at, handled_by, handled_at, code, day_number)
SELECT o.id, o.branch_id, t.id, o.visit_id, o.source, md5(random()::text)::uuid,
       CASE WHEN o.source = 'guest' THEN o.visit_id END,
       CASE WHEN o.source = 'waiter' THEN w.id END,
       o.state, o.sent_at, w.id, o.sent_at + o.wait,
       -- The replica role skips the trigger that gives the code: four
       -- letters from the order's ID (not unique in a day, as test data).
       translate(upper(substr(md5(o.id::text), 1, 4)), '0123456789', 'GHJKLMNPQR'),
       -- and the number: the branch's visits of the Addis day, as they opened.
       dense_rank() OVER (PARTITION BY o.branch_id, ((v.opened_at AT TIME ZONE 'UTC') + interval '3 hours')::date
                          ORDER BY v.opened_at, v.id)::int
FROM yd_orders o
JOIN yd_tables t ON t.branch_id = o.branch_id AND t.n = o.table_n
JOIN yd_staff w ON w.branch_id = o.branch_id AND w.n = o.waiter_n
JOIN yd_visits v ON v.id = o.visit_id`},

	// One to four lines an order, one to three of each; one confirmed line
	// in fifty cancelled by the manager.
	{name: "items of orders", table: "order_items", args: func(Options) []any { return []any{itemsPerMenu} }, sql: `
INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state, refused_reason,
                         cancelled_by, cancelled_at, cancel_reason)
SELECT o.id, l.position, i.id, i.name, l.quantity, i.price_cents, l.state,
       CASE WHEN l.state = 'refused' THEN 'sold_out' END,
       CASE WHEN l.state = 'cancelled' THEN m.id END,
       CASE WHEN l.state = 'cancelled' THEN o.sent_at + o.wait + interval '10 minutes' END,
       CASE WHEN l.state = 'cancelled' THEN 'Sent back' END
FROM yd_orders o
JOIN yd_staff m ON m.branch_id = o.branch_id AND m.n = 0
CROSS JOIN LATERAL (
    SELECT p - 1 AS position,
           1 + floor(random() * 3)::int AS quantity,
           1 + floor(random() * $1::int)::int AS item_n,
           CASE WHEN o.state = 'refused' THEN 'refused'
                WHEN random() < 0.02 THEN 'cancelled'
                ELSE 'confirmed' END AS state
    FROM generate_series(1, o.lines) p
) l
JOIN yd_items i ON i.branch_id = o.branch_id AND i.n = l.item_n`},

	// Each order's request, ended when it was handled.
	{name: "order requests", table: "requests", args: none, sql: `
INSERT INTO requests (branch_id, table_id, visit_id, kind, order_id, waiter_id, state, opened_at, last_tap_at,
                      ended_at, end_reason, ended_by)
SELECT o.branch_id, t.id, o.visit_id, 'order', o.id, w.id, 'ended', o.sent_at, o.sent_at,
       o.sent_at + o.wait, 'confirmed', w.id
FROM yd_orders o
JOIN yd_tables t ON t.branch_id = o.branch_id AND t.n = o.table_n
JOIN yd_staff w ON w.branch_id = o.branch_id AND w.n = o.waiter_n`},
	// "Call the waiter" at two visits in five: one tap mostly, sometimes a
	// second, now and then a third that reached every waiter.
	{name: "calls", table: "requests", args: none, sql: `
INSERT INTO requests (branch_id, table_id, visit_id, kind, waiter_id, taps, state, opened_at, last_tap_at,
                      reminded_at, alert_at, ended_at, end_reason, ended_by)
SELECT c.branch_id, t.id, c.id, 'call', w.id, c.taps, 'ended', c.at, c.at + (c.taps - 1) * interval '2 minutes',
       CASE WHEN c.taps >= 2 THEN c.at + interval '2 minutes' END,
       CASE WHEN c.taps >= 3 THEN c.at + interval '4 minutes' END,
       c.at + (c.taps - 1) * interval '2 minutes' + interval '1 minute', 'handled', w.id
FROM (SELECT v.*, v.opened_at + interval '10 minutes' AS at,
             CASE WHEN r < 0.80 THEN 1 WHEN r < 0.95 THEN 2 ELSE 3 END AS taps
      FROM (SELECT *, random() AS pick, random() AS r FROM yd_visits) v
      WHERE v.pick < 0.4) c
JOIN yd_tables t ON t.branch_id = c.branch_id AND t.n = c.table_n
JOIN yd_staff w ON w.branch_id = c.branch_id AND w.n = c.waiter_n`},
	{name: "bill requests", table: "requests", args: none, sql: `
INSERT INTO requests (branch_id, table_id, visit_id, kind, waiter_id, state, opened_at, last_tap_at,
                      ended_at, end_reason)
SELECT v.branch_id, t.id, v.id, 'bill', w.id, 'ended', v.closed_at - interval '5 minutes',
       v.closed_at - interval '5 minutes', v.closed_at, 'settled'
FROM yd_visits v
JOIN yd_tables t ON t.branch_id = v.branch_id AND t.n = v.table_n
JOIN yd_staff w ON w.branch_id = v.branch_id AND w.n = v.waiter_n
WHERE v.state = 'settled'`},

	// What each visit's confirmed lines came to.
	{name: "totals", args: none, sql: `
CREATE TEMP TABLE yd_totals ON COMMIT DROP AS
SELECT v.id AS visit_id, v.branch_id, v.waiter_n, v.closed_at, v.state,
       coalesce(sum(i.quantity * i.unit_price_cents) FILTER (WHERE i.state = 'confirmed'), 0)::bigint AS items_cents,
       random() AS discount_pick, random() AS receipt_pick, random() AS receipt_off
FROM yd_visits v
LEFT JOIN yd_orders o ON o.visit_id = v.id
LEFT JOIN order_items i ON i.order_id = o.id
GROUP BY v.id, v.branch_id, v.waiter_n, v.closed_at, v.state`},

	// A tenth off at three settled visits in a hundred, given by the
	// manager on the waiter's screen.
	{name: "discounts", table: "discounts", args: none, sql: `
INSERT INTO discounts (id, branch_id, visit_id, amount_cents, percent, reason, given_by, asked_by, given_at)
SELECT md5(random()::text)::uuid, v.branch_id, v.visit_id, v.items_cents / 10, 10, 'Regular guest', m.id, w.id,
       v.closed_at - interval '10 minutes'
FROM yd_totals v
JOIN yd_staff m ON m.branch_id = v.branch_id AND m.n = 0
JOIN yd_staff w ON w.branch_id = v.branch_id AND w.n = v.waiter_n
WHERE v.state = 'settled' AND v.discount_pick < 0.03 AND v.items_cents > 0`},

	// A printed receipt at one settled visit in ten; a fifth of them for
	// less than the order, now and then with no number.
	{name: "printed receipts", table: "printed_receipts", args: none, sql: `
INSERT INTO printed_receipts (visit_id, branch_id, number, total_cents, read_total_cents, order_cents,
                              saved_by, saved_at, edited)
SELECT v.visit_id, v.branch_id,
       CASE WHEN v.receipt_off < 0.02 THEN '' ELSE 'R' || row_number() OVER (PARTITION BY v.branch_id ORDER BY v.closed_at, v.visit_id) END,
       r.total, r.total, v.items_cents, w.id, v.closed_at - interval '8 minutes', false
FROM yd_totals v
JOIN yd_staff w ON w.branch_id = v.branch_id AND w.n = v.waiter_n
CROSS JOIN LATERAL (
    SELECT CASE WHEN v.receipt_off < 0.2 THEN greatest(v.items_cents - (1 + floor(v.receipt_off * 25)::int) * 10000, 0)
                ELSE v.items_cents END AS total
) r
WHERE v.state = 'settled' AND v.receipt_pick < 0.1`},

	// What each settled visit owed, and how it was paid: by one payment,
	// or two at one visit in ten. Half are bank-checked, two in five cash,
	// the rest not checked. A tip at one payment in five, a rounding at one
	// in ten.
	{name: "payments", args: none, sql: `
CREATE TEMP TABLE yd_payments ON COMMIT DROP AS
SELECT v.visit_id, v.branch_id, v.waiter_n, v.closed_at - interval '1 minute' AS taken_at,
       part, parts, owed,
       CASE WHEN part < parts THEN owed / parts ELSE owed - (owed / parts) * (parts - 1) END AS sales_cents,
       random() AS way, random() AS bank_pick, random() AS extra, random() AS extra_size
FROM (SELECT t.*,
             greatest(coalesce(r.total_cents, t.items_cents) - coalesce(d.amount_cents, 0), 0) AS owed,
             CASE WHEN random() < 0.1 THEN 2 ELSE 1 END AS parts
      FROM yd_totals t
      LEFT JOIN printed_receipts r ON r.visit_id = t.visit_id
      LEFT JOIN discounts d ON d.visit_id = t.visit_id
      WHERE t.state = 'settled') v,
     generate_series(1, v.parts) part
WHERE v.owed > 0`},
	{name: "insert payments", table: "payments", args: none, sql: `
INSERT INTO payments (branch_id, visit_id, kind, client_id, amount_cents, sales_cents, rounding_cents, tip_cents,
                      bank, into_bank, reference, paid_at, taken_by, taken_at)
SELECT p.branch_id, p.visit_id, p.kind, md5(random()::text)::uuid,
       p.sales_cents + p.rounding_cents + p.tip_cents, p.sales_cents, p.rounding_cents, p.tip_cents,
       p.bank,
       CASE WHEN p.kind <> 'cash' AND p.bank <> 'cbe' AND p.bank_pick > 0.95 THEN 'cbe' END,
       CASE WHEN p.kind = 'bank_checked' THEN 'FT' || upper(substr(md5(p.visit_id::text || p.part), 1, 10)) END,
       CASE WHEN p.kind = 'bank_checked' THEN p.taken_at - interval '1 minute' END,
       w.id, p.taken_at
FROM (SELECT y.*,
             CASE WHEN y.way < 0.5 THEN 'bank_checked' WHEN y.way < 0.9 THEN 'cash' ELSE 'not_checked' END AS kind,
             CASE WHEN y.way >= 0.5 AND y.way < 0.9 THEN NULL
                  ELSE (ARRAY ['cbe', 'telebirr', 'cbe_birr', 'abyssinia', 'dashen', 'mpesa'])[1 + floor(y.bank_pick * 6)::int] END AS bank,
             CASE WHEN y.extra < 0.2 THEN 0 WHEN y.extra < 0.3 THEN 100 * (1 + floor(y.extra_size * 10)::int) ELSE 0 END AS rounding_cents,
             CASE WHEN y.extra < 0.2 THEN 1500 + 500 * floor(y.extra_size * 18)::int ELSE 0 END AS tip_cents
      FROM yd_payments y) p
JOIN yd_staff w ON w.branch_id = p.branch_id AND w.n = p.waiter_n`},

	// The visits still open when the year ends, each on its own table.
	{name: "open visits", table: "table_visits", args: func(o Options) []any { return []any{o.End, openAtTheEnd} }, sql: `
INSERT INTO table_visits (branch_id, table_id, state, opened_at, opened_by)
SELECT t.branch_id, t.id, 'open', $1::timestamptz - interval '1 hour', w.id
FROM yd_tables t
JOIN yd_staff w ON w.branch_id = t.branch_id AND w.n = 1
WHERE t.n <= $2::int`},
}
