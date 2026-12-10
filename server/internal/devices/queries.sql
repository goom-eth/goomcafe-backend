-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- name: GetStaffForUpdate :one
-- The person a code is for, or a phone joins as. Locked until the
-- transaction ends, so that he cannot be switched off or moved meanwhile.
SELECT id, branch_id, role, name, login, active
FROM staff
WHERE id = $1
FOR UPDATE;

-- --- Join codes ----------------------------------------------------------------

-- name: EndUnusedCodes :exec
-- A new code ends the person's earlier ones that were not used: they are
-- deleted. The audit log keeps that they were made.
DELETE FROM join_codes
WHERE staff_id = $1 AND used_at IS NULL;

-- name: CreateJoinCode :exec
INSERT INTO join_codes (branch_id, staff_id, code_hash, created_by, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: TakeJoinCode :one
-- A code that may still be used, locked until the transaction ends: of two
-- phones that send it at once, the second waits, and then finds nothing.
SELECT id, branch_id, staff_id
FROM join_codes
WHERE code_hash = sqlc.arg(code_hash)
  AND used_at IS NULL
  AND expires_at > sqlc.arg(now)
FOR UPDATE;

-- name: UseJoinCode :exec
UPDATE join_codes
SET used_at   = sqlc.arg(used_at),
    device_id = sqlc.arg(device_id)
WHERE id = sqlc.arg(id);

-- --- Phones --------------------------------------------------------------------

-- name: CreateDevice :one
INSERT INTO staff_devices (staff_id, secret_hash, label, created_at)
VALUES ($1, $2, $3, $4)
RETURNING id;

-- name: ListDevices :many
-- The phones of the people who work in the branch now, newest first. A
-- removed phone is not listed.
SELECT d.id, d.staff_id, d.label, d.created_at, d.last_seen_at
FROM staff_devices d
JOIN staff s ON s.id = d.staff_id
WHERE s.branch_id = $1
  AND d.removed_at IS NULL
ORDER BY d.created_at DESC, d.id;

-- name: GetDeviceForUpdate :one
-- A phone that is still joined, with the branch its person works in now.
SELECT d.id, d.staff_id, s.branch_id
FROM staff_devices d
JOIN staff s ON s.id = d.staff_id
WHERE d.id = $1
  AND d.removed_at IS NULL
FOR UPDATE OF d;

-- name: RemoveDevice :exec
UPDATE staff_devices
SET removed_at = sqlc.arg(removed_at),
    removed_by = sqlc.arg(removed_by)
WHERE id = sqlc.arg(id);
