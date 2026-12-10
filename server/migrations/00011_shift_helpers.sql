-- The tables a waiter helps at, in a shift (GOO-32).
--
-- A waiter adds a table they help at; it shows on their screen and on their
-- open line, but its requests still go to the table's own waiter. Helping
-- belongs to the shift: it ends when the shift closes.

-- +goose Up

CREATE TABLE shift_helpers (
    shift_id  uuid NOT NULL,
    branch_id uuid NOT NULL,
    table_id  uuid NOT NULL,
    staff_id  uuid NOT NULL REFERENCES staff (id),

    PRIMARY KEY (shift_id, table_id, staff_id),
    CONSTRAINT shift_helpers_shift_in_branch
        FOREIGN KEY (shift_id, branch_id) REFERENCES shifts (id, branch_id),
    CONSTRAINT shift_helpers_table_in_branch
        FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id)
);

CREATE INDEX shift_helpers_table_id_idx ON shift_helpers (table_id);
CREATE INDEX shift_helpers_staff_id_idx ON shift_helpers (staff_id);

-- +goose Down
DROP TABLE shift_helpers;
