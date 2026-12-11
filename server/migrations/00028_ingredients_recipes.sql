-- Ingredients and recipes (GOO-47).
--
-- An ingredient belongs to one branch and is counted in one unit, which
-- never changes: its stock movements (GOO-48) are counted in it. Amounts
-- are whole numbers of the unit.
--
-- A recipe line says how much of an ingredient one item uses. A line is
-- the item's own, a size's (used instead of the item's, when the size has
-- any), or an option's (added, and on an option only it may be negative:
-- "no onion" gives the onion back). That is point 22 of the backend plan,
-- as the contract proposes.
--
-- What holds whatever the order of the requests:
--
--   - A line is on a branch's own menu, and its ingredient is one of that
--     branch's (foreign keys through the menu's branch). A shared menu has
--     no branch, so its items have no recipe.
--   - A line's size or option is one of the line's item (foreign keys).
--   - An ingredient appears once in each list (a unique constraint).
--   - An ingredient a line uses stays switched on: setting a recipe locks
--     its ingredients, and switching one off locks it, then looks for lines.

-- +goose Up

CREATE TABLE ingredients (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id  uuid        NOT NULL REFERENCES branches (id),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    name_am    text,
    unit       text        NOT NULL CHECK (unit IN ('g', 'ml', 'piece', 'bottle')),
    -- At it or below, the ingredient is low.
    warn_at    bigint      NOT NULL DEFAULT 0 CHECK (warn_at >= 0),
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT ingredients_id_branch_key UNIQUE (id, branch_id)
);

-- A branch has one ingredient of each name among those switched on, so that
-- one switched off for a wrong unit can be made again with the right one.
CREATE UNIQUE INDEX ingredients_branch_name_key ON ingredients (branch_id, lower(name)) WHERE active;

CREATE TRIGGER ingredients_set_updated_at
    BEFORE UPDATE ON ingredients
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The keys the lines' foreign keys need.
ALTER TABLE menus        ADD CONSTRAINT menus_id_branch_key     UNIQUE (id, branch_id);
ALTER TABLE item_sizes   ADD CONSTRAINT item_sizes_id_item_key   UNIQUE (id, item_id);
ALTER TABLE item_options ADD CONSTRAINT item_options_id_item_key UNIQUE (id, item_id);

CREATE TABLE recipe_lines (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id     uuid   NOT NULL,
    menu_id       uuid   NOT NULL,
    item_id       uuid   NOT NULL,
    -- Neither: the item's own line.
    size_id       uuid,
    option_id     uuid,
    ingredient_id uuid   NOT NULL,
    -- For one item, in the ingredient's unit.
    amount        bigint NOT NULL CHECK (amount <> 0 AND amount BETWEEN -1000000 AND 1000000),

    CONSTRAINT recipe_lines_one_owner CHECK (size_id IS NULL OR option_id IS NULL),
    CONSTRAINT recipe_lines_back_only_on_an_option CHECK (amount > 0 OR option_id IS NOT NULL),
    CONSTRAINT recipe_lines_menu_of_branch
        FOREIGN KEY (menu_id, branch_id) REFERENCES menus (id, branch_id),
    CONSTRAINT recipe_lines_item_on_menu
        FOREIGN KEY (item_id, menu_id) REFERENCES menu_items (id, menu_id),
    CONSTRAINT recipe_lines_size_of_item
        FOREIGN KEY (size_id, item_id) REFERENCES item_sizes (id, item_id),
    CONSTRAINT recipe_lines_option_of_item
        FOREIGN KEY (option_id, item_id) REFERENCES item_options (id, item_id),
    CONSTRAINT recipe_lines_ingredient_of_branch
        FOREIGN KEY (ingredient_id, branch_id) REFERENCES ingredients (id, branch_id),
    CONSTRAINT recipe_lines_once UNIQUE NULLS NOT DISTINCT (item_id, size_id, option_id, ingredient_id)
);

-- Is an ingredient in use?
CREATE INDEX recipe_lines_ingredient_idx ON recipe_lines (ingredient_id);

-- +goose Down
DROP TABLE recipe_lines;
ALTER TABLE item_options DROP CONSTRAINT item_options_id_item_key;
ALTER TABLE item_sizes   DROP CONSTRAINT item_sizes_id_item_key;
ALTER TABLE menus        DROP CONSTRAINT menus_id_branch_key;
DROP TABLE ingredients;
