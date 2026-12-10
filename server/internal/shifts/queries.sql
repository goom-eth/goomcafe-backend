-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- name: ListShifts :many
-- Every shift that is not closed, and the last 20 closed ones, newest first.
(SELECT id, branch_id, name, state, opened_at, closed_at, created_at
 FROM shifts
 WHERE shifts.branch_id = $1 AND state <> 'closed')
UNION ALL
(SELECT id, branch_id, name, state, opened_at, closed_at, created_at
 FROM shifts
 WHERE shifts.branch_id = $1 AND state = 'closed'
 ORDER BY closed_at DESC, id
 LIMIT 20)
ORDER BY created_at DESC, id;

-- name: ListAssignments :many
SELECT a.shift_id, a.table_id, a.staff_id
FROM shift_assignments a
JOIN tables t ON t.id = a.table_id
WHERE a.shift_id = ANY(sqlc.arg(shift_ids)::uuid[])
ORDER BY a.shift_id, t.number, a.table_id;

-- name: CreateShift :one
INSERT INTO shifts (branch_id, name)
VALUES ($1, $2)
RETURNING id, branch_id, name, state, opened_at, closed_at, created_at;

-- name: GetShift :one
SELECT id, branch_id, name, state, opened_at, closed_at, created_at
FROM shifts
WHERE id = $1;

-- name: GetShiftForUpdate :one
-- One shift, locked until the transaction ends.
SELECT id, branch_id, name, state, opened_at, closed_at, created_at
FROM shifts
WHERE id = $1
FOR UPDATE;

-- name: GetOpenShift :one
SELECT id, branch_id, name, state, opened_at, closed_at, created_at
FROM shifts
WHERE branch_id = $1 AND state = 'open';

-- name: RenameShift :one
UPDATE shifts
SET name = $2
WHERE id = $1
RETURNING id, branch_id, name, state, opened_at, closed_at, created_at;

-- name: OpenShift :one
UPDATE shifts
SET state = 'open', opened_at = $2
WHERE id = $1
RETURNING id, branch_id, name, state, opened_at, closed_at, created_at;

-- name: CloseShift :one
UPDATE shifts
SET state = 'closed', closed_at = $2
WHERE id = $1
RETURNING id, branch_id, name, state, opened_at, closed_at, created_at;

-- --- Assignments -----------------------------------------------------------------

-- name: LockTables :many
-- The tables of the branch among these that are switched on, locked until
-- the transaction ends: a table switched off meanwhile waits for it, then
-- takes itself off the shift.
SELECT id
FROM tables
WHERE branch_id = $1 AND active AND id = ANY(sqlc.arg(table_ids)::uuid[])
FOR SHARE;

-- name: LockStaff :many
-- The people of the branch among these, locked the same way: switching one
-- off, or moving one, waits for it.
SELECT id, role, active
FROM staff
WHERE branch_id = $1 AND id = ANY(sqlc.arg(staff_ids)::uuid[])
FOR SHARE;

-- name: ClearAssignments :exec
DELETE FROM shift_assignments
WHERE shift_id = $1;

-- name: AddAssignments :exec
-- The two lists are as long as each other: entry i gives table i to waiter
-- i. Two unnests side by side are read in step.
INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id)
SELECT sqlc.arg(shift_id)::uuid, sqlc.arg(branch_id)::uuid,
       unnest(sqlc.arg(table_ids)::uuid[]), unnest(sqlc.arg(staff_ids)::uuid[]);

-- name: TakeTableOff :many
-- Takes a table off every shift that is not closed; returns what it took.
DELETE FROM shift_assignments a
USING shifts s
WHERE s.id = a.shift_id AND s.state <> 'closed' AND a.table_id = $1
RETURNING a.shift_id, a.branch_id, a.table_id, a.staff_id;

-- name: TakeStaffOff :many
-- Takes a person off every table of the shifts that are not closed; returns
-- what it took.
DELETE FROM shift_assignments a
USING shifts s
WHERE s.id = a.shift_id AND s.state <> 'closed' AND a.staff_id = $1
RETURNING a.shift_id, a.branch_id, a.table_id, a.staff_id;
