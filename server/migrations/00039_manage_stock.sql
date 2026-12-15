-- The staff pages' stock (docs/WEB-MENU-STOCK.md, stages 2 to 4).
--
-- One list of ingredients for the cafe (cafe_ingredients): the name, the
-- unit people read and type (g or kg, ml or l, piece, bottle) and whether it
-- is food or drink. Each branch still keeps its own row of an ingredient
-- (ingredients), with its stock, its movements and the waiter app's warning
-- level, now linked to the cafe's (ingredients.cafe_ingredient_id). A row is
-- counted in the base unit of the cafe's unit: g for kg, ml for l.
--
-- A row the pages make, for a branch that has not recorded the ingredient
-- yet, is not counted (recorded false) until its first movement: what was
-- never recorded is unknown, not zero, and the waiter app's levels and
-- warnings skip it. Every row that existed is recorded, as before.
--
-- The cafe menu's dishes have a recipe of their own (cafe_recipe_lines),
-- with the cafe's ingredients. A branch's copy of a cafe dish follows it,
-- written into its recipe_lines with the branch's rows, unless the branch
-- set its own (menu_items.own_recipe). Orders keep taking stock by the
-- branch's recipe_lines, as before.
--
-- New kinds of movement: used (written down by hand), sent, received and
-- returned (a transfer to another branch, which leaves the sender at once
-- and reaches the receiver when it says so, or comes back when cancelled).
-- A delivery keeps its day and supplier, waste its reason.
--
-- +goose Up
CREATE TABLE cafe_ingredients (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    name_am    text,
    unit       text        NOT NULL CHECK (unit IN ('g', 'kg', 'ml', 'l', 'piece', 'bottle')),
    kind       text        NOT NULL CHECK (kind IN ('food', 'drink')),
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- Only while this migration links the branches' rows.
    legacy_key text
);

CREATE UNIQUE INDEX cafe_ingredients_name_key ON cafe_ingredients (lower(name)) WHERE active;

CREATE TRIGGER cafe_ingredients_set_updated_at
    BEFORE UPDATE ON cafe_ingredients
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Every branch row becomes one of the cafe's, one per name and unit; a name
-- found in two units gets its unit after it, so that names stay unique.
INSERT INTO cafe_ingredients (name, name_am, unit, kind, active, legacy_key)
SELECT CASE WHEN units > 1 THEN name || ' (' || unit || ')' ELSE name END,
       name_am, unit,
       CASE WHEN unit IN ('ml', 'bottle') THEN 'drink' ELSE 'food' END,
       active, key
FROM (
    SELECT lower(name) || '|' || unit AS key, min(name) AS name, min(name_am) AS name_am, unit,
           bool_or(active) AS active,
           count(*) OVER (PARTITION BY lower(name)) AS units
    FROM ingredients
    GROUP BY lower(name), unit
) g;

ALTER TABLE ingredients
    ADD COLUMN cafe_ingredient_id uuid REFERENCES cafe_ingredients (id),
    ADD COLUMN recorded           boolean NOT NULL DEFAULT true;

UPDATE ingredients i SET cafe_ingredient_id = c.id
FROM cafe_ingredients c
WHERE c.legacy_key = lower(i.name) || '|' || i.unit;

ALTER TABLE ingredients ALTER COLUMN cafe_ingredient_id SET NOT NULL;
ALTER TABLE cafe_ingredients DROP COLUMN legacy_key;

-- A branch has one row of a cafe ingredient switched on.
CREATE UNIQUE INDEX ingredients_branch_cafe_key ON ingredients (branch_id, cafe_ingredient_id) WHERE active;

-- The first movement of a row makes it counted.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION stock_movements_add() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE ingredients SET stock = stock + NEW.amount, recorded = true WHERE id = NEW.ingredient_id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- A branch's copy of a cafe dish whose recipe the branch set itself. Every
-- item that has a recipe already set it on its own menu.
ALTER TABLE menu_items ADD COLUMN own_recipe boolean NOT NULL DEFAULT false;
UPDATE menu_items SET own_recipe = true WHERE id IN (SELECT item_id FROM recipe_lines);

-- The cafe dish's recipe: as recipe_lines (migration 00028), with the cafe's
-- ingredients. The item is a dish of the cafe menu (checked by the server).
CREATE TABLE cafe_recipe_lines (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    item_id       uuid   NOT NULL REFERENCES menu_items (id),
    size_id       uuid,
    option_id     uuid,
    ingredient_id uuid   NOT NULL REFERENCES cafe_ingredients (id),
    amount        bigint NOT NULL CHECK (amount <> 0 AND amount BETWEEN -1000000 AND 1000000),
    CONSTRAINT cafe_recipe_lines_one_owner CHECK (size_id IS NULL OR option_id IS NULL),
    CONSTRAINT cafe_recipe_lines_back_only_on_an_option CHECK (amount > 0 OR option_id IS NOT NULL),
    CONSTRAINT cafe_recipe_lines_size_of_item
        FOREIGN KEY (size_id, item_id) REFERENCES item_sizes (id, item_id),
    CONSTRAINT cafe_recipe_lines_option_of_item
        FOREIGN KEY (option_id, item_id) REFERENCES item_options (id, item_id),
    CONSTRAINT cafe_recipe_lines_once UNIQUE NULLS NOT DISTINCT (item_id, size_id, option_id, ingredient_id)
);

CREATE INDEX cafe_recipe_lines_ingredient_idx ON cafe_recipe_lines (ingredient_id);

-- Sending stock to another branch. It leaves the sender when sent (a sent
-- movement); then either the receiver says it arrived (received, on the
-- receiver) or the sender takes it back (returned, on the sender).
CREATE TABLE stock_transfers (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    from_branch   uuid        NOT NULL REFERENCES branches (id),
    to_branch     uuid        NOT NULL REFERENCES branches (id),
    ingredient_id uuid        NOT NULL REFERENCES cafe_ingredients (id),
    amount        bigint      NOT NULL CHECK (amount BETWEEN 1 AND 100000000),
    sent_by       uuid        NOT NULL REFERENCES staff (id),
    sent_at       timestamptz NOT NULL,
    state         text        NOT NULL DEFAULT 'sent' CHECK (state IN ('sent', 'received', 'returned')),
    done_by       uuid REFERENCES staff (id),
    done_at       timestamptz,
    CONSTRAINT stock_transfers_two_branches CHECK (to_branch <> from_branch),
    CONSTRAINT stock_transfers_done CHECK ((state = 'sent') = (done_at IS NULL) AND (done_by IS NULL) = (done_at IS NULL))
);

CREATE INDEX stock_transfers_from_idx ON stock_transfers (from_branch) WHERE state = 'sent';
CREATE INDEX stock_transfers_to_idx   ON stock_transfers (to_branch)   WHERE state = 'sent';

-- The new kinds of movement.
ALTER TABLE stock_movements
    DROP CONSTRAINT stock_movements_kind_check,
    DROP CONSTRAINT stock_movements_entry_kinds,
    ADD COLUMN transfer_id uuid REFERENCES stock_transfers (id),
    -- sold and cancelled: how many of the item, so that the pages say
    -- "Tibs × 3". Movements written before it have none.
    ADD COLUMN portions integer CHECK (portions > 0),
    ADD CONSTRAINT stock_movements_portions_of_an_order CHECK (portions IS NULL OR kind IN ('sold', 'cancelled')),
    ADD CONSTRAINT stock_movements_kind_check
        CHECK (kind IN ('sold', 'cancelled', 'delivered', 'counted', 'waste', 'used', 'sent', 'received', 'returned')),
    ADD CONSTRAINT stock_movements_entry_kinds
        CHECK ((kind IN ('delivered', 'counted', 'waste', 'used')) = (entry_id IS NOT NULL)),
    ADD CONSTRAINT stock_movements_of_a_transfer
        CHECK ((kind IN ('sent', 'received', 'returned')) = (transfer_id IS NOT NULL)),
    ADD CONSTRAINT stock_movements_used_takes CHECK (kind <> 'used' OR amount < 0),
    ADD CONSTRAINT stock_movements_sent_takes CHECK (kind <> 'sent' OR amount < 0),
    ADD CONSTRAINT stock_movements_back_adds CHECK (kind NOT IN ('received', 'returned') OR amount > 0);

CREATE INDEX stock_movements_transfer_idx ON stock_movements (transfer_id) WHERE transfer_id IS NOT NULL;
-- A branch's movements of a day, for the pages' stock and the night report.
CREATE INDEX stock_movements_branch_at_idx ON stock_movements (branch_id, at);

-- A use written down by hand is an entry too; a delivery keeps its day and
-- supplier, waste the reason the pages give (and a few words for "other").
ALTER TABLE stock_entries
    DROP CONSTRAINT stock_entries_kind_check,
    DROP CONSTRAINT stock_entries_waste_says_why,
    ADD COLUMN reason   text CHECK (reason IN ('spoiled', 'expired', 'dropped', 'other')),
    ADD COLUMN supplier text CHECK (btrim(supplier) <> ''),
    ADD COLUMN day      date,
    ADD CONSTRAINT stock_entries_kind_check CHECK (kind IN ('delivered', 'counted', 'waste', 'used')),
    ADD CONSTRAINT stock_entries_waste_says_why
        CHECK (kind <> 'waste' OR note IS NOT NULL OR reason IS NOT NULL),
    ADD CONSTRAINT stock_entries_reason_of_waste CHECK (reason IS NULL OR kind = 'waste'),
    ADD CONSTRAINT stock_entries_other_says_what CHECK (reason IS DISTINCT FROM 'other' OR note IS NOT NULL),
    ADD CONSTRAINT stock_entries_delivery_details CHECK (kind = 'delivered' OR (supplier IS NULL AND day IS NULL));

-- +goose Down
ALTER TABLE stock_entries
    DROP CONSTRAINT stock_entries_delivery_details,
    DROP CONSTRAINT stock_entries_other_says_what,
    DROP CONSTRAINT stock_entries_reason_of_waste,
    DROP CONSTRAINT stock_entries_waste_says_why,
    DROP CONSTRAINT stock_entries_kind_check,
    DROP COLUMN day,
    DROP COLUMN supplier,
    DROP COLUMN reason,
    ADD CONSTRAINT stock_entries_kind_check CHECK (kind IN ('delivered', 'counted', 'waste')),
    ADD CONSTRAINT stock_entries_waste_says_why CHECK (kind <> 'waste' OR note IS NOT NULL);

DROP INDEX stock_movements_branch_at_idx;
DROP INDEX stock_movements_transfer_idx;
ALTER TABLE stock_movements
    DROP CONSTRAINT stock_movements_back_adds,
    DROP CONSTRAINT stock_movements_sent_takes,
    DROP CONSTRAINT stock_movements_used_takes,
    DROP CONSTRAINT stock_movements_of_a_transfer,
    DROP CONSTRAINT stock_movements_entry_kinds,
    DROP CONSTRAINT stock_movements_kind_check,
    DROP CONSTRAINT stock_movements_portions_of_an_order,
    DROP COLUMN portions,
    DROP COLUMN transfer_id,
    ADD CONSTRAINT stock_movements_kind_check
        CHECK (kind IN ('sold', 'cancelled', 'delivered', 'counted', 'waste')),
    ADD CONSTRAINT stock_movements_entry_kinds
        CHECK ((kind IN ('delivered', 'counted', 'waste')) = (entry_id IS NOT NULL));

DROP TABLE stock_transfers;
DROP TABLE cafe_recipe_lines;
ALTER TABLE menu_items DROP COLUMN own_recipe;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION stock_movements_add() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE ingredients SET stock = stock + NEW.amount WHERE id = NEW.ingredient_id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

DROP INDEX ingredients_branch_cafe_key;
ALTER TABLE ingredients
    DROP COLUMN recorded,
    DROP COLUMN cafe_ingredient_id;
DROP TABLE cafe_ingredients;
