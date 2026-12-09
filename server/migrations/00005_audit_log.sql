-- The audit log: who changed what, and when.
--
-- Every change a manager or the owner makes through the API adds one row,
-- in the same transaction as the change itself (internal/audit). The owner
-- reads it to answer "who changed the price of the macchiato?".
--
-- It is only added to. The database itself refuses to change or delete a
-- row, so neither a bug nor anything else that uses the program's own login
-- can rewrite what happened.

-- +goose Up

CREATE TABLE audit_log (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- The order the rows were written in. The log is read newest first, in
    -- pages, by this number: two changes in the same second keep their
    -- order, and a page never repeats or skips a row.
    seq        bigint GENERATED ALWAYS AS IDENTITY,
    -- When the change was made, from the server's clock.
    at         timestamptz NOT NULL,
    -- Who made it. Their name and role are copied as they were at that
    -- moment: renaming or moving a person later does not rewrite the log.
    staff_id   uuid        NOT NULL REFERENCES staff (id),
    staff_name text        NOT NULL CHECK (btrim(staff_name) <> ''),
    staff_role text        NOT NULL CHECK (staff_role IN ('owner', 'manager', 'waiter')),
    -- The branch the change belongs to. NULL for a change to the whole cafe
    -- (its settings, a new branch).
    branch_id  uuid REFERENCES branches (id),
    -- What was done, as "thing.verb": "menu_item.updated". The list is in
    -- the API contract, under GET /audit-log.
    action     text        NOT NULL CHECK (action ~ '^[a-z][a-z_]*\.[a-z][a-z_]*$'),
    -- The kind of thing that was changed, and which one. thing_id is NULL
    -- only for the cafe's settings, of which there is one.
    thing_type text        NOT NULL CHECK (thing_type ~ '^[a-z][a-z_]*$'),
    thing_id   uuid,
    -- What changed, as {"field": {"from": …, "to": …}}. Never a PIN, a
    -- password, a code for joining a phone or any other secret: package
    -- audit refuses them before they reach this table.
    details    jsonb       NOT NULL DEFAULT '{}'
        CHECK (jsonb_typeof(details) = 'object'),

    CONSTRAINT audit_log_seq_key UNIQUE (seq)
);

-- The log of one branch, newest first.
CREATE INDEX audit_log_branch_id_seq_idx ON audit_log (branch_id, seq DESC);

-- Only INSERT is allowed. UPDATE, DELETE and TRUNCATE all end here.
-- +goose StatementBegin
CREATE FUNCTION audit_log_refuse_change() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION 'the audit log is only added to: % is refused', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_log_no_update_or_delete
    BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_refuse_change();

CREATE TRIGGER audit_log_no_truncate
    BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION audit_log_refuse_change();

-- +goose Down
DROP TABLE audit_log;
DROP FUNCTION audit_log_refuse_change();
