-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- --- Phones --------------------------------------------------------------------

-- name: ListDevices :many
-- The phones of the people who work in the branch now, newest first. A
-- phone signed out or removed is not listed.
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
