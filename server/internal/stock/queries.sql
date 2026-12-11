-- Ingredients and recipes (GOO-47). The ingredients and recipe_lines
-- tables are this feature's; it reads the menus and changes nothing of
-- them.

-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- --- Ingredients -----------------------------------------------------------------

-- name: ListIngredients :many
-- Every ingredient of a branch, switched off or not, by name.
SELECT id, branch_id, name, name_am, unit, warn_at, active
FROM ingredients
WHERE branch_id = $1
ORDER BY lower(name), id;

-- name: CreateIngredient :one
INSERT INTO ingredients (branch_id, name, name_am, unit, warn_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, branch_id, name, name_am, unit, warn_at, active;

-- name: GetIngredientForUpdate :one
SELECT id, branch_id, name, name_am, unit, warn_at, active
FROM ingredients
WHERE id = $1
FOR UPDATE;

-- name: UpdateIngredient :one
UPDATE ingredients
SET name = $2, name_am = $3, warn_at = $4, active = $5
WHERE id = $1
RETURNING id, branch_id, name, name_am, unit, warn_at, active;

-- name: IngredientInUse :one
SELECT EXISTS (SELECT 1 FROM recipe_lines WHERE ingredient_id = $1);

-- name: ShareIngredients :many
-- The branch's ingredients among ids, locked until the transaction ends, so
-- that none is switched off while a recipe starts using it.
SELECT id, name, unit, active
FROM ingredients
WHERE id = ANY(@ids::uuid[]) AND branch_id = @branch_id
FOR SHARE;

-- --- Recipes ---------------------------------------------------------------------

-- name: LockItem :one
-- An item, locked, with its menu and the menu's branch (none for a shared
-- menu).
SELECT i.id, i.menu_id, m.branch_id
FROM menu_items i
JOIN menus m ON m.id = i.menu_id
WHERE i.id = $1
FOR UPDATE OF i;

-- name: GetItem :one
-- An item, with the branch of its menu (none for a shared menu).
SELECT i.id, m.branch_id
FROM menu_items i
JOIN menus m ON m.id = i.menu_id
WHERE i.id = $1;

-- name: LockSize :one
-- A size, locked, with its item, its menu and the menu's branch.
SELECT s.id, s.item_id, s.menu_id, m.branch_id
FROM item_sizes s
JOIN menus m ON m.id = s.menu_id
WHERE s.id = $1
FOR UPDATE OF s;

-- name: LockOption :one
-- An option, locked, with its item, its menu and the menu's branch.
SELECT o.id, o.item_id, o.menu_id, m.branch_id
FROM item_options o
JOIN menus m ON m.id = o.menu_id
WHERE o.id = $1
FOR UPDATE OF o;

-- name: ItemSizes :many
-- An item's sizes, switched off or not, in the menu's order.
SELECT id, name FROM item_sizes WHERE item_id = $1 ORDER BY sort_order, name, id;

-- name: ItemOptions :many
-- An item's options, switched off or not, in the menu's order.
SELECT id, name FROM item_options WHERE item_id = $1 ORDER BY sort_order, name, id;

-- name: ItemLines :many
-- Every line of an item's recipe: its own, its sizes' and its options',
-- each list by ingredient name.
SELECT l.size_id, l.option_id, l.ingredient_id, g.name, g.unit, l.amount
FROM recipe_lines l
JOIN ingredients g ON g.id = l.ingredient_id
WHERE l.item_id = $1
ORDER BY lower(g.name), g.id;

-- name: ClearLines :exec
-- One list of an item's recipe: the item's own (no size, no option), a
-- size's, or an option's.
DELETE FROM recipe_lines
WHERE item_id = @item_id::uuid
  AND size_id IS NOT DISTINCT FROM sqlc.narg(size_id)::uuid
  AND option_id IS NOT DISTINCT FROM sqlc.narg(option_id)::uuid;

-- name: AddLines :exec
INSERT INTO recipe_lines (branch_id, menu_id, item_id, size_id, option_id, ingredient_id, amount)
SELECT @branch_id::uuid, @menu_id::uuid, @item_id::uuid, sqlc.narg(size_id)::uuid, sqlc.narg(option_id)::uuid,
       unnest(@ingredient_ids::uuid[]), unnest(@amounts::bigint[]);

-- name: OneItemUses :many
-- What one item sold uses (point 22): a size's lines, when it has any,
-- in place of the item's; each option's added. Added up per ingredient, and
-- an ingredient that comes to zero or less is not used.
WITH size_lines AS (
    SELECT ingredient_id, amount
    FROM recipe_lines
    WHERE item_id = @item_id::uuid AND size_id = sqlc.narg(size_id)::uuid
), used AS (
    SELECT ingredient_id, amount FROM size_lines
    UNION ALL
    SELECT ingredient_id, amount
    FROM recipe_lines
    WHERE item_id = @item_id::uuid AND size_id IS NULL AND option_id IS NULL
      AND NOT EXISTS (SELECT 1 FROM size_lines)
    UNION ALL
    SELECT ingredient_id, amount
    FROM recipe_lines
    WHERE item_id = @item_id::uuid AND option_id = ANY(@option_ids::uuid[])
)
SELECT ingredient_id, sum(amount)::bigint AS amount
FROM used
GROUP BY ingredient_id
HAVING sum(amount) > 0
ORDER BY ingredient_id;
