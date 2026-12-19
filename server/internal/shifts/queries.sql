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

-- --- The staff pages' standing plans (stage S) -----------------------------------

-- name: LockBranchPlans :exec
-- Takes the branch's row for the plans: saving a plan and following the plans
-- by the clock wait for each other.
SELECT id FROM branches WHERE id = $1 FOR NO KEY UPDATE;

-- name: GetPlan :one
-- The all-day waiters are those still switched on and still waiters of the
-- branch, as with the plan's tables: the others are not offered, and the page
-- sends back what it was given.
SELECT p.branch_id, p.shift, p.start_minute, p.end_minute,
       ARRAY(SELECT w.id
             FROM unnest(p.all_day) WITH ORDINALITY AS a (id, place)
             JOIN staff w ON w.id = a.id AND w.active AND w.role = 'waiter' AND w.branch_id = p.branch_id
             ORDER BY a.place)::uuid[] AS all_day,
       p.saved_by, p.saved_at, s.name AS saved_by_name
FROM shift_plans p
JOIN staff s ON s.id = p.saved_by
WHERE p.branch_id = $1 AND p.shift = $2;

-- name: ListPlanTables :many
-- The plan's tables whose table and waiter are still switched on, and the
-- waiter still a waiter of the branch: the others are not offered.
SELECT pt.table_id, pt.staff_id
FROM shift_plan_tables pt
JOIN tables t ON t.id = pt.table_id AND t.active
JOIN staff w ON w.id = pt.staff_id AND w.active AND w.role = 'waiter' AND w.branch_id = pt.branch_id
WHERE pt.branch_id = $1 AND pt.shift = $2
ORDER BY t.number, pt.table_id;

-- name: SavePlan :exec
INSERT INTO shift_plans (branch_id, shift, start_minute, end_minute, all_day, saved_by, saved_at)
VALUES ($1, $2, $3, $4, sqlc.arg(all_day)::uuid[], $5, $6)
ON CONFLICT (branch_id, shift) DO UPDATE
SET start_minute = EXCLUDED.start_minute, end_minute = EXCLUDED.end_minute,
    all_day = EXCLUDED.all_day, saved_by = EXCLUDED.saved_by, saved_at = EXCLUDED.saved_at;

-- name: ClearPlanTables :exec
DELETE FROM shift_plan_tables WHERE branch_id = $1 AND shift = $2;

-- name: AddPlanTables :exec
INSERT INTO shift_plan_tables (branch_id, shift, table_id, staff_id)
SELECT sqlc.arg(branch_id)::uuid, sqlc.arg(shift)::text,
       unnest(sqlc.arg(table_ids)::uuid[]), unnest(sqlc.arg(staff_ids)::uuid[]);

-- name: BranchesWithPlans :many
-- The branches switched on that have a plan: the clock follows only them.
SELECT DISTINCT p.branch_id
FROM shift_plans p
JOIN branches b ON b.id = p.branch_id AND b.active
ORDER BY p.branch_id;

-- name: GetOpenShiftPlan :one
-- The branch's open shift, and the plan it was opened for (NULL: a manager's).
SELECT id, plan, opened_at FROM shifts WHERE branch_id = $1 AND state = 'open';

-- name: PlanOpenedSince :one
-- Whether a shift was opened for this plan since this time, even if it was
-- closed since: a manager who closed it early is not overruled.
SELECT EXISTS (
    SELECT 1 FROM shifts
    WHERE branch_id = $1 AND plan = $2 AND opened_at >= sqlc.arg(since)::timestamptz
);

-- name: CreatePlanShift :one
-- A shift for a plan, opened at once.
INSERT INTO shifts (branch_id, name, plan, state, opened_at)
VALUES ($1, $2, $3, 'open', $4)
RETURNING id;
