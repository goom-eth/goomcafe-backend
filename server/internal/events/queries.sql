-- name: TakeTurn :exec
-- Waits until no other transaction is writing an event, and holds the turn
-- until this transaction ends. Events therefore become visible in the order
-- of their numbers (docs/BACKEND-PLAN.md, section 3.3, rule 4).
SELECT pg_advisory_xact_lock(sqlc.arg(turn)::bigint);

-- name: Insert :exec
INSERT INTO events (at, kind, branch_id, table_id, visit_id, order_id, request_id,
                    waiters, all_waiters, guests, all_guests, waiter_kind)
VALUES (sqlc.arg(at), sqlc.arg(kind), sqlc.arg(branch_id), sqlc.narg(table_id),
        sqlc.narg(visit_id), sqlc.narg(order_id), sqlc.narg(request_id),
        sqlc.arg(waiters)::uuid[], sqlc.arg(all_waiters), sqlc.arg(guests)::uuid[],
        sqlc.arg(all_guests), sqlc.arg(waiter_kind));

-- name: Notify :exec
-- Tells the hub that there is something new. PostgreSQL delivers it when
-- the transaction commits, and never when it is undone.
SELECT pg_notify('goomcafe_events', '');

-- name: Newest :one
SELECT coalesce(max(id), 0)::bigint FROM events;

-- name: Oldest :one
SELECT coalesce(min(id), 0)::bigint FROM events;

-- name: Between :many
-- The events after one number and up to another, oldest first, with their
-- table's name for the waiter app.
SELECT e.id, e.at, e.kind, e.branch_id, e.table_id, e.visit_id, e.order_id, e.request_id,
       e.waiters, e.all_waiters, e.guests, e.all_guests, e.waiter_kind,
       coalesce(t.name, '')::text AS table_name
FROM events e
LEFT JOIN tables t ON t.id = e.table_id
WHERE e.id > sqlc.arg(after) AND e.id <= sqlc.arg(upto)
ORDER BY e.id
LIMIT sqlc.arg(max_rows);

-- name: DeleteBefore :execrows
DELETE FROM events WHERE at < sqlc.arg(before);
