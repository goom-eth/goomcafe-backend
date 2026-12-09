-- name: GetStaffByLogin :one
-- For a login. The login is the owner's phone number, or a manager's or a
-- waiter's code. Capital and small letters are the same (staff_login_key).
SELECT id, branch_id, role, name, secret_hash, token_version, active
FROM staff
WHERE lower(login) = lower(sqlc.arg(login)::text);

-- name: GetStaffByID :one
-- For every request that carries a token: is this person still who the
-- token says?
SELECT id, branch_id, role, name, token_version, active
FROM staff
WHERE id = $1;

-- name: GetOwnerForUpdate :one
-- The owner, locked until the transaction ends: for changing his password
-- or his own settings.
SELECT id, name, secret_hash, show_setup_tools
FROM staff
WHERE id = $1
  AND role = 'owner'
FOR UPDATE;

-- name: SetOwnerPassword :one
-- A new password ends every token the owner holds. The new version is
-- what the new token carries.
UPDATE staff
SET secret_hash   = sqlc.arg(secret_hash),
    token_version = token_version + 1
WHERE id = sqlc.arg(id)
  AND role = 'owner'
RETURNING token_version;

-- name: GetOwnerSettings :one
SELECT show_setup_tools
FROM staff
WHERE id = $1
  AND role = 'owner';

-- name: SetOwnerSettings :exec
UPDATE staff
SET show_setup_tools = sqlc.arg(show_setup_tools)
WHERE id = sqlc.arg(id)
  AND role = 'owner';
