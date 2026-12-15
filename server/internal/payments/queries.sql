-- --- Visits ------------------------------------------------------------------

-- name: GetVisit :one
SELECT v.id, v.branch_id, v.table_id, t.number AS table_number, v.state
FROM table_visits v
JOIN tables t ON t.id = v.table_id
WHERE v.id = $1;

-- name: TableToPay :one
-- A table the waiter app pays at, with its open visit if it has one.
SELECT t.id, t.branch_id, v.id AS visit_id
FROM tables t
LEFT JOIN table_visits v ON v.table_id = t.id AND v.state IN ('open', 'bill')
WHERE t.id = $1;

-- name: StaffName :one
SELECT name FROM staff WHERE id = $1;

-- name: LockTable :one
-- The same lock live service takes before it changes a table's visit, so
-- that a payment and an order of one table follow each other.
SELECT id FROM tables WHERE id = $1 FOR NO KEY UPDATE;

-- name: LockTables :many
-- Two tables, for a move: in the order of their IDs, so that two moves
-- between the same tables wait for each other instead of locking each
-- other out.
SELECT id FROM tables WHERE id = ANY(@ids::uuid[]) ORDER BY id FOR NO KEY UPDATE;

-- name: VisitState :one
SELECT state FROM table_visits WHERE id = $1;

-- name: OtherOpenVisit :one
-- Whether the table opened another visit, which a settled visit cannot
-- reopen beside.
SELECT EXISTS (
    SELECT 1 FROM table_visits
    WHERE table_id = @table_id AND id <> @visit_id::uuid AND state IN ('open', 'bill')
);

-- --- What a visit owes -------------------------------------------------------

-- name: VATRate :one
SELECT vat_rate_bp FROM cafe;

-- name: ItemsCents :one
-- The visit's confirmed items that are not cancelled.
SELECT coalesce(sum(i.quantity * i.unit_price_cents), 0)::bigint
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE o.visit_id = @visit_id::uuid AND i.state = 'confirmed';

-- name: ItemsCentsAfter :one
-- The visit's confirmed items that are not cancelled, of the orders
-- confirmed after a time.
SELECT coalesce(sum(i.quantity * i.unit_price_cents), 0)::bigint
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE o.visit_id = @visit_id::uuid AND i.state = 'confirmed' AND o.handled_at > @after::timestamptz;

-- name: PrintedReceipt :one
SELECT * FROM printed_receipts WHERE visit_id = $1;

-- name: SavePrintedReceipt :one
INSERT INTO printed_receipts (visit_id, branch_id, number, total_cents, read_total_cents, edited, order_cents, saved_by, saved_at)
VALUES (@visit_id, @branch_id, @number, @total_cents, sqlc.narg(read_total_cents), @edited, @order_cents, @saved_by, @saved_at)
ON CONFLICT (visit_id) DO UPDATE
SET number = excluded.number, total_cents = excluded.total_cents, read_total_cents = excluded.read_total_cents,
    edited = excluded.edited, order_cents = excluded.order_cents, saved_by = excluded.saved_by, saved_at = excluded.saved_at
RETURNING *;

-- name: ClearPrintedReceipt :one
DELETE FROM printed_receipts WHERE visit_id = $1 RETURNING *;

-- name: VisitPayments :many
-- Oldest first; a row of a move after the payment it moved.
SELECT * FROM payments WHERE visit_id = @visit_id::uuid ORDER BY taken_at, moved_at NULLS FIRST, id;

-- --- Pay groups --------------------------------------------------------------

-- name: GetGroup :one
SELECT * FROM pay_groups WHERE id = $1;

-- name: GroupOf :one
-- The group a visit pays with: the one that was not undone.
SELECT g.* FROM pay_groups g
JOIN pay_group_visits gv ON gv.pay_group_id = g.id
WHERE gv.visit_id = $1 AND g.state <> 'undone';

-- name: GroupVisits :many
-- A group's visits, as paying reads a visit, in the order they were given.
SELECT v.id, v.branch_id, v.table_id, t.number AS table_number, v.state
FROM pay_group_visits gv
JOIN table_visits v ON v.id = gv.visit_id
JOIN tables t ON t.id = v.table_id
WHERE gv.pay_group_id = $1
ORDER BY gv.position;

-- name: GroupPayments :many
SELECT * FROM payments WHERE pay_group_id = @pay_group_id::uuid ORDER BY taken_at, id;

-- name: AddGroup :one
INSERT INTO pay_groups (id, branch_id, made_by, made_at) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: AddGroupVisit :exec
INSERT INTO pay_group_visits (pay_group_id, branch_id, visit_id, position) VALUES ($1, $2, $3, $4);

-- name: CloseGroup :exec
-- An open group, settled or closed unpaid with its visits.
UPDATE pay_groups SET state = @state WHERE id = @id AND state = 'open';

-- name: UndoGroup :exec
UPDATE pay_groups SET state = 'undone', undone_by = @undone_by::uuid, undone_at = @undone_at::timestamptz
WHERE id = @id AND state = 'open';

-- --- The guest's bill --------------------------------------------------------

-- name: GuestVisit :one
-- The visit a guest's phone sees.
SELECT visit_id FROM guest_devices WHERE id = $1;

-- name: GuestAccounts :many
-- The accounts a guest pays into: the branch's and the cafe's, at banks
-- that are not down.
SELECT a.bank, b.name AS bank_name, a.number
FROM bank_accounts a
JOIN banks b ON b.code = a.bank
WHERE (a.branch_id IS NULL OR a.branch_id = @branch_id::uuid) AND NOT b.down
ORDER BY a.position;

-- --- Discounts ---------------------------------------------------------------

-- name: VisitDiscounts :many
-- The discounts that count: on the whole visit, or on an item that is
-- confirmed and not cancelled; with what the item costs now, all of it (0
-- for the whole visit). What each takes off is worked out from it
-- (counted, in Go): an item's quantity may have gone down since.
SELECT sqlc.embed(d), coalesce(i.quantity * i.unit_price_cents, 0)::bigint AS item_cents
FROM discounts d
LEFT JOIN order_items i ON i.id = d.order_item_id
WHERE d.visit_id = $1 AND (d.order_item_id IS NULL OR i.state = 'confirmed')
ORDER BY d.given_at, d.id;

-- name: VisitItem :one
-- An item of the visit: its price, all of it, and its state.
SELECT (i.quantity * i.unit_price_cents)::bigint AS price_cents, i.state
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE i.id = @id AND o.visit_id = @visit_id::uuid;

-- name: AddDiscount :one
INSERT INTO discounts (id, branch_id, visit_id, order_item_id, amount_cents, percent, reason, given_by, asked_by, given_at)
VALUES (@id, @branch_id, @visit_id, sqlc.narg(order_item_id), @amount_cents, sqlc.narg(percent), @reason,
        @given_by, @asked_by, @given_at)
RETURNING *;

-- --- Banks -------------------------------------------------------------------

-- name: IsOurs :one
-- A bank of Goom Verify's list where the branch or the cafe has an account.
SELECT EXISTS (
    SELECT 1 FROM banks b
    JOIN bank_accounts a ON a.bank = b.code AND (a.branch_id IS NULL OR a.branch_id = @branch_id::uuid)
    WHERE b.code = @bank::text
);

-- name: IsBank :one
SELECT EXISTS (SELECT 1 FROM banks WHERE code = $1);

-- --- Checks ------------------------------------------------------------------

-- name: PaymentByClient :one
SELECT * FROM payments WHERE taken_by = @taken_by AND client_id = @client_id::uuid;

-- name: FirstTry :one
SELECT first_try_at, query_ref FROM check_tries
WHERE staff_id = $1 AND client_id = $2
ORDER BY at
LIMIT 1;

-- name: AddTry :exec
INSERT INTO check_tries (branch_id, visit_id, pay_group_id, staff_id, client_id, bank, into_bank, channel, query_ref,
                         result, first_try_at, at, payment_id)
VALUES (@branch_id, sqlc.narg(visit_id), sqlc.narg(pay_group_id), @staff_id, @client_id, @bank, sqlc.narg(into_bank),
        @channel, @query_ref, @result, @first_try_at, @at, sqlc.narg(payment_id));

-- name: UseReceipt :execrows
-- Takes the receipt for a payment about to be written: each of its numbers,
-- by bank (its own, and a twin's). Of two at the same moment, the second
-- waits for the first, then takes nothing. Fewer rows than numbers: one was
-- used already.
INSERT INTO used_receipts (bank, reference, payment_id)
SELECT unnest(@banks::text[]), unnest(@refs::text[]), @payment_id::uuid
ON CONFLICT DO NOTHING;

-- name: WhereUsed :one
-- Where a receipt paid, by any of its numbers: when, at which table of which
-- branch (a group's first), and by whom.
SELECT p.id, p.taken_by, p.client_id, p.taken_at, t.number AS table_number, t.name AS table_name, p.branch_id,
       b.name AS branch_name
FROM used_receipts u
JOIN payments p ON p.id = u.payment_id
JOIN table_visits v ON v.id = coalesce(p.visit_id, (
    SELECT gv.visit_id FROM pay_group_visits gv WHERE gv.pay_group_id = p.pay_group_id ORDER BY gv.position LIMIT 1))
JOIN tables t ON t.id = v.table_id
JOIN branches b ON b.id = p.branch_id
WHERE (u.bank, u.reference) IN (SELECT unnest(@banks::text[]), unnest(@refs::text[]))
LIMIT 1;

-- name: AddPayment :one
INSERT INTO payments (id, branch_id, visit_id, pay_group_id, kind, client_id, amount_cents, sales_cents, rounding_cents,
                      tip_cents, bank, into_bank, reference, paid_at, payer_name, taken_by, taken_at,
                      moved_payment_id, moved_by, moved_at, move_reason)
VALUES (@id, @branch_id, sqlc.narg(visit_id), sqlc.narg(pay_group_id), @kind, sqlc.narg(client_id), @amount_cents, @sales_cents, @rounding_cents,
        @tip_cents, sqlc.narg(bank), sqlc.narg(into_bank), sqlc.narg(reference), sqlc.narg(paid_at), sqlc.narg(payer_name),
        @taken_by, @taken_at, sqlc.narg(moved_payment_id), sqlc.narg(moved_by), sqlc.narg(moved_at),
        sqlc.narg(move_reason))
RETURNING *;

-- --- Moves -------------------------------------------------------------------

-- name: GetPayment :one
SELECT * FROM payments WHERE id = $1;

-- name: WasMoved :one
SELECT EXISTS (SELECT 1 FROM payments WHERE moved_payment_id = @id::uuid);

-- --- My day ------------------------------------------------------------------

-- name: MyPayments :many
-- The payments a person took in a branch in a time, newest first, each as
-- it stands now: a payment moved is shown once, at the table it went to.
-- A group's payment is shown at its first table.
SELECT p.id, p.kind, p.amount_cents, p.tip_cents, p.bank, p.into_bank, p.reference, p.payer_name, p.taken_at,
       s.name AS taken_by_name, t.name AS table_name
FROM payments p
JOIN staff s ON s.id = p.taken_by
JOIN table_visits v ON v.id = coalesce(p.visit_id, (
    SELECT gv.visit_id FROM pay_group_visits gv WHERE gv.pay_group_id = p.pay_group_id ORDER BY gv.position LIMIT 1))
JOIN tables t ON t.id = v.table_id
WHERE p.taken_by = @taken_by AND p.branch_id = @branch_id
  AND p.taken_at >= @since::timestamptz AND p.taken_at < @until::timestamptz
  AND p.amount_cents > 0
  AND NOT EXISTS (SELECT 1 FROM payments m WHERE m.moved_payment_id = p.id AND m.amount_cents < 0)
ORDER BY p.taken_at DESC, p.id DESC;

-- name: MyWork :one
-- What a person did in a branch in a time, beside their payments: the
-- sales of the orders they confirmed, the visits their payments settled,
-- how long guests' orders waited for them on average, how often a guest
-- had to call them again, and the stars guests gave them (ratings, GOO-55):
-- how many, and their average to one decimal (0 with none).
SELECT
    (SELECT coalesce(sum(i.quantity * i.unit_price_cents), 0)
     FROM order_items i
     JOIN orders o ON o.id = i.order_id
     WHERE o.handled_by = @staff_id::uuid AND o.branch_id = @branch_id::uuid AND o.state = 'confirmed' AND i.state = 'confirmed'
       AND o.handled_at >= @since::timestamptz AND o.handled_at < @until::timestamptz)::bigint AS sales_cents,
    (SELECT count(*)
     FROM table_visits v
     WHERE v.closed_by = @staff_id::uuid AND v.branch_id = @branch_id::uuid AND v.state = 'settled'
       AND v.closed_at >= @since::timestamptz AND v.closed_at < @until::timestamptz)::int AS tables_settled,
    (SELECT coalesce(round(avg(extract(epoch FROM o.handled_at - o.sent_at))), 0)
     FROM orders o
     WHERE o.handled_by = @staff_id::uuid AND o.branch_id = @branch_id::uuid AND o.source = 'guest' AND o.state = 'confirmed'
       AND o.handled_at >= @since::timestamptz AND o.handled_at < @until::timestamptz)::int AS average_confirm_seconds,
    (SELECT count(*)
     FROM requests r
     WHERE r.waiter_id = @staff_id::uuid AND r.branch_id = @branch_id::uuid AND r.kind = 'call' AND r.taps >= 2
       AND r.opened_at >= @since::timestamptz AND r.opened_at < @until::timestamptz)::int AS called_again,
    (SELECT count(*)
     FROM ratings g
     WHERE g.waiter_id = @staff_id::uuid AND g.branch_id = @branch_id::uuid
       AND g.rated_at >= @since::timestamptz AND g.rated_at < @until::timestamptz)::int AS ratings,
    (SELECT coalesce(round(avg(g.stars), 1), 0)
     FROM ratings g
     WHERE g.waiter_id = @staff_id::uuid AND g.branch_id = @branch_id::uuid
       AND g.rated_at >= @since::timestamptz AND g.rated_at < @until::timestamptz)::float8 AS stars_average;

-- --- Payers' names ------------------------------------------------------------

-- name: ForgetPayerNames :execrows
UPDATE payments SET payer_name = NULL
WHERE payer_name IS NOT NULL AND taken_at < @before::timestamptz;

-- --- Many visits' bills at once (the staff pages' lists, OwedMany) -----------

-- name: ManyVisits :many
SELECT v.id, v.branch_id, v.table_id, t.number AS table_number, v.state
FROM table_visits v
JOIN tables t ON t.id = v.table_id
WHERE v.id = ANY(@ids::uuid[]);

-- name: ManyItemsCents :many
-- Each visit's confirmed items that are not cancelled, as ItemsCents.
SELECT o.visit_id::uuid AS visit_id, coalesce(sum(i.quantity * i.unit_price_cents), 0)::bigint AS cents
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE o.visit_id = ANY(@ids::uuid[]) AND i.state = 'confirmed'
GROUP BY o.visit_id;

-- name: ManyVisitPayments :many
-- As VisitPayments, visit by visit.
SELECT * FROM payments WHERE visit_id = ANY(@ids::uuid[])
ORDER BY visit_id, taken_at, moved_at NULLS FIRST, id;

-- name: ManyVisitDiscounts :many
-- As VisitDiscounts, visit by visit.
SELECT sqlc.embed(d), coalesce(i.quantity * i.unit_price_cents, 0)::bigint AS item_cents
FROM discounts d
LEFT JOIN order_items i ON i.id = d.order_item_id
WHERE d.visit_id = ANY(@ids::uuid[]) AND (d.order_item_id IS NULL OR i.state = 'confirmed')
ORDER BY d.visit_id, d.given_at, d.id;

-- name: ManyPrintedReceipts :many
SELECT * FROM printed_receipts WHERE visit_id = ANY(@ids::uuid[]);

-- name: ManyItemsCentsAfterReceipt :many
-- As ItemsCentsAfter, after each visit's printed receipt was saved; a visit
-- with nothing after it is left out.
SELECT r.visit_id, coalesce(sum(i.quantity * i.unit_price_cents), 0)::bigint AS cents
FROM printed_receipts r
JOIN orders o ON o.visit_id = r.visit_id AND o.handled_at > r.saved_at
JOIN order_items i ON i.order_id = o.id AND i.state = 'confirmed'
WHERE r.visit_id = ANY(@ids::uuid[])
GROUP BY r.visit_id;

-- name: VisitsInGroups :many
-- The visits Owed reads one by one: in a group that was not undone.
SELECT gv.visit_id FROM pay_group_visits gv
JOIN pay_groups g ON g.id = gv.pay_group_id
WHERE gv.visit_id = ANY(@ids::uuid[]) AND g.state <> 'undone';
