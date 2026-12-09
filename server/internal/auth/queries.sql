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
