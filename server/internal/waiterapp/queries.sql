-- name: Tables :many
-- The branch's tables that are switched on, by number: their area, their
-- waiter in the open shift, whether the caller helps at them, and their open
-- visit.
SELECT t.id, t.name, a.name AS area,
       w.id AS waiter_id, w.name AS waiter_name,
       (h.staff_id IS NOT NULL)::bool AS helping,
       v.id AS visit_id
FROM tables t
JOIN areas a ON a.id = t.area_id
LEFT JOIN shifts s ON s.branch_id = t.branch_id AND s.state = 'open'
LEFT JOIN shift_assignments sa ON sa.shift_id = s.id AND sa.table_id = t.id
LEFT JOIN staff w ON w.id = sa.staff_id
LEFT JOIN shift_helpers h ON h.shift_id = s.id AND h.table_id = t.id AND h.staff_id = sqlc.arg(staff_id)::uuid
LEFT JOIN table_visits v ON v.table_id = t.id AND v.state IN ('open', 'bill')
WHERE t.branch_id = sqlc.arg(branch_id)::uuid AND t.active
ORDER BY t.number;

-- name: OpenRequests :many
-- The branch's requests that have not ended, oldest first.
SELECT table_id, kind, taps, opened_at
FROM requests
WHERE branch_id = sqlc.arg(branch_id)::uuid AND state <> 'ended'
ORDER BY opened_at, id;

-- name: TableOrders :many
-- A table's orders that wait, and those of its open visit, oldest first.
SELECT id, visit_id, source, state, sent_at, handled_at
FROM orders
WHERE table_id = sqlc.arg(table_id)::uuid
  AND (state = 'waiting' OR visit_id = sqlc.narg(visit_id)::uuid)
ORDER BY sent_at, id;

-- name: OrderLines :many
-- The lines of the orders, in their order. A line's name and price are as
-- they were when it was sent; its price includes its options.
SELECT id, order_id, name, name_am, size_name, size_name_am, options, quantity, unit_price_cents, state
FROM order_items
WHERE order_id = ANY(sqlc.arg(order_ids)::uuid[])
ORDER BY order_id, position;

-- name: Alerts :many
-- The tables of the branch with a request in alert, the earliest first:
-- the third tap reached every waiter.
SELECT DISTINCT ON (r.table_id) r.table_id, t.name AS table_name,
       r.alert_at::timestamptz AS since, w.name AS waiter_name
FROM requests r
JOIN tables t ON t.id = r.table_id
LEFT JOIN shifts s ON s.branch_id = r.branch_id AND s.state = 'open'
LEFT JOIN shift_assignments sa ON sa.shift_id = s.id AND sa.table_id = r.table_id
LEFT JOIN staff w ON w.id = sa.staff_id
WHERE r.branch_id = sqlc.arg(branch_id)::uuid AND r.state = 'alert'
ORDER BY r.table_id, r.alert_at;

-- name: StaffNames :many
SELECT id, name FROM staff WHERE id = ANY(sqlc.arg(ids)::uuid[]);
