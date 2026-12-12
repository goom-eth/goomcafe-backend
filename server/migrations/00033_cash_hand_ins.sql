-- The cash a waiter handed in at the end of a shift (GOO-135).
--
-- A manager enters it, and the shift cash check compares it with the cash
-- payments that person took at the branch while the shift was open. One
-- row per person and shift: entering it again replaces it, and the audit
-- log (cash.handed_in) keeps each one.

-- +goose Up

CREATE TABLE cash_hand_ins (
    shift_id        uuid        NOT NULL,
    branch_id       uuid        NOT NULL,
    staff_id        uuid        NOT NULL REFERENCES staff (id),
    handed_in_cents bigint      NOT NULL CHECK (handed_in_cents BETWEEN 0 AND 100000000000),
    note            text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 200),
    entered_by      uuid        NOT NULL REFERENCES staff (id),
    entered_at      timestamptz NOT NULL,

    PRIMARY KEY (shift_id, staff_id),
    CONSTRAINT cash_hand_ins_shift_in_branch
        FOREIGN KEY (shift_id, branch_id) REFERENCES shifts (id, branch_id)
);

-- +goose Down
DROP TABLE cash_hand_ins;
