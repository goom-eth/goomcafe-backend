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
-- Every branch, switched off or not, by name.
SELECT *
FROM branches
ORDER BY lower(name);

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
WHERE id = $1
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
