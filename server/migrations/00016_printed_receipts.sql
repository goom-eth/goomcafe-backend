-- The printed receipt (GOO-145): the receipt the cafe's own till printed,
-- scanned or typed by the waiter. From then on its total is what the visit
-- is billed, and the items confirmed after it are added on top.

-- +goose Up

CREATE TABLE printed_receipts (
    -- A visit has one; saving again replaces it, until the visit closes.
    visit_id         uuid PRIMARY KEY,
    branch_id        uuid        NOT NULL,
    -- As printed. One visit of the branch may have it.
    number           text        NOT NULL CHECK (char_length(number) BETWEEN 1 AND 40),
    -- The total used, as the waiter confirmed it, and the one the phone
    -- read from the photo (NULL when it was typed).
    total_cents      bigint      NOT NULL CHECK (total_cents >= 0),
    read_total_cents bigint CHECK (read_total_cents >= 0),
    -- The visit's items when it was saved: the bill shows the difference.
    order_cents      bigint      NOT NULL CHECK (order_cents >= 0),
    saved_by         uuid        NOT NULL REFERENCES staff (id),
    saved_at         timestamptz NOT NULL,

    CONSTRAINT printed_receipts_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT printed_receipts_number_once UNIQUE (branch_id, number)
);

-- +goose Down

DROP TABLE printed_receipts;
