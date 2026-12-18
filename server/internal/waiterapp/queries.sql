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
SELECT id, day_number, visit_id, source, state, sent_at, handled_at
FROM orders
WHERE table_id = sqlc.arg(table_id)::uuid
  AND (state = 'waiting' OR visit_id = sqlc.narg(visit_id)::uuid)
ORDER BY sent_at, id;

-- name: OrderLines :many
-- The lines of the orders, in their order. A line's name and price are as
-- they were when it was sent; its price includes its options. A line the
-- waiter took off before confirming (refused as "removed") is not on the
-- order for the app.
SELECT id, order_id, item_id, size_id, name, name_am, size_name, size_name_am, options, quantity, unit_price_cents, state,
       refused_reason, cancel_reason
FROM order_items
WHERE order_id = ANY(sqlc.arg(order_ids)::uuid[])
  AND (state <> 'refused' OR refused_reason <> 'removed')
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

-- name: Menu :many
-- The branch's menu that is switched on: its items that are switched on, in
-- categories that are switched on, in the order the menu shows them.
SELECT c.id AS category_id, c.name AS category_name, coalesce(c.name_am, '')::text AS category_name_am,
       i.id, i.name, coalesce(i.name_am, '')::text AS name_am, i.price_cents, i.sold_out
FROM menus m
JOIN menu_categories c ON c.menu_id = m.id AND c.active
JOIN menu_items i      ON i.category_id = c.id AND i.active
WHERE m.branch_id = @branch_id::uuid AND m.active
ORDER BY c.sort_order, c.name, c.id, i.sort_order, i.name, i.id;

-- name: MenuSizes :many
SELECT id, item_id, name, coalesce(name_am, '')::text AS name_am, price_cents
FROM item_sizes
WHERE active AND item_id = ANY (@item_ids::uuid[])
ORDER BY sort_order, name, id;
