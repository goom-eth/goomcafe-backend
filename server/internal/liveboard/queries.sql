-- The staff pages' Live board (docs/WEB-LIVE-REPORTS.md, stage A). Reads
-- only: every change goes through the features that own it.

-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1)::bool;

-- name: Tables :many
-- The branch's tables switched on (or these, switched on or not), by
-- number: their area, their waiter in the open shift, their open visit.
SELECT t.id, t.name, t.number, t.active, a.name AS area,
       w.id AS waiter_id, w.name AS waiter_name,
       v.id AS visit_id, v.opened_at AS visit_opened_at
FROM tables t
JOIN areas a ON a.id = t.area_id
LEFT JOIN shifts s ON s.branch_id = t.branch_id AND s.state = 'open'
LEFT JOIN shift_assignments sa ON sa.shift_id = s.id AND sa.table_id = t.id
LEFT JOIN staff w ON w.id = sa.staff_id
LEFT JOIN table_visits v ON v.table_id = t.id AND v.state IN ('open', 'bill')
WHERE t.branch_id = @branch_id::uuid
  AND (cardinality(@only_ids::uuid[]) = 0 AND t.active OR t.id = ANY(@only_ids::uuid[]))
ORDER BY t.number, t.id;

-- name: OpenRequests :many
-- The branch's requests that have not ended, oldest first.
SELECT table_id, kind, state, taps, opened_at
FROM requests
WHERE branch_id = @branch_id::uuid AND state <> 'ended'
ORDER BY opened_at, id;

-- name: OpenGroups :many
-- The visits of the branch that pay together now, with their group.
SELECT gv.visit_id, gv.pay_group_id
FROM pay_group_visits gv
JOIN pay_groups g ON g.id = gv.pay_group_id
WHERE gv.branch_id = @branch_id::uuid AND g.state = 'open';

-- name: Cleared :many
-- The last call cleared at each table since a time, and who cleared it.
SELECT DISTINCT ON (r.table_id) r.table_id, l.staff_name, l.at
FROM audit_log l
JOIN requests r ON r.id = l.thing_id
WHERE l.branch_id = @branch_id::uuid AND l.action = 'request.cleared' AND l.at >= @since::timestamptz
ORDER BY r.table_id, l.at DESC;

-- name: TableAlert :one
-- The table's request that called a third time, if one still does.
SELECT id FROM requests
WHERE table_id = $1 AND state = 'alert'
ORDER BY alert_at
LIMIT 1;

-- name: DayOrders :many
-- The branch's orders sent in a time, or of these visits, or these orders:
-- all but the refused ones, oldest first.
SELECT o.id, o.code, o.day_number, o.table_id, t.name AS table_name, t.active AS table_active, o.visit_id, o.source, o.state, o.sent_at,
       sb.name AS sent_by_name, sb.role AS sent_by_role, hb.name AS handled_by_name,
       coalesce(v.state, '')::text AS visit_state
FROM orders o
JOIN tables t ON t.id = o.table_id
LEFT JOIN staff sb ON sb.id = o.sent_by
LEFT JOIN staff hb ON hb.id = o.handled_by
LEFT JOIN table_visits v ON v.id = o.visit_id
WHERE o.branch_id = @branch_id::uuid AND o.state <> 'refused'
  AND ((o.sent_at >= @from_at::timestamptz AND o.sent_at < @to_at::timestamptz)
       OR o.visit_id = ANY(@visits::uuid[]) OR o.id = ANY(@ids::uuid[]))
ORDER BY o.sent_at, o.id;

-- name: OrderLines :many
-- The orders' lines the pages show (as service.ShownLines), in order.
SELECT order_id, item_id, name, coalesce(name_am, '')::text AS name_am,
       coalesce(size_name, '')::text AS size_name, coalesce(size_name_am, '')::text AS size_name_am,
       quantity, unit_price_cents, state
FROM order_items
WHERE order_id = ANY(@order_ids::uuid[]) AND state IN ('waiting', 'confirmed')
ORDER BY order_id, position;

-- name: OrderState :one
SELECT state FROM orders WHERE id = $1;

-- name: VisitsOfGroups :many
-- Every visit of these pay groups.
SELECT pay_group_id, visit_id FROM pay_group_visits WHERE pay_group_id = ANY(@groups::uuid[]);

-- name: GroupOfVisits :many
-- The pay group each of these visits belongs to, open or not (but undone).
SELECT gv.visit_id, gv.pay_group_id, g.state
FROM pay_group_visits gv
JOIN pay_groups g ON g.id = gv.pay_group_id
WHERE gv.visit_id = ANY(@visits::uuid[]) AND g.state <> 'undone';

-- name: Printed :many
SELECT p.visit_id, p.number, p.total_cents, s.name AS saved_by_name, p.saved_at
FROM printed_receipts p
JOIN staff s ON s.id = p.saved_by
WHERE p.visit_id = ANY(@visits::uuid[]);

-- name: DayPayments :many
-- The branch's payments taken in a time, or toward these visits: the rows
-- as taken, not those of a move. Where each is now: the visit of its
-- latest move, else its own.
SELECT p.id, p.kind, p.amount_cents, p.sales_cents, p.rounding_cents, p.tip_cents, p.bank, p.reference, p.payer_name,
       p.taken_at, s.name AS taken_by_name,
       coalesce(m.visit_id, p.visit_id) AS visit_id, p.pay_group_id,
       coalesce(v.state, g.state, '')::text AS bill_state
FROM payments p
-- Those that may be asked for, each found by an index (a year holds a
-- branch's hundred thousand payments); the WHERE below says which are.
JOIN (
    SELECT c.id FROM payments c
    WHERE c.branch_id = @branch_id::uuid AND c.taken_at >= @from_at::timestamptz AND c.taken_at < @to_at::timestamptz
    UNION
    SELECT c.id FROM payments c WHERE c.visit_id = ANY(@visits::uuid[])
    UNION
    SELECT c.moved_payment_id FROM payments c
    WHERE c.visit_id = ANY(@visits::uuid[]) AND c.moved_payment_id IS NOT NULL
    UNION
    SELECT c.id FROM payments c
    WHERE c.pay_group_id IN (SELECT pay_group_id FROM pay_group_visits WHERE visit_id = ANY(@visits::uuid[]))
) asked ON asked.id = p.id
JOIN staff s ON s.id = p.taken_by
LEFT JOIN LATERAL (
    SELECT visit_id FROM payments mv
    WHERE mv.moved_payment_id = p.id AND mv.amount_cents > 0
    ORDER BY mv.moved_at DESC
    LIMIT 1
) m ON true
LEFT JOIN table_visits v ON v.id = coalesce(m.visit_id, p.visit_id)
LEFT JOIN pay_groups g ON g.id = p.pay_group_id
WHERE p.branch_id = @branch_id::uuid AND p.moved_payment_id IS NULL
  AND ((p.taken_at >= @from_at::timestamptz AND p.taken_at < @to_at::timestamptz)
       OR coalesce(m.visit_id, p.visit_id) = ANY(@visits::uuid[])
       OR p.pay_group_id IN (SELECT pay_group_id FROM pay_group_visits WHERE visit_id = ANY(@visits::uuid[])))
ORDER BY p.taken_at DESC, p.id;

-- name: VisitTables :many
-- The table of each visit, with its name.
SELECT v.id, v.table_id, t.name AS table_name
FROM table_visits v
JOIN tables t ON t.id = v.table_id
WHERE v.id = ANY(@visits::uuid[]);

-- name: DayTries :many
-- The branch's tries at checking a receipt in a time, or toward these
-- visits, newest first.
SELECT c.id, c.visit_id, c.pay_group_id, c.bank, c.into_bank, c.query_ref, c.result, c.at, c.payment_id,
       s.name AS staff_name, coalesce(p.amount_cents, 0)::bigint AS amount_cents
FROM check_tries c
JOIN staff s ON s.id = c.staff_id
LEFT JOIN payments p ON p.id = c.payment_id
WHERE c.branch_id = @branch_id::uuid
  AND ((c.at >= @from_at::timestamptz AND c.at < @to_at::timestamptz)
       OR c.visit_id = ANY(@visits::uuid[])
       OR c.pay_group_id IN (SELECT pay_group_id FROM pay_group_visits WHERE visit_id = ANY(@visits::uuid[])))
ORDER BY c.at DESC, c.id;

-- name: DayRecords :many
-- The money actions of the branch in a time: payments moved, visits closed
-- unpaid, as the audit log keeps them, newest first.
SELECT id, action, thing_id, staff_name, at, details
FROM audit_log
WHERE branch_id = @branch_id::uuid AND action IN ('payment.moved', 'visit.closed_unpaid')
  AND at >= @from_at::timestamptz AND at < @to_at::timestamptz
ORDER BY at DESC, seq DESC;

-- name: OrderCodes :many
-- The codes of the orders of these visits, oldest first.
SELECT visit_id, code FROM orders
WHERE visit_id = ANY(@visits::uuid[]) AND state = 'confirmed'
ORDER BY sent_at, id;

-- name: Waiters :many
-- The branch's waiters switched on, with when they last came or went: their
-- last presence event, else their phone's last sign-in, else their account.
SELECT s.id, s.name,
       coalesce(
           (SELECT max(e.at) FROM events e
            WHERE e.kind IN ('waiter.online', 'waiter.offline') AND s.id = ANY(e.waiters)),
           (SELECT max(d.last_seen_at) FROM staff_devices d WHERE d.staff_id = s.id),
           s.created_at)::timestamptz AS since
FROM staff s
WHERE s.branch_id = @branch_id::uuid AND s.role = 'waiter' AND s.active
  AND (cardinality(@only_ids::uuid[]) = 0 OR s.id = ANY(@only_ids::uuid[]))
ORDER BY s.name, s.id;

-- name: PaymentBranch :one
SELECT branch_id, coalesce(visit_id, '00000000-0000-0000-0000-000000000000')::uuid AS visit_id FROM payments WHERE id = $1;

-- name: TableVisitAt :one
-- The table's open visit; else its newest.
SELECT id FROM table_visits
WHERE table_id = $1
ORDER BY (state IN ('open', 'bill')) DESC, opened_at DESC
LIMIT 1;

-- name: TableBranch :one
SELECT branch_id, active FROM tables WHERE id = $1;

-- name: RangeVisits :many
-- The visits of the branch's orders sent in a time: their orders out of it
-- count too, for what each was paid.
SELECT DISTINCT o.visit_id::uuid AS visit_id
FROM orders o
WHERE o.branch_id = @branch_id::uuid AND o.state <> 'refused' AND o.visit_id IS NOT NULL
  AND o.sent_at >= @from_at::timestamptz AND o.sent_at < @to_at::timestamptz;

-- name: AllBranches :many
-- Every branch, for the owner's lists across branches: those switched off or
-- deleted keep their place in the orders and reports of their days.
SELECT id, active FROM branches ORDER BY created_at, id;

-- name: ThirdCalls :one
-- How many of the branch's calls reached every waiter in a time.
SELECT count(*)::int FROM requests
WHERE branch_id = @branch_id::uuid AND alert_at >= @from_at::timestamptz AND alert_at < @to_at::timestamptz;

-- name: OpenAt :many
-- The tables whose bill was open at a moment, by number.
SELECT t.name
FROM table_visits v
JOIN tables t ON t.id = v.table_id
WHERE v.branch_id = @branch_id::uuid AND v.opened_at < @at::timestamptz
  AND (v.closed_at IS NULL OR v.closed_at > @at::timestamptz)
ORDER BY t.number, t.name;

-- name: DayRatings :many
-- The guests' stars given in a time, oldest first.
SELECT r.rated_at, r.stars, t.name AS table_name, s.name AS waiter_name
FROM ratings r
JOIN table_visits v ON v.id = r.visit_id
JOIN tables t ON t.id = v.table_id
LEFT JOIN staff s ON s.id = r.waiter_id
WHERE r.branch_id = @branch_id::uuid AND r.rated_at >= @from_at::timestamptz AND r.rated_at < @to_at::timestamptz
ORDER BY r.rated_at, r.id;

-- name: AuditLines :many
-- The audit log's entries the staff pages show, in a time, newest first,
-- with the names they are told with: the table, the dish, the other person,
-- and the order's code.
SELECT a.id, a.seq::bigint AS seq, a.at, a.staff_id, a.staff_name, a.staff_role, a.branch_id, a.action, a.details,
       coalesce(tt.name, vt.name, rt.name, ot.name, mt.name, '')::text AS table_name,
       coalesce(mi.name, oi.name, '')::text AS item_name,
       coalesce(mi.name_am, oi.name_am, '')::text AS item_name_am,
       coalesce(ps.name, '')::text AS person,
       coalesce(o.code, vc.code, '')::text AS order_code
FROM audit_log a
LEFT JOIN tables tt ON a.thing_type = 'table' AND tt.id = a.thing_id
LEFT JOIN table_visits v ON a.thing_type = 'visit' AND v.id = a.thing_id
LEFT JOIN tables vt ON vt.id = v.table_id
LEFT JOIN requests rq ON a.thing_type = 'request' AND rq.id = a.thing_id
LEFT JOIN tables rt ON rt.id = rq.table_id
LEFT JOIN order_items oi ON a.thing_type = 'order_item' AND oi.id = a.thing_id
LEFT JOIN orders o ON o.id = oi.order_id
LEFT JOIN tables ot ON ot.id = o.table_id
LEFT JOIN table_visits mv ON a.action = 'payment.moved' AND mv.id = (a.details->>'to_visit_id')::uuid
LEFT JOIN tables mt ON mt.id = mv.table_id
LEFT JOIN menu_items mi ON a.thing_type = 'menu_item' AND mi.id = a.thing_id
LEFT JOIN staff ps ON (a.action IN ('staff.created', 'staff.pin_reset') AND ps.id = a.thing_id)
    OR (a.action = 'table.waiter_changed' AND ps.id = (a.details->'staff_id'->>'to')::uuid)
LEFT JOIN LATERAL (
    SELECT code FROM orders
    WHERE visit_id = coalesce(v.id, mv.id) AND state = 'confirmed'
    ORDER BY sent_at, id
    LIMIT 1
) vc ON true
WHERE a.at >= @from_at::timestamptz AND a.at < @to_at::timestamptz
  AND (sqlc.narg('branch_id')::uuid IS NULL OR a.branch_id = sqlc.narg('branch_id')::uuid)
  AND (a.action IN ('payment.moved', 'visit.closed_unpaid', 'menu_item.sold_out', 'table.waiter_changed',
                    'request.cleared', 'printed_receipt.cleared', 'order_item.cancelled',
                    'bank_accounts.replaced', 'staff.created', 'staff.pin_reset')
       OR (a.action = 'menu_item.updated' AND a.details ? 'sold_out'))
ORDER BY a.seq DESC;
