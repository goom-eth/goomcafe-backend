-- name: GetBranchState :one
-- Whether a branch exists, and whether it is switched on. The row is
-- locked against a change until the transaction ends, so that a branch
-- cannot be switched off between the check and the move into it. A deleted
-- branch is none.
SELECT active
FROM branches
WHERE id = $1 AND deleted_at IS NULL
FOR SHARE;

-- name: ListStaff :many
-- The managers and waiters of a branch, switched off or not, by name; not
-- those deleted.
SELECT id, branch_id, role, name, login, active
FROM staff
WHERE branch_id = sqlc.arg(branch_id)::uuid AND deleted_at IS NULL
ORDER BY lower(name), id;

-- name: GetStaffForUpdate :one
-- One person, locked until the transaction ends.
SELECT id, branch_id, role, name, login, active
FROM staff
WHERE id = $1 AND deleted_at IS NULL
FOR UPDATE;

-- name: StaffHasHistory :one
-- Whether anything names the person: something they did, or took part in.
SELECT (EXISTS (SELECT 1 FROM audit_log WHERE staff_id = @id::uuid)
     OR EXISTS (SELECT 1 FROM orders WHERE sent_by = @id::uuid OR handled_by = @id::uuid)
     OR EXISTS (SELECT 1 FROM table_visits WHERE opened_by = @id::uuid OR closed_by = @id::uuid)
     OR EXISTS (SELECT 1 FROM requests WHERE waiter_id = @id::uuid OR ended_by = @id::uuid)
     OR EXISTS (SELECT 1 FROM payments WHERE taken_by = @id::uuid OR moved_by = @id::uuid))::boolean AS found;

-- name: DeleteStaff :exec
-- Gone from every list, for good. The row stays for the orders, payments and
-- reports that name the person; their code is free again.
UPDATE staff
SET deleted_at    = now(),
    active        = false,
    on_shift      = false,
    token_version = token_version + 1
WHERE id = $1;

-- name: ForgetPhones :exec
-- The phones of a deleted person are signed out, and get no buzz.
UPDATE staff_devices
SET removed_at = coalesce(removed_at, now()), removed_by = coalesce(removed_by, @by::uuid), push_token = NULL
WHERE staff_id = @staff_id;

-- name: CreateStaff :one
-- A login already taken, in any branch, is refused by staff_login_key.
INSERT INTO staff (branch_id, role, name, login, secret_hash)
VALUES (sqlc.arg(branch_id)::uuid, sqlc.arg(role), sqlc.arg(name), sqlc.arg(login), sqlc.arg(secret_hash))
RETURNING id, branch_id, role, name, login, active;

-- name: UpdateStaff :one
-- end_logins makes every token the person holds stop working.
UPDATE staff
SET name          = sqlc.arg(name),
    active        = sqlc.arg(active),
    token_version = token_version + CASE WHEN sqlc.arg(end_logins)::boolean THEN 1 ELSE 0 END
WHERE id = sqlc.arg(id)
RETURNING id, branch_id, role, name, login, active;

-- name: SetPIN :exec
-- A new PIN ends every token the person holds.
UPDATE staff
SET secret_hash   = sqlc.arg(secret_hash),
    token_version = token_version + 1
WHERE id = sqlc.arg(id);

-- name: MoveStaff :one
-- A move ends every token the person holds: the next login is for the new
-- branch.
UPDATE staff
SET branch_id     = sqlc.arg(branch_id)::uuid,
    token_version = token_version + 1
WHERE id = sqlc.arg(id)
RETURNING id, branch_id, role, name, login, active;
