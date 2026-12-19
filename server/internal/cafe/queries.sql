-- name: GetCafe :one
-- The one cafe row. No row means the cafe has not been set up yet.
SELECT *
FROM cafe;

-- name: GetCafeForUpdate :one
-- The cafe row, locked until the transaction ends, so that two owners'
-- screens that save at once do not each undo the other's change.
SELECT *
FROM cafe
FOR UPDATE;

-- name: UpdateCafe :one
UPDATE cafe
SET name        = sqlc.arg(name),
    address     = sqlc.arg(address),
    languages   = sqlc.arg(languages),
    calendar    = sqlc.arg(calendar),
    vat_rate_bp = sqlc.arg(vat_rate_bp)
RETURNING *;

-- name: ListBranches :many
-- Every branch, switched off or not, by name. Those deleted only when they are
-- asked for: the history still needs their names.
SELECT *
FROM branches
WHERE deleted_at IS NULL OR @with_deleted::boolean
ORDER BY lower(name), created_at;

-- name: ListActiveBranchNames :many
-- The branches that are switched on, by name: where a waiter can be moved.
SELECT id, name
FROM branches
WHERE active
ORDER BY lower(name);

-- name: GetBranch :one
SELECT *
FROM branches
WHERE id = $1;

-- name: GetBranchForUpdate :one
SELECT *
FROM branches
WHERE id = $1 AND deleted_at IS NULL
FOR UPDATE;

-- name: CreateBranch :one
-- A name already taken is refused by the index branches_name_key.
INSERT INTO branches (name, address)
VALUES ($1, $2)
RETURNING *;

-- name: UpdateBranch :one
-- A name already taken is refused by the index branches_name_key.
UPDATE branches
SET name    = sqlc.arg(name),
    name_am = sqlc.narg(name_am),
    address = sqlc.arg(address),
    active  = sqlc.arg(active)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetClosingMinute :one
-- The closing time, in minutes after midnight, Addis time.
UPDATE branches
SET closing_minute = sqlc.arg(closing_minute)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetCafeLogo :one
-- The cafe's one logo: a photo's name, or NULL for none.
UPDATE cafe
SET logo = sqlc.narg(logo)
RETURNING *;

-- name: SetBranchCover :one
-- A branch's own cover: a photo's name, or NULL for none.
UPDATE branches
SET cover = sqlc.narg(cover)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: BranchBusy :one
-- Whether guests are at the branch's tables: an open bill, or an order that
-- waits for a waiter.
SELECT (EXISTS (SELECT 1 FROM table_visits v WHERE v.branch_id = @id::uuid AND v.state IN ('open', 'bill'))
     OR EXISTS (SELECT 1 FROM orders o WHERE o.branch_id = @id::uuid AND o.state = 'waiting'))::boolean AS busy;

-- name: BranchHasHistory :one
-- Whether the branch ever served a guest, or its stock was ever written down.
SELECT (EXISTS (SELECT 1 FROM orders WHERE branch_id = @id::uuid)
     OR EXISTS (SELECT 1 FROM payments WHERE branch_id = @id::uuid)
     OR EXISTS (SELECT 1 FROM stock_movements WHERE branch_id = @id::uuid))::boolean AS found;

-- name: DeleteBranch :exec
-- Gone from every list, for good. The row stays for the orders, payments and
-- reports of the branch; its name is free again.
UPDATE branches
SET deleted_at = now(), active = false
WHERE id = $1;

-- name: DeleteBranchStaff :many
-- Its people go with it, as one person deleted does (package staff).
UPDATE staff
SET deleted_at    = now(),
    active        = false,
    on_shift      = false,
    token_version = token_version + 1
WHERE branch_id = @branch_id::uuid AND deleted_at IS NULL
RETURNING id, name;

-- name: ForgetPhones :exec
UPDATE staff_devices
SET removed_at = coalesce(removed_at, now()), removed_by = coalesce(removed_by, @by::uuid), push_token = NULL
WHERE staff_id = ANY (@staff_ids::uuid[]);

-- name: CloseBranchShifts :exec
UPDATE shifts SET state = 'closed', closed_at = now()
WHERE branch_id = @branch_id AND state = 'open';

-- name: ForgetBranchAccounts :execrows
-- Its own bank accounts: no payment is checked against them any more.
DELETE FROM bank_accounts WHERE branch_id = @branch_id::uuid;

-- name: BankAccountsChanged :exec
-- A new version of the list, which the banks' job sends to Goom Verify.
UPDATE bank_account_list SET version = version + 1, changed_at = now(), changed_by = @by::uuid;
