-- name: GetCafe :one
-- The one cafe row. No row means the cafe has not been set up yet.
SELECT *
FROM cafe;

-- name: ListBranches :many
-- Every branch, switched off or not, by name.
SELECT *
FROM branches
ORDER BY lower(name);

-- name: GetBranch :one
SELECT *
FROM branches
WHERE id = $1;

-- name: CreateBranch :one
-- A name already taken is refused by the index branches_name_key.
INSERT INTO branches (name, address)
VALUES ($1, $2)
RETURNING *;
