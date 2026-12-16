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
-- change, so that two changes of one table follow each other. It does not
-- hold up a row that only refers to the table.
SELECT id, branch_id FROM tables WHERE id = $1 FOR NO KEY UPDATE;

-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- name: EndAlert :one
-- An order's request stays open while the order waits: clearing it ends
-- its alert only.
UPDATE requests SET state = 'called_again'
WHERE id = $1 AND state = 'alert'
RETURNING *;

-- name: TableAlerts :many
-- A table's requests in alert, oldest first, locked.
SELECT * FROM requests WHERE table_id = $1 AND state = 'alert' ORDER BY opened_at, id FOR UPDATE;

-- name: TableWaiter :one
-- The table's waiter in the open shift.
SELECT st.id, st.name
FROM shift_assignments sa
JOIN shifts s ON s.id = sa.shift_id AND s.state = 'open'
JOIN staff st ON st.id = sa.staff_id
WHERE sa.table_id = $1;

-- name: OpenVisit :one
SELECT * FROM table_visits WHERE table_id = $1 AND state IN ('open', 'bill');

-- name: LiveOpenVisit :one
-- The table's open visit, as a guest's phone may join it: not one that
-- nothing happened in since idle_before (no order sent or handled, no tap,
-- no "bill please"). Such a visit is over for guests (the website's
-- handoff, A1): a phone with an old photo of the sticker must not read it.
SELECT v.* FROM table_visits v
WHERE v.table_id = @table_id AND v.state IN ('open', 'bill')
  AND visit_active_at(v.id) > @idle_before::timestamptz;

-- name: EndPhoneVisit :execrows
-- A phone stops seeing its visit two hours after it closed, or once nothing
-- happened in it for six hours (the website's handoff, A1). It is then in
-- no visit, as a phone that just opened the sticker.
UPDATE guest_devices d
SET visit_id = NULL
FROM table_visits v
WHERE d.id = @id AND v.id = d.visit_id
  AND ((v.closed_at IS NOT NULL AND v.closed_at <= @closed_before::timestamptz)
    OR (v.closed_at IS NULL AND visit_active_at(v.id) <= @idle_before::timestamptz));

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

-- name: MarkBackOnMenu :one
-- A waiter marks an item sold out no longer.
UPDATE menu_items SET sold_out = false
WHERE id = $1 AND sold_out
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

-- name: AddItem :one
INSERT INTO order_items (order_id, position, item_id, size_id, name, name_am, size_name, size_name_am,
                         options, quantity, unit_price_cents, note, state)
VALUES (@order_id, @position, @item_id, sqlc.narg(size_id), @name, sqlc.narg(name_am),
        sqlc.narg(size_name), sqlc.narg(size_name_am), @options, @quantity, @unit_price_cents,
        sqlc.narg(note), @state)
RETURNING id;

-- name: GetOrder :one
SELECT * FROM orders WHERE id = $1;

-- name: LockOrder :one
SELECT * FROM orders WHERE id = $1 FOR UPDATE;

-- name: LockWaitingOrders :many
SELECT * FROM orders WHERE table_id = $1 AND state = 'waiting' ORDER BY sent_at, id FOR UPDATE;

-- name: RefuseItem :exec
UPDATE order_items SET state = 'refused', refused_reason = @reason::text
WHERE id = @id AND state = 'waiting';

-- name: ConfirmItems :many
-- The lines it confirmed: the stock follows them.
UPDATE order_items SET state = 'confirmed'
WHERE order_id = $1 AND state = 'waiting'
RETURNING id;

-- name: HandleOrder :one
-- The database decides who is first (rule 5): only a waiting order changes.
UPDATE orders
SET state = @state, visit_id = sqlc.narg(visit_id), handled_by = @handled_by::uuid, handled_at = @now::timestamptz
WHERE id = @id AND state = 'waiting'
RETURNING *;

-- name: ItemTable :one
-- The table and branch of an item's order, read before the table is
-- locked: a manager's cancel locks the table, then the item.
SELECT o.table_id, o.branch_id
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE i.id = $1;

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
-- visit. A phone in no visit also sees every order of the table that is in
-- none (waiting, or refused there), so that all phones at a table see the
-- same orders before a waiter confirms (the website's handoff, C5). Orders
-- in no visit count only since the table's last visit closed, and for six
-- hours at most (A1).
SELECT * FROM orders o
WHERE o.visit_id = sqlc.narg(visit_id)
   OR (o.visit_id IS NULL
       AND (o.guest_device_id = @guest_device_id::uuid
            OR (sqlc.narg(visit_id)::uuid IS NULL AND o.table_id = @table_id AND o.source = 'guest'))
       AND o.sent_at > greatest(@since::timestamptz,
                                (SELECT max(v.closed_at) FROM table_visits v WHERE v.table_id = o.table_id)))
ORDER BY o.sent_at, o.id;

-- name: TogetherOrders :many
-- When a visit pays with other tables, the orders of those tables' visits:
-- the group that was not undone. Oldest first.
SELECT o.* FROM orders o
WHERE o.visit_id IN (
    SELECT other.visit_id FROM pay_group_visits mine
    JOIN pay_groups g ON g.id = mine.pay_group_id AND g.state <> 'undone'
    JOIN pay_group_visits other ON other.pay_group_id = g.id AND other.visit_id <> mine.visit_id
    WHERE mine.visit_id = @visit_id::uuid)
ORDER BY o.sent_at, o.id;

-- name: OrderItems :many
SELECT * FROM order_items WHERE order_id = ANY (@ids::uuid[]) ORDER BY order_id, position;

-- name: LockLine :one
-- A line of an order, locked: the waiter app changes how many of it.
SELECT * FROM order_items WHERE id = $1 FOR UPDATE;

-- name: SetQuantity :exec
UPDATE order_items SET quantity = @quantity::integer WHERE id = @id;

-- name: TakeLineOff :exec
-- A line not confirmed yet, taken off before it was: refused, as "removed"
-- (a correction, not a refusal; contract 0.20.0).
UPDATE order_items SET state = 'refused', refused_reason = 'removed'
WHERE id = $1 AND state = 'waiting';

-- name: KeepHandledRequest :exec
-- The Idempotency-Key the waiter app confirmed or refused the order with.
UPDATE orders SET handled_request = @request::uuid WHERE id = @id;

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
-- A phone's part of them: those of its visit; before the table has one,
-- its calls and "bill please", and the requests of the orders every phone
-- there sees (point 15, and the website's handoff, C5).
SELECT r.* FROM requests r
WHERE r.table_id = @table_id AND r.state <> 'ended'
  AND r.visit_id IS NOT DISTINCT FROM sqlc.narg(visit_id)
ORDER BY r.opened_at, r.id;

-- name: WaitingPhones :many
-- The phones at a table in no visit that may still send. Before the table
-- has a visit, they share its calls and "bill please".
SELECT d.id FROM guest_devices d
JOIN tables t ON t.id = d.table_id AND t.sticker_code = d.sticker_code
WHERE d.table_id = @table_id AND d.visit_id IS NULL AND d.seen_at > @since
ORDER BY d.id;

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

-- --- Who serves which table (GOO-32) ------------------------------------------

-- name: OpenShift :one
SELECT id FROM shifts WHERE branch_id = $1 AND state = 'open';

-- name: TableHelpers :many
-- The waiters who help at a table in the open shift. A waiter switched off
-- or moved to another branch helps no more.
SELECT h.staff_id
FROM shift_helpers h
JOIN shifts s ON s.id = h.shift_id AND s.state = 'open'
JOIN staff st ON st.id = h.staff_id AND st.active AND st.branch_id = h.branch_id
WHERE h.table_id = $1
ORDER BY h.staff_id;

-- name: AddHelper :execrows
INSERT INTO shift_helpers (shift_id, branch_id, table_id, staff_id)
VALUES (@shift_id, @branch_id, @table_id, @staff_id)
ON CONFLICT DO NOTHING;

-- name: RemoveHelper :execrows
DELETE FROM shift_helpers h
USING shifts s
WHERE s.id = h.shift_id AND s.state = 'open'
  AND h.table_id = @table_id AND h.staff_id = @staff_id;

-- name: RouteRequests :many
-- The open requests of a branch follow their table's waiter now.
UPDATE requests r
SET waiter_id = (SELECT sa.staff_id
                 FROM shift_assignments sa
                 JOIN shifts s ON s.id = sa.shift_id AND s.state = 'open'
                 WHERE sa.table_id = r.table_id)
WHERE r.branch_id = @branch_id AND r.state <> 'ended'
  AND r.waiter_id IS DISTINCT FROM (SELECT sa.staff_id
                                    FROM shift_assignments sa
                                    JOIN shifts s ON s.id = sa.shift_id AND s.state = 'open'
                                    WHERE sa.table_id = r.table_id)
RETURNING r.id;

-- name: BranchTables :many
-- Every table of a branch that is switched on, with what a list shows of
-- it, ordered by number.
SELECT t.id, t.number, t.area_id,
       sa.staff_id AS waiter_id,
       v.id        AS visit_id,
       v.state     AS visit_state,
       (SELECT count(*) FROM orders o WHERE o.table_id = t.id AND o.state = 'waiting')::int AS waiting_orders,
       (SELECT count(*) FROM requests r WHERE r.table_id = t.id AND r.state <> 'ended')::int AS open_requests,
       EXISTS (SELECT 1 FROM requests r WHERE r.table_id = t.id AND r.state = 'alert') AS alert
FROM tables t
LEFT JOIN shifts s            ON s.branch_id = t.branch_id AND s.state = 'open'
LEFT JOIN shift_assignments sa ON sa.shift_id = s.id AND sa.table_id = t.id
LEFT JOIN table_visits v      ON v.table_id = t.id AND v.state IN ('open', 'bill')
WHERE t.branch_id = $1 AND t.active
ORDER BY t.number;

-- name: BranchHelpers :many
SELECT h.table_id, h.staff_id
FROM shift_helpers h
JOIN shifts s ON s.id = h.shift_id AND s.state = 'open'
JOIN staff st ON st.id = h.staff_id AND st.active AND st.branch_id = h.branch_id
WHERE h.branch_id = $1
ORDER BY h.table_id, h.staff_id;

-- name: BranchWaiters :many
-- Every waiter of a branch who is switched on, ordered by name.
SELECT id, name FROM staff
WHERE branch_id = @branch_id::uuid AND role = 'waiter' AND active
ORDER BY name, id;

-- name: BranchRequests :many
-- Every open request of a branch, oldest first.
SELECT * FROM requests WHERE branch_id = $1 AND state <> 'ended' ORDER BY opened_at, id;

-- --- Calls, the bill and requests (GOO-32) ---------------------------------------

-- name: OpenRequest :one
-- The table's open call, or "bill please": the next tap is a tap on it.
SELECT * FROM requests
WHERE table_id = @table_id AND kind = @kind AND state <> 'ended'
FOR UPDATE;

-- name: Tap :one
-- Another tap: the second reminds the waiter, the third reaches every
-- waiter.
UPDATE requests
SET taps        = taps + 1,
    last_tap_at = @now,
    state       = CASE WHEN taps + 1 >= 3 THEN 'alert' ELSE 'called_again' END,
    reminded_at = coalesce(reminded_at, @now),
    alert_at    = CASE WHEN taps + 1 >= 3 THEN coalesce(alert_at, @now) ELSE alert_at END
WHERE id = @id
RETURNING *;

-- name: LockRequest :one
SELECT * FROM requests WHERE id = $1 FOR UPDATE;

-- name: LockOrderRequest :one
SELECT * FROM requests WHERE order_id = @order_id::uuid FOR UPDATE;

-- --- The quiet end (GOO-63, point 14) -----------------------------------------

-- name: EndQuietRequests :many
-- A call or "bill please" nobody tapped again counts as handled.
UPDATE requests
SET state = 'ended', ended_at = @now::timestamptz, end_reason = 'quiet'
WHERE state <> 'ended' AND kind <> 'order'
  AND last_tap_at <= CASE WHEN kind = 'bill' THEN @bill_before::timestamptz ELSE @before::timestamptz END
RETURNING *;

-- name: EndQuietAlerts :many
-- An order's request stays while its order waits: its alert ends only.
UPDATE requests SET state = 'called_again'
WHERE kind = 'order' AND state = 'alert' AND last_tap_at <= @before::timestamptz
RETURNING *;

-- name: EndRequest :one
UPDATE requests
SET state = 'ended', ended_at = @now::timestamptz, end_reason = @end_reason::text, ended_by = sqlc.narg(ended_by)
WHERE id = @id AND state <> 'ended'
RETURNING *;

-- name: AskForBill :one
-- The visit moves to the bill stage. Asking again changes nothing.
UPDATE table_visits
SET state = 'bill', bill_asked_at = coalesce(bill_asked_at, @now::timestamptz)
WHERE id = @id AND state IN ('open', 'bill')
RETURNING *;

-- --- Paying (package payments, through Settle) ---------------------------------

-- name: SettleVisit :one
UPDATE table_visits
SET state = 'settled', closed_at = @now::timestamptz, closed_by = @by::uuid
WHERE id = @id AND state IN ('open', 'bill')
RETURNING *;

-- name: CloseVisitUnpaid :one
UPDATE table_visits
SET state = 'closed_unpaid', closed_at = @now::timestamptz, closed_by = @by::uuid
WHERE id = @id AND state IN ('open', 'bill')
RETURNING *;

-- name: ReopenVisit :one
-- A settled visit that owes again, at the bill stage.
UPDATE table_visits
SET state = 'bill', closed_at = NULL, closed_by = NULL, bill_asked_at = coalesce(bill_asked_at, @now::timestamptz)
WHERE id = @id AND state = 'settled'
RETURNING *;

-- name: EndVisitRequests :many
-- A closed visit's call and "bill please" end: settled, or cleared by the
-- manager who closed it unpaid. Its orders that wait keep their requests:
-- confirming one opens the table's next visit.
UPDATE requests
SET state = 'ended', ended_at = @now::timestamptz, end_reason = @reason::text, ended_by = @ended_by::uuid
WHERE visit_id = @visit_id::uuid AND kind IN ('call', 'bill') AND state <> 'ended'
RETURNING id;

-- --- Moving guests to another table (GOO-169) --------------------------------

-- name: LockTablesToMove :many
-- The two tables of a move, locked in the order of their IDs, so that two
-- moves between the same tables wait for each other.
SELECT id, branch_id, number, active, sticker_code
FROM tables
WHERE id = ANY (@ids::uuid[])
ORDER BY id
FOR NO KEY UPDATE;

-- name: TableIsFree :one
-- Nothing of guests is at the table: no open visit, no order that waits,
-- no request open.
SELECT (NOT EXISTS (SELECT 1 FROM table_visits v WHERE v.table_id = @id::uuid AND v.state IN ('open', 'bill'))
    AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.table_id = @id::uuid AND o.state = 'waiting')
    AND NOT EXISTS (SELECT 1 FROM requests r WHERE r.table_id = @id::uuid AND r.state <> 'ended'))::bool AS free;

-- name: VisitPaysTogether :one
SELECT EXISTS (SELECT 1
               FROM pay_group_visits gv
               JOIN pay_groups g ON g.id = gv.pay_group_id
               WHERE gv.visit_id = $1 AND g.state = 'open')::bool AS together;

-- name: MoveVisit :exec
UPDATE table_visits SET table_id = @to_table::uuid WHERE id = @id;

-- name: MoveOrders :exec
-- The orders of the visit, and the table's orders that wait.
UPDATE orders SET table_id = @to_table::uuid
WHERE table_id = @from_table::uuid AND (state = 'waiting' OR visit_id = sqlc.narg(visit_id)::uuid);

-- name: MoveRequests :exec
-- The table's open requests: its calls, its "bill please", its orders that
-- wait, and an alert to every waiter.
UPDATE requests SET table_id = @to_table::uuid WHERE table_id = @from_table::uuid AND state <> 'ended';

-- name: MoveGuestPhones :exec
-- The phones that see the visit, and those that opened the table's sticker
-- and see none yet, follow the guests: with the new table's sticker code,
-- so that they keep working there.
UPDATE guest_devices SET table_id = @to_table::uuid, sticker_code = @sticker_code
WHERE table_id = @from_table::uuid AND (visit_id IS NULL OR visit_id = sqlc.narg(visit_id)::uuid);

-- name: PaysTogether :one
-- Whether the visit pays with an open pay group (the staff pages' move of
-- items refuses it).
SELECT EXISTS (
    SELECT 1 FROM pay_group_visits gv
    JOIN pay_groups g ON g.id = gv.pay_group_id
    WHERE gv.visit_id = $1 AND g.state = 'open')::bool;

-- name: ShownLines :many
-- An order's lines as the staff pages show them, in order: those not
-- refused or cancelled. The pages name a line by its place in this list.
SELECT * FROM order_items
WHERE order_id = $1 AND state IN ('waiting', 'confirmed')
ORDER BY position;

-- name: AddMovedOrder :one
-- Items moved from another table: a confirmed order with the code, the
-- waiter's confirmation and the prices of the one they come from.
INSERT INTO orders (branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at, code)
VALUES (@branch_id, @table_id, @visit_id::uuid, 'waiter', @client_id, @sent_by::uuid, 'confirmed', @now,
        sqlc.narg(handled_by)::uuid, @now, @code)
RETURNING *;

-- --- The table's shared basket (the website's handoff, C3) ------------------

-- name: ForgetOldBasketLines :exec
-- Deletes what no phone sees any more: every line of a basket nobody
-- changed since idle_before, and the lines picked before the table's visit
-- closed.
DELETE FROM basket_lines l
USING table_baskets b
WHERE b.table_id = l.table_id AND l.table_id = @table_id
  AND (b.touched_at <= @idle_before::timestamptz
       OR l.added_at <= (SELECT max(v.closed_at) FROM table_visits v WHERE v.table_id = @table_id));

-- name: BasketVersion :one
SELECT version FROM table_baskets WHERE table_id = $1;

-- name: BasketLines :many
-- The lines every phone at the table sees, oldest first.
SELECT l.* FROM basket_lines l
JOIN table_baskets b ON b.table_id = l.table_id
WHERE l.table_id = @table_id AND b.touched_at > @idle_before::timestamptz
  AND l.added_at > coalesce((SELECT max(v.closed_at) FROM table_visits v WHERE v.table_id = @table_id), '-infinity')
ORDER BY l.seq;

-- name: TouchBasket :one
-- A change: the basket's version goes up. Makes the basket the first time.
INSERT INTO table_baskets (table_id, branch_id, version, touched_at)
VALUES (@table_id, @branch_id, 1, @now)
ON CONFLICT (table_id) DO UPDATE SET version = table_baskets.version + 1, touched_at = @now
RETURNING version;

-- name: SameBasketLine :one
-- The line of the same dish, size, options and note, if the basket has it.
SELECT * FROM basket_lines
WHERE table_id = @table_id AND item_id = @item_id
  AND size_id IS NOT DISTINCT FROM sqlc.narg(size_id)::uuid
  AND option_ids = @option_ids::uuid[]
  AND note IS NOT DISTINCT FROM sqlc.narg(note)::text
FOR UPDATE;

-- name: AddBasketLine :exec
INSERT INTO basket_lines (table_id, item_id, size_id, option_ids, note, quantity, name, name_am,
                          size_name, size_name_am, options, unit_price_cents, added_by, added_at)
VALUES (@table_id, @item_id, sqlc.narg(size_id), @option_ids::uuid[], sqlc.narg(note), @quantity, @name,
        sqlc.narg(name_am), sqlc.narg(size_name), sqlc.narg(size_name_am), @options, @unit_price_cents,
        @added_by, @added_at);

-- name: SetBasketQuantity :execrows
UPDATE basket_lines SET quantity = @quantity WHERE id = @id AND table_id = @table_id;

-- name: RemoveBasketLine :execrows
DELETE FROM basket_lines WHERE id = @id AND table_id = @table_id;

-- name: EmptyBasket :exec
DELETE FROM basket_lines WHERE table_id = $1;

-- name: TablePhones :many
-- Every phone at a table that may still act there: those its basket's
-- changes are told to.
SELECT d.id FROM guest_devices d
JOIN tables t ON t.id = d.table_id AND t.sticker_code = d.sticker_code
WHERE d.table_id = @table_id AND d.seen_at > @since
ORDER BY d.id;
