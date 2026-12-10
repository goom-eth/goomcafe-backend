-- Where each row of a branch's menu copy came from.
--
-- A shared menu is given to a branch as a copy (GOO-127). Given again, it
-- adds only what is new (point 9 of the backend plan): the categories,
-- items, sizes and options the copy does not have yet. source_id is the row
-- of the shared menu that a copied row was made from, so that "new" means
-- "no row of the copy came from it". A row the branch made itself has none.
--
-- A branch's own edits never touch source_id: a renamed or repriced copy is
-- still the copy of the same row, and is not added a second time.

-- +goose Up

ALTER TABLE menu_categories ADD COLUMN source_id uuid REFERENCES menu_categories (id);
ALTER TABLE menu_items      ADD COLUMN source_id uuid REFERENCES menu_items (id);
ALTER TABLE item_sizes      ADD COLUMN source_id uuid REFERENCES item_sizes (id);
ALTER TABLE item_options    ADD COLUMN source_id uuid REFERENCES item_options (id);

-- A menu holds at most one copy of each row.
CREATE UNIQUE INDEX menu_categories_menu_source_key ON menu_categories (menu_id, source_id) WHERE source_id IS NOT NULL;
CREATE UNIQUE INDEX menu_items_menu_source_key      ON menu_items (menu_id, source_id)      WHERE source_id IS NOT NULL;
CREATE UNIQUE INDEX item_sizes_menu_source_key      ON item_sizes (menu_id, source_id)      WHERE source_id IS NOT NULL;
CREATE UNIQUE INDEX item_options_menu_source_key    ON item_options (menu_id, source_id)    WHERE source_id IS NOT NULL;

-- +goose Down
ALTER TABLE item_options    DROP COLUMN source_id;
ALTER TABLE item_sizes      DROP COLUMN source_id;
ALTER TABLE menu_items      DROP COLUMN source_id;
ALTER TABLE menu_categories DROP COLUMN source_id;
