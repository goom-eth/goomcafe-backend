-- The table's shared basket (00042) is taken out, for now (18 December 2026).
-- Guests order from their own phones as before (POST /guest/orders), and
-- every phone at a table sees the orders once they are sent. 00042 has
-- reached databases, so it stays, and this one drops its tables: what
-- guests had picked and not sent is lost, as it would be after an hour.

-- +goose Up
DROP TABLE basket_lines;
DROP TABLE table_baskets;

-- +goose Down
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
