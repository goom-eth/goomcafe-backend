-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- --- Menus ---------------------------------------------------------------------

-- name: ListAllMenus :many
SELECT id, branch_id, source_menu_id, name, active
FROM menus
ORDER BY name, id;

-- name: ListMenusForBranch :many
-- The shared menus, and the menus of one branch.
SELECT id, branch_id, source_menu_id, name, active
FROM menus
WHERE branch_id IS NULL OR branch_id = $1
ORDER BY name, id;

-- name: CreateMenu :one
INSERT INTO menus (branch_id, name)
VALUES ($1, $2)
RETURNING id, branch_id, source_menu_id, name, active;

-- name: GetMenu :one
SELECT id, branch_id, source_menu_id, name, active
FROM menus
WHERE id = $1;

-- name: GetMenuForUpdate :one
SELECT id, branch_id, source_menu_id, name, active
FROM menus
WHERE id = $1
FOR UPDATE;

-- name: GetBranchMenu :one
-- The menu a branch serves from: its menu that is switched on.
SELECT id, branch_id, source_menu_id, name, active
FROM menus
WHERE branch_id = $1 AND active;

-- name: UpdateMenu :one
UPDATE menus
SET name = $2, active = $3
WHERE id = $1
RETURNING id, branch_id, source_menu_id, name, active;

-- --- What is on a menu -------------------------------------------------------------

-- name: ListCategories :many
SELECT id, menu_id, name, name_am, sort_order, active
FROM menu_categories
WHERE menu_id = $1
ORDER BY sort_order, name, id;

-- name: ListItems :many
-- In the order the menu shows them: by category, then within it.
SELECT i.id, i.menu_id, i.category_id, i.name, i.name_am, i.price_cents, i.photo, i.sold_out, i.sort_order, i.active
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
WHERE i.menu_id = $1
ORDER BY c.sort_order, c.name, c.id, i.sort_order, i.name, i.id;

-- name: ListSizes :many
SELECT id, item_id, name, name_am, price_cents, sort_order, active
FROM item_sizes
WHERE menu_id = $1
ORDER BY sort_order, name, id;

-- name: ListOptions :many
SELECT id, item_id, name, name_am, extra_price_cents, sort_order, active
FROM item_options
WHERE menu_id = $1
ORDER BY sort_order, name, id;

-- --- Categories ----------------------------------------------------------------

-- name: NextCategorySortOrder :one
SELECT COALESCE(MAX(sort_order) + 1, 0)::integer
FROM menu_categories
WHERE menu_id = $1;

-- name: CreateCategory :one
INSERT INTO menu_categories (menu_id, name, name_am, sort_order)
VALUES ($1, $2, $3, $4)
RETURNING id, menu_id, name, name_am, sort_order, active;

-- name: GetCategoryForUpdate :one
-- A category, locked, with the branch of its menu (none for a shared menu).
SELECT c.id, c.menu_id, c.name, c.name_am, c.sort_order, c.active, m.branch_id
FROM menu_categories c
JOIN menus m ON m.id = c.menu_id
WHERE c.id = $1
FOR UPDATE OF c;

-- name: UpdateCategory :one
UPDATE menu_categories
SET name = $2, name_am = $3, sort_order = $4, active = $5
WHERE id = $1
RETURNING id, menu_id, name, name_am, sort_order, active;

-- name: CategoryIsOnMenu :one
SELECT EXISTS (SELECT 1 FROM menu_categories WHERE id = $1 AND menu_id = $2);

-- --- Items ---------------------------------------------------------------------

-- name: NextItemSortOrder :one
SELECT COALESCE(MAX(sort_order) + 1, 0)::integer
FROM menu_items
WHERE category_id = $1;

-- name: CreateItem :one
INSERT INTO menu_items (menu_id, category_id, name, name_am, price_cents, sort_order)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, menu_id, category_id, name, name_am, price_cents, photo, sold_out, sort_order, active;

-- name: GetItemForUpdate :one
-- An item, locked, with the branch of its menu (none for a shared menu).
SELECT i.id, i.menu_id, i.category_id, i.name, i.name_am, i.price_cents, i.photo, i.sold_out, i.sort_order, i.active, m.branch_id
FROM menu_items i
JOIN menus m ON m.id = i.menu_id
WHERE i.id = $1
FOR UPDATE OF i;

-- name: UpdateItem :one
UPDATE menu_items
SET category_id = $2, name = $3, name_am = $4, price_cents = $5, sold_out = $6, sort_order = $7, active = $8
WHERE id = $1
RETURNING id, menu_id, category_id, name, name_am, price_cents, photo, sold_out, sort_order, active;

-- name: ListItemSizes :many
SELECT id, item_id, name, name_am, price_cents, sort_order, active
FROM item_sizes
WHERE item_id = $1
ORDER BY sort_order, name, id;

-- name: ListItemOptions :many
SELECT id, item_id, name, name_am, extra_price_cents, sort_order, active
FROM item_options
WHERE item_id = $1
ORDER BY sort_order, name, id;

-- name: SetItemPhoto :one
UPDATE menu_items
SET photo = $2
WHERE id = $1
RETURNING id, menu_id, category_id, name, name_am, price_cents, photo, sold_out, sort_order, active;

-- --- Sizes and options -----------------------------------------------------------

-- name: NextSizeSortOrder :one
SELECT COALESCE(MAX(sort_order) + 1, 0)::integer
FROM item_sizes
WHERE item_id = $1;

-- name: CreateSize :one
INSERT INTO item_sizes (menu_id, item_id, name, name_am, price_cents, sort_order)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, item_id, name, name_am, price_cents, sort_order, active;

-- name: GetSizeForUpdate :one
-- A size, locked, with the branch of its menu (none for a shared menu).
SELECT s.id, s.item_id, s.name, s.name_am, s.price_cents, s.sort_order, s.active, m.branch_id
FROM item_sizes s
JOIN menus m ON m.id = s.menu_id
WHERE s.id = $1
FOR UPDATE OF s;

-- name: UpdateSize :one
UPDATE item_sizes
SET name = $2, name_am = $3, price_cents = $4, sort_order = $5, active = $6
WHERE id = $1
RETURNING id, item_id, name, name_am, price_cents, sort_order, active;

-- name: NextOptionSortOrder :one
SELECT COALESCE(MAX(sort_order) + 1, 0)::integer
FROM item_options
WHERE item_id = $1;

-- name: CreateOption :one
INSERT INTO item_options (menu_id, item_id, name, name_am, extra_price_cents, sort_order)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, item_id, name, name_am, extra_price_cents, sort_order, active;

-- name: GetOptionForUpdate :one
-- An option, locked, with the branch of its menu (none for a shared menu).
SELECT o.id, o.item_id, o.name, o.name_am, o.extra_price_cents, o.sort_order, o.active, m.branch_id
FROM item_options o
JOIN menus m ON m.id = o.menu_id
WHERE o.id = $1
FOR UPDATE OF o;

-- name: UpdateOption :one
UPDATE item_options
SET name = $2, name_am = $3, extra_price_cents = $4, sort_order = $5, active = $6
WHERE id = $1
RETURNING id, item_id, name, name_am, extra_price_cents, sort_order, active;

-- --- Giving a shared menu to a branch --------------------------------------------

-- name: GetBranchMenuForUpdate :one
-- The branch's menu that is switched on, locked: two gifts to one branch
-- wait for each other.
SELECT id, source_menu_id
FROM menus
WHERE branch_id = $1 AND active
FOR UPDATE;

-- name: CreateCopy :one
INSERT INTO menus (branch_id, source_menu_id, name)
VALUES ($1, $2, $3)
RETURNING id;

-- name: CopyNewCategories :exec
-- Into a copy, the shared menu's categories that are switched on and that
-- the copy does not have yet.
INSERT INTO menu_categories (menu_id, source_id, name, name_am, sort_order, kind)
SELECT sqlc.arg(copy_id)::uuid, c.id, c.name, c.name_am, c.sort_order, c.kind
FROM menu_categories c
WHERE c.menu_id = sqlc.arg(shared_id)::uuid
  AND c.active
  AND NOT EXISTS (SELECT 1 FROM menu_categories k WHERE k.menu_id = sqlc.arg(copy_id)::uuid AND k.source_id = c.id);

-- name: CopyNewItems :execrows
-- Into a copy, the shared menu's items that are switched on, in a category
-- that is, and that the copy does not have yet. Each goes into the copy of
-- its category, wherever the branch has put that.
INSERT INTO menu_items (menu_id, category_id, source_id, name, name_am, price_cents, photo, sort_order)
SELECT sqlc.arg(copy_id)::uuid, k.id, i.id, i.name, i.name_am, i.price_cents, i.photo, i.sort_order
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id AND c.active
JOIN menu_categories k ON k.menu_id = sqlc.arg(copy_id)::uuid AND k.source_id = c.id
WHERE i.menu_id = sqlc.arg(shared_id)::uuid
  AND i.active
  AND NOT EXISTS (SELECT 1 FROM menu_items x WHERE x.menu_id = sqlc.arg(copy_id)::uuid AND x.source_id = i.id);

-- name: CopyNewSizes :exec
-- Into a copy, the sizes that are switched on, of items the copy has, that
-- the copy does not have yet.
INSERT INTO item_sizes (menu_id, item_id, source_id, name, name_am, price_cents, sort_order)
SELECT sqlc.arg(copy_id)::uuid, x.id, s.id, s.name, s.name_am, s.price_cents, s.sort_order
FROM item_sizes s
JOIN menu_items x ON x.menu_id = sqlc.arg(copy_id)::uuid AND x.source_id = s.item_id
WHERE s.menu_id = sqlc.arg(shared_id)::uuid
  AND s.active
  AND NOT EXISTS (SELECT 1 FROM item_sizes y WHERE y.menu_id = sqlc.arg(copy_id)::uuid AND y.source_id = s.id);

-- name: CopyNewOptions :exec
-- As CopyNewSizes, for options.
INSERT INTO item_options (menu_id, item_id, source_id, name, name_am, extra_price_cents, sort_order)
SELECT sqlc.arg(copy_id)::uuid, x.id, o.id, o.name, o.name_am, o.extra_price_cents, o.sort_order
FROM item_options o
JOIN menu_items x ON x.menu_id = sqlc.arg(copy_id)::uuid AND x.source_id = o.item_id
WHERE o.menu_id = sqlc.arg(shared_id)::uuid
  AND o.active
  AND NOT EXISTS (SELECT 1 FROM item_options y WHERE y.menu_id = sqlc.arg(copy_id)::uuid AND y.source_id = o.id);

-- --- The staff pages' menu (/manage/, docs/WEB-MENU-STOCK.md) ----------------------

-- name: MakeCafeMenu :execrows
-- The cafe menu, made once: two first calls at once make one, and only
-- that one counts a row.
INSERT INTO menus (name, cafe_menu)
VALUES ($1, true)
ON CONFLICT (cafe_menu) WHERE cafe_menu DO NOTHING;

-- name: GetCafeMenuForUpdate :one
-- Locked, so that the cafe menu's changes and the copies they reach wait
-- for each other.
SELECT id, name
FROM menus
WHERE cafe_menu
FOR UPDATE;

-- name: GetCafeMenu :one
SELECT id, name
FROM menus
WHERE cafe_menu;

-- name: CafeCopies :many
-- The branches' menus switched on that follow the cafe menu.
SELECT id, branch_id
FROM menus
WHERE source_menu_id = sqlc.arg(cafe_id)::uuid AND active AND branch_id IS NOT NULL
ORDER BY id;

-- name: BranchesWithNoMenu :many
-- The branches switched on that have no menu switched on.
SELECT b.id
FROM branches b
WHERE b.active
  AND NOT EXISTS (SELECT 1 FROM menus m WHERE m.branch_id = b.id AND m.active)
ORDER BY b.id;

-- name: ManageCategories :many
SELECT id, source_id, name, name_am, sort_order, active, kind
FROM menu_categories
WHERE menu_id = $1
ORDER BY sort_order, name, id;

-- name: SyncCopyCategories :exec
-- Every copy of a cafe category takes its names, order and switch.
UPDATE menu_categories
SET name = $2, name_am = $3, sort_order = $4, active = $5
WHERE source_id = $1;

-- name: SetCategoryKind :exec
-- A cafe category, and every copy of it, holds food or drinks.
UPDATE menu_categories
SET kind = @kind
WHERE (id = @id::uuid OR source_id = @id::uuid) AND kind <> @kind;

-- name: CopyCategoryOf :one
-- A menu's copy of a cafe category.
SELECT id
FROM menu_categories
WHERE menu_id = $1 AND source_id = $2;

-- name: ActiveItemsIn :one
-- The dishes switched on in a cafe category and in every copy of it.
SELECT count(*)
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
WHERE i.active AND (c.id = sqlc.arg(category_id)::uuid OR c.source_id = sqlc.arg(category_id)::uuid);

-- name: MoveItemsTo :exec
-- Every dish of a category moves to another of the same menu.
UPDATE menu_items
SET category_id = sqlc.arg(to_id)::uuid
WHERE category_id = sqlc.arg(from_id)::uuid;

-- name: ManageItems :many
-- In the order the menu shows them, with the cafe category each is in.
SELECT i.id, i.menu_id, i.category_id, COALESCE(c.source_id, c.id)::uuid AS shown_category_id,
       i.source_id, i.name, i.name_am, i.description, i.description_am, i.price_cents, i.photo,
       i.fasting, i.tags, i.popular, i.option_choice, i.changed, i.sold_out, i.sort_order, i.active
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
WHERE i.menu_id = $1
ORDER BY c.sort_order, c.name, c.id, i.sort_order, i.name, i.id;

-- name: ManageItemForUpdate :one
-- A dish, locked, with its menu's branch (none for a shared menu).
SELECT i.id, i.menu_id, i.category_id, COALESCE(c.source_id, c.id)::uuid AS shown_category_id,
       i.source_id, i.name, i.name_am, i.description, i.description_am, i.price_cents, i.photo,
       i.fasting, i.tags, i.popular, i.option_choice, i.changed, i.sold_out, i.sort_order, i.active,
       m.branch_id
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
JOIN menus m ON m.id = i.menu_id
WHERE i.id = $1
FOR UPDATE OF i;

-- name: CopiesOfItem :many
-- The copies of a cafe dish on the branches' menus, locked.
SELECT i.id, i.menu_id, i.category_id, COALESCE(c.source_id, c.id)::uuid AS shown_category_id,
       i.source_id, i.name, i.name_am, i.description, i.description_am, i.price_cents, i.photo,
       i.fasting, i.tags, i.popular, i.option_choice, i.changed, i.sold_out, i.sort_order, i.active,
       m.branch_id
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
JOIN menus m ON m.id = i.menu_id
WHERE i.source_id = $1
ORDER BY i.id
FOR UPDATE OF i;

-- name: ManageCreateItem :one
INSERT INTO menu_items (menu_id, category_id, source_id, name, name_am, description, description_am,
                        price_cents, photo, fasting, tags, popular, option_choice, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING id;

-- name: ManageUpdateItem :exec
UPDATE menu_items
SET category_id = $2, name = $3, name_am = $4, description = $5, description_am = $6,
    price_cents = $7, photo = $8, fasting = $9, tags = $10, popular = $11, option_choice = $12,
    changed = $13, active = $14
WHERE id = $1;

-- name: SetSoldOut :exec
UPDATE menu_items
SET sold_out = $2
WHERE id = $1;

-- name: ManageSizes :many
-- An item's sizes, switched off too, with the cafe size each copies.
SELECT id, source_id, name, name_am, price_cents, sort_order, active
FROM item_sizes
WHERE item_id = $1
ORDER BY sort_order, name, id;

-- name: ManageSizesOfMenu :many
SELECT id, item_id, name, name_am, price_cents, sort_order, active
FROM item_sizes
WHERE menu_id = $1 AND active
ORDER BY sort_order, name, id;

-- name: ManageCreateSize :exec
INSERT INTO item_sizes (menu_id, item_id, source_id, name, name_am, price_cents, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ManageUpdateSize :exec
UPDATE item_sizes
SET source_id = $2, name = $3, name_am = $4, price_cents = $5, sort_order = $6, active = $7
WHERE id = $1;

-- name: ManageOptions :many
SELECT id, source_id, name, name_am, extra_price_cents, sort_order, active
FROM item_options
WHERE item_id = $1
ORDER BY sort_order, name, id;

-- name: ManageOptionsOfMenu :many
SELECT id, item_id, name, name_am, extra_price_cents, sort_order, active
FROM item_options
WHERE menu_id = $1 AND active
ORDER BY sort_order, name, id;

-- name: ManageCreateOption :exec
INSERT INTO item_options (menu_id, item_id, source_id, name, name_am, extra_price_cents, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ManageUpdateOption :exec
UPDATE item_options
SET source_id = $2, name = $3, name_am = $4, extra_price_cents = $5, sort_order = $6, active = $7
WHERE id = $1;

-- name: CopyNewCafeItems :many
-- As CopyNewItems, with what the staff pages add to a dish. Answers the new
-- copies, so that their sizes and options follow.
INSERT INTO menu_items (menu_id, category_id, source_id, name, name_am, description, description_am,
                        price_cents, photo, fasting, tags, popular, option_choice, sort_order)
SELECT sqlc.arg(copy_id)::uuid, k.id, i.id, i.name, i.name_am, i.description, i.description_am,
       i.price_cents, i.photo, i.fasting, i.tags, i.popular, i.option_choice, i.sort_order
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id AND c.active
JOIN menu_categories k ON k.menu_id = sqlc.arg(copy_id)::uuid AND k.source_id = c.id
WHERE i.menu_id = sqlc.arg(shared_id)::uuid
  AND i.active
  AND NOT EXISTS (SELECT 1 FROM menu_items x WHERE x.menu_id = sqlc.arg(copy_id)::uuid AND x.source_id = i.id)
RETURNING id;

-- name: CafeMenuHasDishes :one
-- Whether the cafe menu offers a dish: only then is a new branch given its
-- copy (an owner who builds menus with the older /menus gives them there).
SELECT EXISTS (SELECT 1 FROM menu_items WHERE menu_id = @menu_id::uuid AND active)::bool;
