-- name: Insert :one
-- One row of the log. The name and the role are read from the staff row
-- in the same statement, so the row holds them as they are at this moment.
-- No row comes back when there is no such person.
INSERT INTO audit_log (at, staff_id, staff_name, staff_role, branch_id, action, thing_type, thing_id, details)
SELECT sqlc.arg(at)::timestamptz,
       s.id,
       s.name,
       s.role,
       sqlc.narg(branch_id)::uuid,
       sqlc.arg(action)::text,
       sqlc.arg(thing_type)::text,
       sqlc.narg(thing_id)::uuid,
       sqlc.arg(details)::jsonb
FROM staff s
WHERE s.id = sqlc.arg(staff_id)::uuid
RETURNING id;
