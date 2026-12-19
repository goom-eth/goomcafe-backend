-- name: GetStaffByLogin :one
-- For a login. The login is the owner's phone number, or a manager's or a
-- waiter's code. Capital and small letters are the same (staff_login_key). A
-- deleted person's code is free: it may be somebody else's now.
SELECT id, branch_id, role, name, secret_hash, token_version, active
FROM staff
WHERE lower(login) = lower(sqlc.arg(login)::text) AND deleted_at IS NULL;

-- name: GetStaffByID :one
-- "Who am I?": the caller, as the database has them now.
SELECT id, branch_id, role, name, token_version, active
FROM staff
WHERE id = $1;

-- name: GetCaller :one
-- For every request that carries a token: is this person still who the
-- token says, and, for a waiter, is the phone of the token still joined?
SELECT s.id, s.branch_id, s.role, s.token_version, s.active,
       EXISTS (
           SELECT 1
           FROM staff_devices d
           WHERE d.id = sqlc.narg(device_id)::uuid
             AND d.staff_id = s.id
             AND d.removed_at IS NULL
       ) AS phone_joined
FROM staff s
WHERE s.id = sqlc.arg(id);

-- name: SignInPhone :one
-- A waiter signs in from a phone, known by the id the app made for it. A
-- phone signed out or removed before is signed in again. joined says the
-- phone is new.
INSERT INTO staff_devices (staff_id, phone_id, created_at, last_seen_at)
VALUES (sqlc.arg(staff_id)::uuid, sqlc.arg(phone_id)::text, sqlc.arg(now)::timestamptz, sqlc.arg(now)::timestamptz)
ON CONFLICT (staff_id, phone_id) DO UPDATE
SET last_seen_at = excluded.last_seen_at,
    removed_at   = NULL,
    removed_by   = NULL
RETURNING id, created_at = sqlc.arg(now)::timestamptz AS joined;

-- name: GetWaiter :one
-- The waiter, as the waiter app shows them. The buzz setting is "important"
-- until they choose one.
SELECT s.id, s.name, s.login, b.name AS branch, s.on_shift,
       coalesce(z.setting, 'important')::text AS buzz
FROM staff s
JOIN branches b ON b.id = s.branch_id
LEFT JOIN buzz_settings z ON z.staff_id = s.id
WHERE s.id = $1;

-- name: SignOutPhone :exec
-- The phone of a login signs out: its token stops working.
UPDATE staff_devices
SET removed_at = sqlc.arg(at)::timestamptz,
    removed_by = sqlc.arg(staff_id)::uuid
WHERE id = sqlc.arg(device_id)::uuid
  AND staff_id = sqlc.arg(staff_id)::uuid
  AND removed_at IS NULL;

-- name: SignOutOtherPhones :exec
-- A waiter's new PIN signs out every phone of theirs but the one they
-- changed it on.
UPDATE staff_devices
SET removed_at = sqlc.arg(at)::timestamptz,
    removed_by = sqlc.arg(staff_id)::uuid
WHERE staff_id = sqlc.arg(staff_id)::uuid
  AND id <> sqlc.arg(device_id)::uuid
  AND removed_at IS NULL;

-- name: SetOwnPIN :exec
-- A waiter's own new PIN. Their token version stays: this phone stays
-- signed in, and the others are signed out by SignOutOtherPhones.
UPDATE staff
SET secret_hash = sqlc.arg(secret_hash)
WHERE id = sqlc.arg(id);

-- name: GetOwnerForUpdate :one
-- The owner, locked until the transaction ends: for changing his password,
-- his phone number or his own settings.
SELECT id, name, login, secret_hash, show_setup_tools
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
SELECT show_setup_tools, login
FROM staff
WHERE id = $1
  AND role = 'owner';

-- name: SetOwnerPhone :exec
-- The owner's login is his phone number (+2519XXXXXXXX). His logins go on:
-- the password has not changed.
UPDATE staff
SET login = sqlc.arg(login)
WHERE id = sqlc.arg(id)
  AND role = 'owner';

-- name: SetOwnerSettings :exec
UPDATE staff
SET show_setup_tools = sqlc.arg(show_setup_tools)
WHERE id = sqlc.arg(id)
  AND role = 'owner';
