-- --- Guest phones ------------------------------------------------------------

-- name: TableBySticker :one
-- The table a sticker opens: only while the table, its area and its branch
-- are switched on.
SELECT t.id, t.branch_id
FROM tables t
JOIN areas a    ON a.id = t.area_id
JOIN branches b ON b.id = t.branch_id
WHERE t.sticker_code = $1
  AND t.active AND a.active AND b.active;

-- name: ReattachPhone :one
-- A phone whose code still holds keeps it, and is attached again.
UPDATE guest_devices
SET branch_id    = @branch_id,
    table_id     = @table_id,
    sticker_code = @sticker_code,
    visit_id     = sqlc.narg(visit_id),
    seen_at      = @now
WHERE code_hash = @code_hash AND seen_at > @since
RETURNING id;

-- name: AddPhone :one
INSERT INTO guest_devices (code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
VALUES (@code_hash, @branch_id, @table_id, @sticker_code, sqlc.narg(visit_id), @now)
RETURNING id;

-- name: PhoneByCode :one
-- The phone of a code that still holds, while its table still has the
-- sticker it opened.
SELECT d.id, d.branch_id, d.table_id
FROM guest_devices d
JOIN tables t ON t.id = d.table_id AND t.sticker_code = d.sticker_code
WHERE d.code_hash = $1 AND d.seen_at > @since;

-- name: GetPhone :one
SELECT d.id, d.branch_id, d.table_id, d.visit_id,
       t.number, a.name AS area_name, a.name_am AS area_name_am
FROM guest_devices d
JOIN tables t ON t.id = d.table_id
JOIN areas a  ON a.id = t.area_id
WHERE d.id = $1;

-- name: AttachPhoneToVisit :exec
-- A phone with no visit is attached to the one its order joins (point 15).
UPDATE guest_devices
SET visit_id = @visit_id::uuid
WHERE id = @id AND visit_id IS NULL AND table_id = @table_id;

-- name: VisitPhones :many
SELECT id FROM guest_devices WHERE visit_id = @visit_id::uuid ORDER BY id;

-- --- Tables and visits -------------------------------------------------------

-- name: GetTable :one
SELECT id, branch_id, number, area_id FROM tables WHERE id = $1;

-- name: LockTable :one
-- Taken before a table's visit is opened or its orders are read for a
-- change, so that two changes of one table follow each other.
SELECT id, branch_id FROM tables WHERE id = $1 FOR UPDATE;

-- name: TableWaiter :one
-- The table's waiter in the open shift.
SELECT st.id, st.name
FROM shift_assignments sa
JOIN shifts s ON s.id = sa.shift_id AND s.state = 'open'
JOIN staff st ON st.id = sa.staff_id
WHERE sa.table_id = $1;

-- name: OpenVisit :one
SELECT * FROM table_visits WHERE table_id = $1 AND state IN ('open', 'bill');

-- name: GetVisit :one
SELECT * FROM table_visits WHERE id = $1;

-- name: AddVisit :one
INSERT INTO table_visits (branch_id, table_id, opened_at, opened_by)
VALUES (@branch_id, @table_id, @now, @opened_by)
RETURNING *;

-- --- The menu, as an order reads it -----------------------------------------

-- name: MenuItems :many
-- The items a guest may order: switched on, in a category switched on, on
-- the branch's menu that is switched on.
SELECT i.id, i.name, i.name_am, i.price_cents, i.sold_out,
       EXISTS (SELECT 1 FROM item_sizes s WHERE s.item_id = i.id AND s.active) AS has_sizes
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
JOIN menus m           ON m.id = i.menu_id
WHERE m.branch_id = @branch_id::uuid AND m.active AND c.active AND i.active
  AND i.id = ANY (@ids::uuid[]);

-- name: MenuSizes :many
SELECT id, item_id, name, name_am, price_cents
FROM item_sizes
WHERE active AND id = ANY (@ids::uuid[]);

-- name: MenuOptions :many
SELECT id, item_id, name, name_am, extra_price_cents
FROM item_options
WHERE active AND id = ANY (@ids::uuid[]);

-- name: MarkSoldOut :one
-- Point 13: an item refused as sold out is marked sold out on the menu.
UPDATE menu_items SET sold_out = true
WHERE id = $1 AND NOT sold_out
RETURNING id;

-- --- Orders -----------------------------------------------------------------

-- name: GuestOrderByClient :one
SELECT * FROM orders WHERE source = 'guest' AND guest_device_id = @guest_device_id::uuid AND client_id = @client_id;

-- name: WaiterOrderByClient :one
SELECT * FROM orders WHERE source = 'waiter' AND sent_by = @sent_by::uuid AND client_id = @client_id;

-- name: AddGuestOrder :one
-- The same client ID from the same phone is one order (rule 6).
INSERT INTO orders (branch_id, table_id, visit_id, source, client_id, guest_device_id, state, sent_at)
VALUES (@branch_id, @table_id, sqlc.narg(visit_id), 'guest', @client_id, @guest_device_id::uuid, 'waiting', @now)
ON CONFLICT (guest_device_id, client_id) WHERE source = 'guest' DO NOTHING
RETURNING *;

-- name: AddWaiterOrder :one
-- An order by mouth is confirmed at once, by the waiter who adds it.
INSERT INTO orders (branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
VALUES (@branch_id, @table_id, @visit_id::uuid, 'waiter', @client_id, @sent_by::uuid, 'confirmed', @now, @sent_by::uuid, @now)
ON CONFLICT (sent_by, client_id) WHERE source = 'waiter' DO NOTHING
RETURNING *;

-- name: AddItem :exec
INSERT INTO order_items (order_id, position, item_id, size_id, name, name_am, size_name, size_name_am,
                         options, quantity, unit_price_cents, note, state)
VALUES (@order_id, @position, @item_id, sqlc.narg(size_id), @name, sqlc.narg(name_am),
        sqlc.narg(size_name), sqlc.narg(size_name_am), @options, @quantity, @unit_price_cents,
        sqlc.narg(note), @state);

-- name: GetOrder :one
SELECT * FROM orders WHERE id = $1;

-- name: LockOrder :one
SELECT * FROM orders WHERE id = $1 FOR UPDATE;

-- name: LockWaitingOrders :many
SELECT * FROM orders WHERE table_id = $1 AND state = 'waiting' ORDER BY sent_at, id FOR UPDATE;

-- name: RefuseItem :exec
UPDATE order_items SET state = 'refused', refused_reason = @reason::text
WHERE id = @id AND state = 'waiting';

-- name: ConfirmItems :exec
UPDATE order_items SET state = 'confirmed'
WHERE order_id = $1 AND state = 'waiting';

-- name: HandleOrder :one
-- The database decides who is first (rule 5): only a waiting order changes.
UPDATE orders
SET state = @state, visit_id = sqlc.narg(visit_id), handled_by = @handled_by::uuid, handled_at = @now::timestamptz
WHERE id = @id AND state = 'waiting'
RETURNING *;

-- name: LockItem :one
SELECT i.id, i.order_id, i.state, o.branch_id
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE i.id = $1
FOR UPDATE OF i;

-- name: CancelItem :exec
UPDATE order_items
SET state = 'cancelled', cancelled_by = @cancelled_by::uuid, cancelled_at = @now::timestamptz, cancel_reason = @reason::text
WHERE id = @id AND state = 'confirmed';

-- name: TableOrders :many
-- The orders that wait at a table, and every order of its open visit.
SELECT * FROM orders
WHERE table_id = @table_id AND (state = 'waiting' OR visit_id = sqlc.narg(visit_id))
ORDER BY sent_at, id;

-- name: PhoneOrders :many
-- What a phone shows: the orders of its visit, and its own that are in no
-- visit.
SELECT * FROM orders
WHERE visit_id = sqlc.narg(visit_id)
   OR (guest_device_id = @guest_device_id::uuid AND visit_id IS NULL)
ORDER BY sent_at, id;

-- name: OrderItems :many
SELECT * FROM order_items WHERE order_id = ANY (@ids::uuid[]) ORDER BY order_id, position;

-- --- Requests ---------------------------------------------------------------

-- name: AddRequest :one
INSERT INTO requests (branch_id, table_id, visit_id, kind, order_id, waiter_id, opened_at, last_tap_at)
VALUES (@branch_id, @table_id, sqlc.narg(visit_id), @kind, sqlc.narg(order_id), sqlc.narg(waiter_id), @now, @now)
RETURNING *;

-- name: EndOrderRequest :one
-- An order's request ends when the order is confirmed or refused.
UPDATE requests
SET state = 'ended', ended_at = @now::timestamptz, end_reason = 'confirmed', ended_by = @ended_by::uuid
WHERE order_id = @order_id::uuid AND state <> 'ended'
RETURNING id;

-- name: TableRequests :many
-- The table's open requests, oldest first.
SELECT * FROM requests WHERE table_id = $1 AND state <> 'ended' ORDER BY opened_at, id;

-- name: PhoneRequests :many
-- A phone's part of them: those of its visit, or with no visit before the
-- table has one (point 15).
SELECT * FROM requests
WHERE table_id = @table_id AND state <> 'ended'
  AND visit_id IS NOT DISTINCT FROM sqlc.narg(visit_id)
ORDER BY opened_at, id;

-- name: RequestsJoinVisit :exec
-- A visit takes in the table's requests that were made before it opened.
UPDATE requests SET visit_id = @visit_id::uuid
WHERE table_id = @table_id AND visit_id IS NULL AND state <> 'ended';

-- name: OrdersJoinVisit :exec
-- And the orders that wait there, so that every phone of the visit sees
-- them.
UPDATE orders SET visit_id = @visit_id::uuid
WHERE table_id = @table_id AND visit_id IS NULL AND state = 'waiting';

-- name: PhonesJoinVisit :exec
-- And the phones that sent them (point 15).
UPDATE guest_devices d SET visit_id = @visit_id::uuid
WHERE d.table_id = @table_id AND d.visit_id IS NULL
  AND EXISTS (SELECT 1 FROM orders o
              WHERE o.guest_device_id = d.id AND o.table_id = d.table_id AND o.state = 'waiting');
