-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- --- Areas ---------------------------------------------------------------------

-- name: ListAreas :many
-- The areas of a branch, switched off or not, in the order the branch shows them.
SELECT id, branch_id, name, name_am, sort_order, active
FROM areas
WHERE branch_id = $1
ORDER BY sort_order, lower(name), id;

-- name: NextAreaSortOrder :one
-- After the last area of the branch.
SELECT coalesce(max(sort_order) + 1, 0)::integer
FROM areas
WHERE branch_id = $1;

-- name: CreateArea :one
-- A name already used by an area of the branch that is switched on is
-- refused by areas_branch_name_key.
INSERT INTO areas (branch_id, name, name_am, sort_order)
VALUES ($1, $2, $3, $4)
RETURNING id, branch_id, name, name_am, sort_order, active;

-- name: GetAreaForUpdate :one
-- One area, locked until the transaction ends: a table cannot be put into it
-- meanwhile (LockAreaForTable waits).
SELECT id, branch_id, name, name_am, sort_order, active
FROM areas
WHERE id = $1
FOR UPDATE;

-- name: CountActiveTables :one
SELECT count(*)
FROM tables
WHERE area_id = $1 AND active;

-- name: UpdateArea :one
UPDATE areas
SET name       = $2,
    name_am    = $3,
    sort_order = $4,
    active     = $5
WHERE id = $1
RETURNING id, branch_id, name, name_am, sort_order, active;

-- --- Tables --------------------------------------------------------------------

-- name: LockAreaForTable :one
-- Whether an area of this branch is switched on, locked against a change
-- until the transaction ends: it cannot be switched off while a table is
-- put into it.
SELECT active
FROM areas
WHERE id = $1 AND branch_id = $2
FOR SHARE;

-- name: ListTables :many
-- The tables of a branch, switched off or not, by number.
SELECT id, branch_id, area_id, number, active
FROM tables
WHERE branch_id = $1
ORDER BY number, active DESC, id;

-- name: CreateTable :one
-- A number already used by a table of the branch that is switched on is
-- refused by tables_branch_number_key.
INSERT INTO tables (branch_id, area_id, number, sticker_code)
VALUES ($1, $2, $3, $4)
RETURNING id, branch_id, area_id, number, active;

-- name: GetTableForUpdate :one
-- One table, locked until the transaction ends.
SELECT id, branch_id, area_id, number, active
FROM tables
WHERE id = $1
FOR UPDATE;

-- name: HasOpenVisit :one
-- Whether the table has a visit that is not closed: guests at it, or a bill
-- not yet paid. The table is locked (GetTableForUpdate), so none opens
-- meanwhile.
SELECT EXISTS (SELECT 1 FROM table_visits WHERE table_id = $1 AND state IN ('open', 'bill'));

-- name: UpdateTable :one
UPDATE tables
SET area_id = $2,
    number  = $3,
    active  = $4
WHERE id = $1
RETURNING id, branch_id, area_id, number, active;

-- name: SetStickerCode :exec
-- The old code opens nothing from the moment this commits.
UPDATE tables
SET sticker_code = $2
WHERE id = $1;

-- name: SheetCafe :one
-- The cafe's name and languages, for the sticker sheet.
SELECT name, languages FROM cafe LIMIT 1;

-- name: SheetBranches :many
-- The branches that are switched on, by name, for the sticker sheet to
-- find one.
SELECT id, name FROM branches WHERE active ORDER BY lower(name), id;

-- name: ListStickers :many
-- What to print: the tables of a branch that are switched on, by number,
-- with their codes.
SELECT id, branch_id, area_id, number, active, sticker_code
FROM tables
WHERE branch_id = $1 AND active
ORDER BY number;
