-- The staff pages' menu (contract 0.21.0, docs/WEB-MENU-STOCK.md).
--
-- One shared menu is the cafe's: every branch follows it, through its own
-- copy (menus.source_menu_id), except in what the branch changed. A dish
-- gets what the staff pages show of it. Nothing that exists changes: every
-- column is new and has a default, and no endpoint that exists reads them.

-- +goose Up

-- The cafe menu: a shared menu, at most one.
ALTER TABLE menus
    ADD COLUMN cafe_menu boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT menus_cafe_menu_is_shared CHECK (NOT cafe_menu OR branch_id IS NULL);
CREATE UNIQUE INDEX menus_cafe_menu_key ON menus (cafe_menu) WHERE cafe_menu;

ALTER TABLE menu_items
    ADD COLUMN description    text CHECK (description IS NULL OR btrim(description) <> ''),
    ADD COLUMN description_am text CHECK (description_am IS NULL OR btrim(description_am) <> ''),
    ADD COLUMN fasting        boolean NOT NULL DEFAULT false,
    ADD COLUMN tags           text[]  NOT NULL DEFAULT '{}' CHECK (tags <@ ARRAY[
        'vegetarian', 'vegan', 'gluten_free', 'dairy_free', 'nut_free', 'spicy', 'halal', 'kosher']),
    ADD COLUMN popular        boolean NOT NULL DEFAULT false,
    -- one: a guest picks one option at most.
    ADD COLUMN option_choice  text    NOT NULL DEFAULT 'many' CHECK (option_choice IN ('one', 'many')),
    -- On a branch's copy of a cafe dish: the fields the branch changed, which
    -- no longer follow the cafe menu. The names are the contract's.
    ADD COLUMN changed        text[]  NOT NULL DEFAULT '{}' CHECK (changed <@ ARRAY[
        'category_id', 'name', 'name_am', 'description', 'description_am', 'price_cents', 'fasting',
        'tags', 'popular', 'sizes', 'options', 'option_choice', 'photo_url']);

-- +goose Down

ALTER TABLE menu_items
    DROP COLUMN changed,
    DROP COLUMN option_choice,
    DROP COLUMN popular,
    DROP COLUMN tags,
    DROP COLUMN fasting,
    DROP COLUMN description_am,
    DROP COLUMN description;

DROP INDEX menus_cafe_menu_key;
ALTER TABLE menus
    DROP CONSTRAINT menus_cafe_menu_is_shared,
    DROP COLUMN cafe_menu;
