-- Menus. A shared menu belongs to no branch and can be given to branches;
-- each branch then has its own copy, which its manager edits freely.
--
-- Every row below a menu carries menu_id, and the menu carries the branch.
-- To check that a row belongs to a branch, join it to its menu.
--
-- First version, from the technical design's table list. GOO-127 and GOO-152
-- build the endpoints and may still change these tables with the phase 1
-- contract.

-- +goose Up

CREATE TABLE menus (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- No branch: a shared menu.
    branch_id      uuid REFERENCES branches (id),
    -- The shared menu a branch's copy was made from, if any.
    source_menu_id uuid REFERENCES menus (id),
    name           text        NOT NULL CHECK (btrim(name) <> ''),
    active         boolean     NOT NULL DEFAULT true,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),

    -- Only a branch's copy has a source.
    CONSTRAINT menus_only_a_copy_has_a_source
        CHECK (source_menu_id IS NULL OR branch_id IS NOT NULL)
);

-- A branch serves from one menu.
CREATE UNIQUE INDEX menus_branch_id_key ON menus (branch_id) WHERE branch_id IS NOT NULL AND active;
CREATE INDEX menus_source_menu_id_idx ON menus (source_menu_id);

CREATE TRIGGER menus_set_updated_at
    BEFORE UPDATE ON menus
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE menu_categories (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_id    uuid        NOT NULL REFERENCES menus (id),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    name_am    text,
    sort_order integer     NOT NULL DEFAULT 0,
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT menu_categories_id_menu_key UNIQUE (id, menu_id)
);

CREATE INDEX menu_categories_menu_id_idx ON menu_categories (menu_id);

CREATE TRIGGER menu_categories_set_updated_at
    BEFORE UPDATE ON menu_categories
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE menu_items (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_id     uuid        NOT NULL REFERENCES menus (id),
    category_id uuid        NOT NULL,
    name        text        NOT NULL CHECK (btrim(name) <> ''),
    name_am     text,
    -- In cents, VAT included. An item with sizes is sold at a size's price.
    price_cents bigint      NOT NULL CHECK (price_cents >= 0),
    -- The stored photo's random file name. The photo is on the disk.
    photo       text,
    sold_out    boolean     NOT NULL DEFAULT false,
    sort_order  integer     NOT NULL DEFAULT 0,
    active      boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT menu_items_id_menu_key UNIQUE (id, menu_id),
    CONSTRAINT menu_items_category_in_same_menu
        FOREIGN KEY (category_id, menu_id) REFERENCES menu_categories (id, menu_id)
);

CREATE INDEX menu_items_menu_id_idx ON menu_items (menu_id);
CREATE INDEX menu_items_category_id_idx ON menu_items (category_id);

CREATE TRIGGER menu_items_set_updated_at
    BEFORE UPDATE ON menu_items
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A size has its own price: small macchiato, large macchiato.
CREATE TABLE item_sizes (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_id     uuid        NOT NULL REFERENCES menus (id),
    item_id     uuid        NOT NULL,
    name        text        NOT NULL CHECK (btrim(name) <> ''),
    name_am     text,
    price_cents bigint      NOT NULL CHECK (price_cents >= 0),
    sort_order  integer     NOT NULL DEFAULT 0,
    active      boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT item_sizes_item_in_same_menu
        FOREIGN KEY (item_id, menu_id) REFERENCES menu_items (id, menu_id)
);

CREATE INDEX item_sizes_item_id_idx ON item_sizes (item_id);

CREATE TRIGGER item_sizes_set_updated_at
    BEFORE UPDATE ON item_sizes
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- An option adds to the price, possibly nothing: no onion, extra injera.
CREATE TABLE item_options (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    menu_id           uuid        NOT NULL REFERENCES menus (id),
    item_id           uuid        NOT NULL,
    name              text        NOT NULL CHECK (btrim(name) <> ''),
    name_am           text,
    extra_price_cents bigint      NOT NULL DEFAULT 0 CHECK (extra_price_cents >= 0),
    sort_order        integer     NOT NULL DEFAULT 0,
    active            boolean     NOT NULL DEFAULT true,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT item_options_item_in_same_menu
        FOREIGN KEY (item_id, menu_id) REFERENCES menu_items (id, menu_id)
);

CREATE INDEX item_options_item_id_idx ON item_options (item_id);

CREATE TRIGGER item_options_set_updated_at
    BEFORE UPDATE ON item_options
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE item_options;
DROP TABLE item_sizes;
DROP TABLE menu_items;
DROP TABLE menu_categories;
DROP TABLE menus;
