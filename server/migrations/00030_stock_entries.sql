-- Stock entries (GOO-53): a delivery, a real count, or waste, entered by a
-- manager for one or more of the branch's ingredients, saved together.
--
-- Each line of an entry is a movement (stock_movements.entry_id):
-- delivered adds what arrived, waste takes off what was thrown away, and a
-- count writes the difference from the stock then, 130 counted against
-- 136 being -6, "6 missing". An entry, like a movement, is never changed or
-- deleted.

-- +goose Up

CREATE TABLE stock_entries (
    id        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id uuid        NOT NULL REFERENCES branches (id),
    kind      text        NOT NULL CHECK (kind IN ('delivered', 'counted', 'waste')),
    -- Why. Waste says it.
    note      text CHECK (btrim(note) <> ''),
    staff_id  uuid        NOT NULL REFERENCES staff (id),
    at        timestamptz NOT NULL,

    CONSTRAINT stock_entries_waste_says_why CHECK (kind <> 'waste' OR note IS NOT NULL),
    CONSTRAINT stock_entries_id_branch_key UNIQUE (id, branch_id)
);

CREATE INDEX stock_entries_branch_idx ON stock_entries (branch_id, at);

-- A movement of an entry is of the entry's branch, and only an entry's
-- kinds have one. Nothing could write one of them before this migration.
ALTER TABLE stock_movements
    ADD CONSTRAINT stock_movements_of_an_entry
        FOREIGN KEY (entry_id, branch_id) REFERENCES stock_entries (id, branch_id),
    ADD CONSTRAINT stock_movements_entry_kinds
        CHECK ((kind IN ('delivered', 'counted', 'waste')) = (entry_id IS NOT NULL)),
    ADD CONSTRAINT stock_movements_delivered_adds CHECK (kind <> 'delivered' OR amount > 0),
    ADD CONSTRAINT stock_movements_waste_takes CHECK (kind <> 'waste' OR amount < 0);

CREATE INDEX stock_movements_entry_idx ON stock_movements (entry_id) WHERE entry_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION stock_entries_keep() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a stock entry is never changed or deleted'
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER stock_entries_keep
    BEFORE UPDATE OR DELETE ON stock_entries
    FOR EACH ROW EXECUTE FUNCTION stock_entries_keep();

-- +goose Down
DROP INDEX stock_movements_entry_idx;
ALTER TABLE stock_movements
    DROP CONSTRAINT stock_movements_waste_takes,
    DROP CONSTRAINT stock_movements_delivered_adds,
    DROP CONSTRAINT stock_movements_entry_kinds,
    DROP CONSTRAINT stock_movements_of_an_entry;
DROP TABLE stock_entries;
DROP FUNCTION stock_entries_keep();
