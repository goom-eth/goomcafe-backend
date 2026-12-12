-- Ingredients and recipes (GOO-47). The ingredients and recipe_lines
-- tables are this feature's; it reads the menus and changes nothing of
-- them.

-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- --- Ingredients -----------------------------------------------------------------

-- name: ListIngredients :many
-- Every ingredient of a branch, switched off or not, by name.
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE branch_id = $1
ORDER BY lower(name), id;

-- name: CreateIngredient :one
INSERT INTO ingredients (branch_id, name, name_am, unit, warn_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, branch_id, name, name_am, unit, warn_at, stock, active;

-- name: GetIngredientForUpdate :one
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE id = $1
FOR UPDATE;

-- name: UpdateIngredient :one
UPDATE ingredients
SET name = $2, name_am = $3, warn_at = $4, active = $5
WHERE id = $1
RETURNING id, branch_id, name, name_am, unit, warn_at, stock, active;

-- name: IngredientBranch :one
SELECT branch_id FROM ingredients WHERE id = $1;

-- name: IngredientInUse :one
SELECT EXISTS (SELECT 1 FROM recipe_lines WHERE ingredient_id = $1);

-- name: ShareIngredients :many
-- The branch's ingredients among ids, locked until the transaction ends, so
-- that none is switched off while a recipe starts using it. Locked in the
-- order of their IDs, as the movements lock them (migration 00029).
SELECT id, name, unit, active
FROM ingredients
WHERE id = ANY(@ids::uuid[]) AND branch_id = @branch_id
ORDER BY id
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

-- --- Movements -------------------------------------------------------------------

-- name: ConfirmedLines :many
-- The confirmed lines among ids, with what was chosen of each, and the
-- branch of their order.
SELECT i.id, i.item_id, i.size_id, i.options, i.quantity, o.branch_id
FROM order_items i
JOIN orders o ON o.id = i.order_id
WHERE i.id = ANY(@ids::uuid[]) AND i.state = 'confirmed'
ORDER BY i.id;

-- name: LineTook :many
-- What a line's movements took off and have not put back yet, per
-- ingredient: negative, or nothing.
SELECT ingredient_id, sum(amount)::bigint AS amount
FROM stock_movements
WHERE order_item_id = $1
GROUP BY ingredient_id
HAVING sum(amount) < 0
ORDER BY ingredient_id;

-- name: LockIngredients :many
-- Ingredients, locked until the transaction ends, in the order of their
-- IDs: every transaction that writes movements locks them so, and before it
-- records an event, so that none waits for another in a circle.
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE id = ANY(@ids::uuid[])
ORDER BY id
FOR NO KEY UPDATE;

-- name: AddMovement :one
-- A movement, in the ingredient's branch. The trigger adds it to the
-- ingredient's stock.
INSERT INTO stock_movements (branch_id, ingredient_id, kind, amount, counted, order_item_id, entry_id, note, staff_id, at)
SELECT g.branch_id, g.id, @kind::text, @amount::bigint, sqlc.narg(counted)::bigint, sqlc.narg(order_item_id)::uuid,
       sqlc.narg(entry_id)::uuid, sqlc.narg(note)::text, @staff_id::uuid, @at::timestamptz
FROM ingredients g
WHERE g.id = @ingredient_id::uuid
RETURNING id, ingredient_id, kind, amount, counted, order_item_id, entry_id, note, staff_id, at;

-- name: AddEntry :one
INSERT INTO stock_entries (branch_id, kind, note, staff_id, at)
VALUES (@branch_id, @kind, sqlc.narg(note), @staff_id, @at)
RETURNING id, kind, note, staff_id, at;

-- name: GetIngredient :one
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE id = $1;

-- name: IngredientMovements :many
-- One page of an ingredient's movements, newest first: those written
-- before seq before.
SELECT id, seq, ingredient_id, kind, amount, counted, order_item_id, entry_id, note, staff_id, at
FROM stock_movements
WHERE ingredient_id = @ingredient_id AND seq < @before::bigint
ORDER BY seq DESC
LIMIT @max_rows::integer;

-- --- Warnings --------------------------------------------------------------------

-- name: LowIngredients :many
-- The branch's switched-on ingredients at their warning level or below, by
-- name.
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE branch_id = $1 AND active AND stock <= warn_at
ORDER BY lower(name), id;

-- name: ItemsUsing :many
-- The items switched on, of a menu switched on, whose recipe uses each of
-- the ingredients: their own lines, a size's or an option's that takes some.
SELECT DISTINCT l.ingredient_id, i.id AS item_id, i.name, i.name_am
FROM recipe_lines l
JOIN menu_items i ON i.id = l.item_id
JOIN menus m ON m.id = l.menu_id
WHERE l.ingredient_id = ANY(@ids::uuid[]) AND l.amount > 0 AND i.active AND m.active
ORDER BY l.ingredient_id, i.name, i.id;

-- --- What the stock says of a serving (GOO-93) ------------------------------------

-- name: RecipeLinesOf :many
-- The recipe lines of the items, as Levels combines them (point 22).
SELECT item_id, size_id, option_id, ingredient_id, amount
FROM recipe_lines
WHERE branch_id = @branch_id::uuid AND item_id = ANY(@item_ids::uuid[]);

-- name: CountedIngredients :many
-- The branch's ingredients that are switched on: the ones the stock counts.
SELECT id, stock, warn_at
FROM ingredients
WHERE branch_id = $1 AND active;
