-- --- A person's setting and phone -------------------------------------------------

-- name: GetSetting :one
SELECT setting FROM buzz_settings WHERE staff_id = $1;

-- name: SetSetting :exec
INSERT INTO buzz_settings (staff_id, setting) VALUES (@staff_id, @setting)
ON CONFLICT (staff_id) DO UPDATE SET setting = excluded.setting;

-- name: SetOnShift :exec
-- "Ready for my shift", kept with the person.
UPDATE staff SET on_shift = @on_shift WHERE id = @id;

-- name: SetPushToken :execrows
-- The phone of the login keeps its token, if the phone is still joined.
UPDATE staff_devices SET push_token = @token::text, push_clears = @clears
WHERE id = @device_id AND staff_id = @staff_id AND removed_at IS NULL;

-- name: ForgetPushToken :exec
-- A token belongs to one app on one phone: when a phone joined again, its
-- old row gives the token up.
UPDATE staff_devices SET push_token = NULL
WHERE push_token = @token::text AND id <> @device_id;

-- name: DropPushToken :exec
-- Google no longer knows the token (the relay's 410): no phone keeps it.
UPDATE staff_devices SET push_token = NULL WHERE push_token = @token::text;

-- --- Reading the events ------------------------------------------------------------------

-- name: LockCursor :one
-- Taken first: two servers never read the same events.
SELECT last_event_id FROM buzz_cursor FOR UPDATE;

-- name: MoveCursor :exec
UPDATE buzz_cursor SET last_event_id = @last_event_id;

-- name: EventsAfter :many
-- The events after the cursor, in order, with what deciding a buzz needs:
-- the table's number, and the request's kind and waiter now.
SELECT e.id, e.kind, e.at, e.branch_id, e.visit_id, e.request_id, e.table_id, e.waiter_kind,
       t.number    AS table_number,
       r.kind      AS request_kind,
       r.waiter_id AS waiter_id
FROM events e
LEFT JOIN tables t   ON t.id = e.table_id
LEFT JOIN requests r ON r.id = e.request_id
WHERE e.id > @after
ORDER BY e.id
LIMIT @max;

-- name: BranchWaiters :many
-- The waiters a request of every waiter buzzes, with their settings: those
-- of the open shift, who have a table in it or help at one; every waiter of
-- the branch switched on when no shift is open. Only those ready for their
-- shift: off, nothing buzzes them.
SELECT st.id, coalesce(bs.setting, 'important')::text AS setting
FROM staff st
LEFT JOIN buzz_settings bs ON bs.staff_id = st.id
WHERE st.branch_id = @branch_id::uuid AND st.role = 'waiter' AND st.active AND st.on_shift
  AND (NOT EXISTS (SELECT 1 FROM shifts s WHERE s.branch_id = st.branch_id AND s.state = 'open')
       OR EXISTS (SELECT 1 FROM shift_assignments sa JOIN shifts s ON s.id = sa.shift_id AND s.state = 'open'
                  WHERE sa.staff_id = st.id)
       OR EXISTS (SELECT 1 FROM shift_helpers h JOIN shifts s ON s.id = h.shift_id AND s.state = 'open'
                  WHERE h.staff_id = st.id))
ORDER BY st.id;

-- name: WaiterSetting :one
-- A waiter's setting, if they are still switched on and ready for their
-- shift.
SELECT st.id, coalesce(bs.setting, 'important')::text AS setting
FROM staff st
LEFT JOIN buzz_settings bs ON bs.staff_id = st.id
WHERE st.id = $1 AND st.active AND st.on_shift;

-- name: AddBuzz :exec
INSERT INTO buzzes (staff_id, event_id, text, at, request_id, table_id, kind)
VALUES (@staff_id, @event_id, @text, @at, sqlc.narg(request_id), sqlc.narg(table_id), @kind);

-- --- Sending ----------------------------------------------------------------------------------

-- name: WaitingBuzzes :many
-- The buzzes not sent yet, by person, with when the person's last one was
-- sent (the epoch, for never). A second server skips what the first is
-- sending. With each, what the app needs to show it as its open line would:
-- the event's number and the app's kind of it, and its table.
SELECT b.id, b.staff_id, b.text, b.at, b.event_id,
       coalesce((SELECT max(s.sent_at) FROM buzzes s WHERE s.staff_id = b.staff_id AND s.outcome IN ('sent', 'failed')),
                'epoch')::timestamptz AS last_sent,
       e.waiter_kind, e.table_id, t.name AS table_name,
       coalesce(r.state = 'ended', false)::boolean AS done
FROM buzzes b
LEFT JOIN events e   ON e.id = b.event_id
LEFT JOIN tables t   ON t.id = e.table_id
LEFT JOIN requests r ON r.id = b.request_id
WHERE b.sent_at IS NULL
ORDER BY b.staff_id, b.id
FOR UPDATE OF b SKIP LOCKED;

-- name: DoneBuzzes :many
-- The buzzes on a phone whose request is over since: handled, confirmed or
-- settled. Each is told to its phone once.
SELECT b.id, b.staff_id, b.table_id::uuid AS table_id, t.name AS table_name
FROM buzzes b
JOIN requests r ON r.id = b.request_id AND r.state = 'ended'
JOIN tables t   ON t.id = b.table_id
WHERE b.outcome = 'sent' AND b.cleared_at IS NULL
ORDER BY b.staff_id, b.table_id, b.id
FOR UPDATE OF b SKIP LOCKED;

-- name: StillWaiting :one
-- What else the person was buzzed for at the table and is not over: the last
-- one's kind.
SELECT b.kind::text AS kind
FROM buzzes b
JOIN requests r ON r.id = b.request_id AND r.state <> 'ended'
WHERE b.staff_id = @staff_id AND b.table_id = @table_id::uuid AND b.outcome = 'sent' AND b.cleared_at IS NULL
ORDER BY b.id DESC
LIMIT 1;

-- name: Cleared :exec
UPDATE buzzes SET cleared_at = @at::timestamptz WHERE id = ANY (@ids::bigint[]);

-- name: PushToken :one
-- The token a person's buzzes go to: the phone they last logged in from,
-- if it is still joined and gave one; and whether its app takes a buzz away
-- when it is told that it is done.
SELECT push_token::text AS token, push_clears AS clears FROM staff_devices
WHERE staff_id = $1 AND removed_at IS NULL AND push_token IS NOT NULL
ORDER BY last_seen_at DESC NULLS LAST, created_at DESC
LIMIT 1;

-- name: Done :exec
UPDATE buzzes SET sent_at = @sent_at::timestamptz, outcome = @outcome::text WHERE id = ANY (@ids::bigint[]);

-- name: DeleteOld :execrows
DELETE FROM buzzes WHERE at < @before AND sent_at IS NOT NULL;
