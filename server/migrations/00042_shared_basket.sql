-- A table's shared basket (the website's handoff of 16 December 2026, C3):
-- the dishes the guests at a table picked and have not sent yet. Every
-- phone at the table sees the same basket and may change it; any of them
-- sends it, once. The waiters never see it: only what is sent is an order.
--
-- A basket nobody changed for an hour is empty, and so is a basket whose
-- lines were picked before the table's visit closed. Both are read that
-- way, and the lines are deleted at the next change.
--
-- What a line is and costs is kept as it was when it was picked, for the
-- phones to show; sending prices it again against the menu, as any order.

-- +goose Up
CREATE TABLE table_baskets (
    table_id   uuid        PRIMARY KEY,
    branch_id  uuid        NOT NULL,
    -- Goes up with every change, and with every send: a phone sends the
    -- version it saw, so that it never sends what another phone changed.
    version    bigint      NOT NULL DEFAULT 0,
    touched_at timestamptz NOT NULL,

    CONSTRAINT table_baskets_table_in_branch FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id)
);

CREATE TABLE basket_lines (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- The order the lines were picked in.
    seq              bigint GENERATED ALWAYS AS IDENTITY,
    table_id         uuid        NOT NULL REFERENCES table_baskets (table_id) ON DELETE CASCADE,
    item_id          uuid        NOT NULL,
    size_id          uuid,
    -- The options' IDs, sorted: two picks of the same dish, size, options
    -- and note are one line.
    option_ids       uuid[]      NOT NULL DEFAULT '{}',
    note             text,
    quantity         integer     NOT NULL CHECK (quantity BETWEEN 1 AND 99),
    name             text        NOT NULL,
    name_am          text,
    size_name        text,
    size_name_am     text,
    -- The options as an order's line keeps them (service.ItemOption).
    options          jsonb       NOT NULL DEFAULT '[]',
    unit_price_cents bigint      NOT NULL CHECK (unit_price_cents >= 0),
    -- The phone that picked it first.
    added_by         uuid        NOT NULL REFERENCES guest_devices (id),
    added_at         timestamptz NOT NULL
);

CREATE INDEX basket_lines_table_idx ON basket_lines (table_id, seq);

-- +goose Down
DROP TABLE basket_lines;
DROP TABLE table_baskets;
