-- Shifts, and which waiter has which tables in each (GOO-153).
--
-- A shift is planned, then opened, then closed, by a manager (point 8 of the
-- backend plan: not by the clock). While it is open, its assignments say
-- whose each table is: the requests of a table go to its waiter (B3). A
-- closed shift is a record: it keeps who had which table.

-- +goose Up

CREATE TABLE shifts (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id  uuid        NOT NULL REFERENCES branches (id),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    state      text        NOT NULL DEFAULT 'planned' CHECK (state IN ('planned', 'open', 'closed')),
    opened_at  timestamptz,
    closed_at  timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT shifts_id_branch_key UNIQUE (id, branch_id),
    -- The times follow the state: a planned shift has neither, an open one
    -- the time it opened, a closed one the time it closed. A planned shift
    -- that is not needed is closed without ever being opened.
    CONSTRAINT shifts_times_follow_state CHECK (
        (state = 'planned' AND opened_at IS NULL AND closed_at IS NULL) OR
        (state = 'open' AND opened_at IS NOT NULL AND closed_at IS NULL) OR
        (state = 'closed' AND closed_at IS NOT NULL)
    )
);

-- A branch has one open shift at a time.
CREATE UNIQUE INDEX shifts_one_open_per_branch ON shifts (branch_id) WHERE state = 'open';
CREATE INDEX shifts_branch_id_idx ON shifts (branch_id, created_at);

CREATE TRIGGER shifts_set_updated_at
    BEFORE UPDATE ON shifts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- So that an assignment's table can be required to be of the shift's branch.
ALTER TABLE tables ADD CONSTRAINT tables_id_branch_key UNIQUE (id, branch_id);

-- In one shift, a table has one waiter. The waiter's branch is checked by
-- the server, not here: a waiter who moves to another branch keeps the
-- closed shifts of the old one.
CREATE TABLE shift_assignments (
    shift_id  uuid NOT NULL,
    branch_id uuid NOT NULL,
    table_id  uuid NOT NULL,
    staff_id  uuid NOT NULL REFERENCES staff (id),

    PRIMARY KEY (shift_id, table_id),
    CONSTRAINT shift_assignments_shift_in_branch
        FOREIGN KEY (shift_id, branch_id) REFERENCES shifts (id, branch_id),
    CONSTRAINT shift_assignments_table_in_branch
        FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id)
);

CREATE INDEX shift_assignments_table_id_idx ON shift_assignments (table_id);
CREATE INDEX shift_assignments_staff_id_idx ON shift_assignments (staff_id);

-- +goose Down
DROP TABLE shift_assignments;
ALTER TABLE tables DROP CONSTRAINT tables_id_branch_key;
DROP TABLE shifts;
