-- The staff pages' shifts (docs/WEB-LIVE-REPORTS.md, stage S).
--
-- Each branch has one standing plan for the morning and one for the
-- afternoon: their hours, which waiter has which tables, and the waiters who
-- work all day. The server follows them by the clock: at a plan's start it
-- opens a shift with the plan's tables, at its end it closes it. The shifts
-- and their assignments stay as they are; a shift opened for a plan says so.

-- +goose Up

CREATE TABLE shift_plans (
    branch_id    uuid        NOT NULL REFERENCES branches (id),
    shift        text        NOT NULL CHECK (shift IN ('morning', 'afternoon')),
    -- Minutes after midnight, Addis time. A shift ends on the day it starts.
    start_minute smallint    NOT NULL CHECK (start_minute BETWEEN 0 AND 1439),
    end_minute   smallint    NOT NULL CHECK (end_minute BETWEEN 1 AND 1440),
    -- The waiters who have the same tables in both shifts.
    all_day      uuid[]      NOT NULL DEFAULT '{}',
    saved_by     uuid        NOT NULL REFERENCES staff (id),
    saved_at     timestamptz NOT NULL,

    PRIMARY KEY (branch_id, shift),
    CONSTRAINT shift_plans_end_after_start CHECK (end_minute > start_minute)
);

CREATE TABLE shift_plan_tables (
    branch_id uuid NOT NULL,
    shift     text NOT NULL,
    table_id  uuid NOT NULL,
    staff_id  uuid NOT NULL REFERENCES staff (id),

    PRIMARY KEY (branch_id, shift, table_id),
    CONSTRAINT shift_plan_tables_plan
        FOREIGN KEY (branch_id, shift) REFERENCES shift_plans (branch_id, shift),
    CONSTRAINT shift_plan_tables_table_in_branch
        FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id)
);

-- The plan a shift was opened for, by the clock. NULL for a shift a manager
-- planned and opened through /shifts.
ALTER TABLE shifts ADD COLUMN plan text CHECK (plan IN ('morning', 'afternoon'));
CREATE INDEX shifts_plan_opened ON shifts (branch_id, plan, opened_at) WHERE plan IS NOT NULL;

-- +goose Down

DROP INDEX shifts_plan_opened;
ALTER TABLE shifts DROP COLUMN plan;
DROP TABLE shift_plan_tables;
DROP TABLE shift_plans;
