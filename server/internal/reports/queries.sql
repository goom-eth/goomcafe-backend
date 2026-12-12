-- The report queries (GOO-49): what the night report, the owner's numbers
-- and the shift cash check are made from.
--
-- Each one reads some branches (branch_ids) over a time, from since up to
-- until. Where a branch's day begins and ends is the caller's to say
-- (point 24): these queries only read a time. They decide no rule: what a
-- table owes is paying's, and is asked of it.
--
-- They read the tables of other features, and change nothing. The cash
-- handed in at the end of a shift (cash_hand_ins) is the one table that is
-- theirs.

-- name: Money :many
-- The money taken, by branch, way, bank and the bank it reached: the
-- night report's lines, and the owner's "today". A payment counts at the
-- time it was taken (point 24). A moved payment's two rows carry its time,
-- way and bank, so a move changes no total: only which visit it paid.
-- payments counts the payments taken, not the rows of moves.
SELECT p.branch_id, p.kind, p.bank, p.into_bank,
       (count(*) FILTER (WHERE p.moved_payment_id IS NULL))::int AS payments,
       sum(p.amount_cents)::bigint AS amount_cents,
       sum(p.sales_cents)::bigint AS sales_cents,
       sum(p.rounding_cents)::bigint AS rounding_cents,
       sum(p.tip_cents)::bigint AS tip_cents
FROM payments p
WHERE p.branch_id = ANY (@branch_ids::uuid[])
  AND p.taken_at >= @since::timestamptz AND p.taken_at < @until::timestamptz
GROUP BY p.branch_id, p.kind, p.bank, p.into_bank
ORDER BY p.branch_id, p.kind, p.bank NULLS FIRST, p.into_bank NULLS FIRST;

-- name: People :many
-- What each person did, by branch: the orders they confirmed and their
-- items' worth, how long guests' orders waited for them, the tables their
-- payments settled, the calls a guest had to make again, and the money
-- they took, its tips and its cash. The same rules as the waiter app's
-- "My day" (payments.MyWork), for everyone at once. A person appears when
-- they did any of it.
WITH confirmed AS (
    SELECT o.branch_id, o.handled_by AS staff_id,
           count(*) AS orders,
           sum((SELECT coalesce(sum(i.quantity * i.unit_price_cents), 0)
                FROM order_items i
                WHERE i.order_id = o.id AND i.state = 'confirmed')) AS confirmed_cents,
           avg(extract(epoch FROM o.handled_at - o.sent_at)) FILTER (WHERE o.source = 'guest') AS confirm_seconds
    FROM orders o
    WHERE o.branch_id = ANY (@branch_ids::uuid[]) AND o.state = 'confirmed'
      AND o.handled_at >= @since::timestamptz AND o.handled_at < @until::timestamptz
    GROUP BY o.branch_id, o.handled_by
), settled AS (
    SELECT v.branch_id, v.closed_by AS staff_id, count(*) AS tables_settled
    FROM table_visits v
    WHERE v.branch_id = ANY (@branch_ids::uuid[]) AND v.state = 'settled' AND v.closed_by IS NOT NULL
      AND v.closed_at >= @since::timestamptz AND v.closed_at < @until::timestamptz
    GROUP BY v.branch_id, v.closed_by
), calls AS (
    SELECT r.branch_id, r.waiter_id AS staff_id, count(*) FILTER (WHERE r.taps >= 2) AS called_again
    FROM requests r
    WHERE r.branch_id = ANY (@branch_ids::uuid[]) AND r.kind = 'call' AND r.waiter_id IS NOT NULL
      AND r.opened_at >= @since::timestamptz AND r.opened_at < @until::timestamptz
    GROUP BY r.branch_id, r.waiter_id
), taken AS (
    SELECT p.branch_id, p.taken_by AS staff_id,
           count(*) FILTER (WHERE p.moved_payment_id IS NULL) AS payments,
           sum(p.amount_cents) AS amount_cents,
           sum(p.tip_cents) AS tip_cents,
           coalesce(sum(p.amount_cents) FILTER (WHERE p.kind = 'cash'), 0) AS cash_cents
    FROM payments p
    WHERE p.branch_id = ANY (@branch_ids::uuid[])
      AND p.taken_at >= @since::timestamptz AND p.taken_at < @until::timestamptz
    GROUP BY p.branch_id, p.taken_by
), people AS (
    SELECT branch_id, staff_id FROM confirmed
    UNION SELECT branch_id, staff_id FROM settled
    UNION SELECT branch_id, staff_id FROM calls
    UNION SELECT branch_id, staff_id FROM taken
)
SELECT pe.branch_id, s.id AS staff_id, s.name, s.role,
       coalesce(c.orders, 0)::int AS orders_confirmed,
       coalesce(c.confirmed_cents, 0)::bigint AS confirmed_cents,
       coalesce(round(c.confirm_seconds), 0)::int AS average_confirm_seconds,
       coalesce(st.tables_settled, 0)::int AS tables_settled,
       coalesce(ca.called_again, 0)::int AS called_again,
       coalesce(t.payments, 0)::int AS payments,
       coalesce(t.amount_cents, 0)::bigint AS amount_cents,
       coalesce(t.tip_cents, 0)::bigint AS tip_cents,
       coalesce(t.cash_cents, 0)::bigint AS cash_cents
FROM people pe
JOIN staff s ON s.id = pe.staff_id
LEFT JOIN confirmed c ON c.branch_id = pe.branch_id AND c.staff_id = pe.staff_id
LEFT JOIN settled st ON st.branch_id = pe.branch_id AND st.staff_id = pe.staff_id
LEFT JOIN calls ca ON ca.branch_id = pe.branch_id AND ca.staff_id = pe.staff_id
LEFT JOIN taken t ON t.branch_id = pe.branch_id AND t.staff_id = pe.staff_id
ORDER BY pe.branch_id, s.name, s.id;

-- name: Discounts :many
-- The discounts given, oldest first: on which table and item, how much,
-- why, who gave it and on whose screen.
SELECT d.id, d.branch_id, d.visit_id, t.name AS table_name,
       d.order_item_id, i.name AS item_name,
       d.amount_cents, d.percent, d.reason,
       d.given_by, g.name AS given_by_name, d.asked_by, a.name AS asked_by_name, d.given_at
FROM discounts d
JOIN table_visits v ON v.id = d.visit_id
JOIN tables t ON t.id = v.table_id
LEFT JOIN order_items i ON i.id = d.order_item_id
JOIN staff g ON g.id = d.given_by
JOIN staff a ON a.id = d.asked_by
WHERE d.branch_id = ANY (@branch_ids::uuid[])
  AND d.given_at >= @since::timestamptz AND d.given_at < @until::timestamptz
ORDER BY d.given_at, d.id;

-- name: ReceiptDifferences :many
-- The printed receipts saved in the time that differ from the order: a
-- total that is not the order's (difference_cents, below 0 when it is
-- less), no number, or a total the waiter changed from the one the phone
-- read. Oldest first. A receipt counts at the time it was last saved.
SELECT r.visit_id, r.branch_id, t.name AS table_name, v.state AS visit_state,
       r.number, r.total_cents, r.order_cents, (r.total_cents - r.order_cents)::bigint AS difference_cents,
       r.edited, r.saved_by, s.name AS saved_by_name, r.saved_at
FROM printed_receipts r
JOIN table_visits v ON v.id = r.visit_id
JOIN tables t ON t.id = v.table_id
JOIN staff s ON s.id = r.saved_by
WHERE r.branch_id = ANY (@branch_ids::uuid[])
  AND r.saved_at >= @since::timestamptz AND r.saved_at < @until::timestamptz
  AND (r.total_cents <> r.order_cents OR r.number = '' OR r.edited)
ORDER BY r.saved_at, r.visit_id;

-- name: ClosedUnpaid :many
-- The visits closed unpaid in the time, oldest first, and who closed them.
-- What each owed is paying's to say.
SELECT v.id AS visit_id, v.branch_id, t.name AS table_name, v.opened_at, v.closed_at,
       v.closed_by, s.name AS closed_by_name
FROM table_visits v
JOIN tables t ON t.id = v.table_id
LEFT JOIN staff s ON s.id = v.closed_by
WHERE v.branch_id = ANY (@branch_ids::uuid[]) AND v.state = 'closed_unpaid'
  AND v.closed_at >= @since::timestamptz AND v.closed_at < @until::timestamptz
ORDER BY v.closed_at, v.id;

-- name: OpenAt :many
-- The visits that were open at a moment: opened before it, and closed
-- after it or not yet. At the end of a day, the tables still open; for a
-- day long gone, the same list as on that night. By branch and table.
-- What each owes is paying's to say. The range is the expression of the
-- index table_visits_open_range_idx (migration 00026), exactly: a visit
-- closed before it opened is open at no moment.
SELECT v.id AS visit_id, v.branch_id, t.name AS table_name, t.number AS table_number,
       v.opened_at, v.bill_asked_at, v.opened_by, s.name AS opened_by_name
FROM table_visits v
JOIN tables t ON t.id = v.table_id
JOIN staff s ON s.id = v.opened_by
WHERE v.branch_id = ANY (@branch_ids::uuid[])
  AND tstzrange(v.opened_at, CASE WHEN v.closed_at < v.opened_at THEN v.opened_at ELSE v.closed_at END, '[)')
      @> @at::timestamptz
ORDER BY v.branch_id, t.number, v.opened_at;

-- name: Stars :many
-- The guests' stars given in the time, to each person they were credited
-- to (ratings.waiter_id), by branch and name.
SELECT r.branch_id, s.id AS staff_id, s.name, s.role,
       count(*)::integer AS ratings, avg(r.stars)::float8 AS stars_average
FROM ratings r
JOIN staff s ON s.id = r.waiter_id
WHERE r.branch_id = ANY (@branch_ids::uuid[])
  AND r.rated_at >= @since::timestamptz AND r.rated_at < @until::timestamptz
GROUP BY r.branch_id, s.id, s.name, s.role
ORDER BY r.branch_id, s.name, s.id;

-- name: DayBranch :one
-- What a branch's days are made from: its closing time, and when it was
-- made, which is in its first day.
SELECT id, name, active, closing_minute, created_at
FROM branches
WHERE id = $1;

-- name: LastNightReport :one
-- The branch's newest night report: its day, and where it ended.
SELECT day, ends_at
FROM night_reports
WHERE branch_id = $1
ORDER BY day DESC
LIMIT 1;

-- name: AddNightReport :exec
-- A report already made for the day stays: made again, it is the same.
INSERT INTO night_reports (branch_id, day, starts_at, ends_at, produced_at, report)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (branch_id, day) DO NOTHING;

-- name: GetNightReport :one
SELECT report
FROM night_reports
WHERE branch_id = $1 AND day = $2;

-- name: NightReports :many
-- The branch's night reports of the days from first to last, newest first:
-- each one's day and totals, as they were written.
SELECT (report -> 'day')::text AS day, produced_at, (report -> 'totals')::text AS totals
FROM night_reports
WHERE branch_id = @branch_id AND day BETWEEN @first::date AND @last::date
ORDER BY day DESC;

-- name: DayBranches :many
-- What the days of the branches are made from, by name: those switched
-- on, or every one.
SELECT id, name, active, closing_minute, created_at
FROM branches
WHERE active OR NOT @only_active::boolean
ORDER BY lower(name), id;

-- name: PriceChanges :one
-- How many prices were changed in the time, in any branch or shared menu.
-- The condition is the index audit_log_price_changes_idx's (migration
-- 00032), word for word.
SELECT count(*)::integer
FROM audit_log
WHERE ((action IN ('menu_item.updated', 'item_size.updated') AND details ? 'price_cents')
       OR (action = 'item_option.updated' AND details ? 'extra_price_cents'))
  AND at >= @since::timestamptz AND at < @until::timestamptz;

-- name: StoredDay :one
-- Where a day that has its night report began and ended.
SELECT starts_at, ends_at
FROM night_reports
WHERE branch_id = $1 AND day = $2;

-- name: CashShift :one
-- A shift, as its cash check reads it.
SELECT id, branch_id, state, opened_at, closed_at
FROM shifts
WHERE id = $1;

-- name: LockCashShift :one
-- The same, locked until the transaction ends: two entries of the cash of
-- one shift, and a change to the shift, wait for each other.
SELECT id, branch_id, state, opened_at, closed_at
FROM shifts
WHERE id = $1
FOR NO KEY UPDATE;

-- name: StaffBranch :one
-- The branch a person belongs to; NULL for the owner.
SELECT branch_id
FROM staff
WHERE id = $1;

-- name: CashHandIn :one
-- The cash a person handed in for a shift, when it was entered.
SELECT handed_in_cents, note
FROM cash_hand_ins
WHERE shift_id = $1 AND staff_id = $2;

-- name: SetCashHandIn :exec
-- Entering it again replaces it.
INSERT INTO cash_hand_ins (shift_id, branch_id, staff_id, handed_in_cents, note, entered_by, entered_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (shift_id, staff_id) DO UPDATE
SET handed_in_cents = EXCLUDED.handed_in_cents,
    note = EXCLUDED.note,
    entered_by = EXCLUDED.entered_by,
    entered_at = EXCLUDED.entered_at;

-- name: ShiftCash :many
-- The shift cash check: for each person, the cash payments they took at
-- the branch from since up to until (no end while the shift is open), the
-- tips included, and the cash they handed in. A moved payment's two rows
-- carry its time and taker, so a move changes nothing here; payments
-- counts the payments taken, not the rows of moves. The people are those
-- with tables in the shift, those who took cash in it, and those whose
-- cash was entered; by name.
WITH taken AS (
    SELECT p.taken_by AS staff_id,
           count(*) FILTER (WHERE p.moved_payment_id IS NULL) AS payments,
           sum(p.amount_cents) AS amount_cents,
           sum(p.tip_cents) AS tip_cents
    FROM payments p
    WHERE p.branch_id = @branch_id AND p.kind = 'cash'
      AND p.taken_at >= @since::timestamptz
      AND (sqlc.narg('until')::timestamptz IS NULL OR p.taken_at < sqlc.narg('until')::timestamptz)
    GROUP BY p.taken_by
), people AS (
    SELECT a.staff_id FROM shift_assignments a WHERE a.shift_id = @shift_id
    UNION SELECT t.staff_id FROM taken t
    UNION SELECT h.staff_id FROM cash_hand_ins h WHERE h.shift_id = @shift_id
)
SELECT s.id AS staff_id, s.name,
       coalesce(t.payments, 0)::int AS payments,
       coalesce(t.amount_cents, 0)::bigint AS expected_cents,
       coalesce(t.tip_cents, 0)::bigint AS tip_cents,
       h.handed_in_cents, coalesce(h.note, '')::text AS note,
       h.entered_by, e.name AS entered_by_name, h.entered_at
FROM people pe
JOIN staff s ON s.id = pe.staff_id
LEFT JOIN taken t ON t.staff_id = s.id
LEFT JOIN cash_hand_ins h ON h.shift_id = @shift_id AND h.staff_id = s.id
LEFT JOIN staff e ON e.id = h.entered_by
ORDER BY s.name, s.id;

-- name: PriceChangeList :many
-- The prices changed in the time, newest first, with who changed them.
-- The first condition is the index audit_log_price_changes_idx's
-- (migration 00032), word for word. The names are those of the moment of
-- the change: the "from" of the thing's first rename after it, or its
-- name now; the renames' condition is audit_log_renames_idx's (migration
-- 00034). Asked for a branch, the list holds the changes of its own menu,
-- and those of a shared menu it serves: one its menu was copied from.
WITH changes AS (
    SELECT a.id, a.seq, a.at, a.branch_id, a.action, a.thing_type, a.thing_id, a.staff_id, a.staff_name,
           a.details -> (CASE WHEN a.action = 'item_option.updated' THEN 'extra_price_cents' ELSE 'price_cents' END) AS price
    FROM audit_log a
    WHERE ((a.action IN ('menu_item.updated', 'item_size.updated') AND a.details ? 'price_cents')
           OR (a.action = 'item_option.updated' AND a.details ? 'extra_price_cents'))
      AND a.at >= @since::timestamptz AND a.at < @until::timestamptz
), things AS (
    SELECT c.*,
           coalesce(sz.item_id, op.item_id, CASE WHEN c.thing_type = 'menu_item' THEN c.thing_id END) AS item_id,
           coalesce(sz.name, op.name) AS part_now
    FROM changes c
    LEFT JOIN item_sizes sz ON c.thing_type = 'item_size' AND sz.id = c.thing_id
    LEFT JOIN item_options op ON c.thing_type = 'item_option' AND op.id = c.thing_id
)
SELECT t.id AS audit_id, t.at, t.branch_id, t.thing_type, t.thing_id::uuid AS thing_id,
       coalesce((SELECT r.details -> 'name' ->> 'from'
                 FROM audit_log r
                 WHERE r.action IN ('menu_item.updated', 'item_size.updated', 'item_option.updated') AND r.details ? 'name'
                   AND r.thing_id = t.item_id AND r.seq > t.seq
                 ORDER BY r.seq
                 LIMIT 1), i.name, '')::text AS item_name,
       CASE WHEN t.thing_type = 'menu_item' THEN ''
            ELSE coalesce((SELECT r.details -> 'name' ->> 'from'
                           FROM audit_log r
                           WHERE r.action IN ('menu_item.updated', 'item_size.updated', 'item_option.updated') AND r.details ? 'name'
                             AND r.thing_id = t.thing_id AND r.seq > t.seq
                           ORDER BY r.seq
                           LIMIT 1), t.part_now, '')
       END::text AS part_name,
       (t.price ->> 'from')::bigint AS from_cents,
       (t.price ->> 'to')::bigint AS to_cents,
       t.staff_id, t.staff_name
FROM things t
LEFT JOIN menu_items i ON i.id = t.item_id
WHERE sqlc.narg('branch_id')::uuid IS NULL
   OR t.branch_id = sqlc.narg('branch_id')::uuid
   OR (t.branch_id IS NULL AND EXISTS (
          SELECT 1 FROM menus m
          WHERE m.branch_id = sqlc.narg('branch_id')::uuid AND m.source_menu_id = i.menu_id))
ORDER BY t.seq DESC;
