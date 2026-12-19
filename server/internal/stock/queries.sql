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
-- Linked to the cafe's ingredient of its name and unit (migration 00039).
INSERT INTO ingredients (branch_id, name, name_am, unit, warn_at, cafe_ingredient_id)
VALUES ($1, $2, $3, $4, $5, $6)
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
INSERT INTO stock_movements (branch_id, ingredient_id, kind, amount, counted, order_item_id, entry_id, note, staff_id, at,
                             transfer_id, portions)
SELECT g.branch_id, g.id, @kind::text, @amount::bigint, sqlc.narg(counted)::bigint, sqlc.narg(order_item_id)::uuid,
       sqlc.narg(entry_id)::uuid, sqlc.narg(note)::text, @staff_id::uuid, @at::timestamptz,
       sqlc.narg(transfer_id)::uuid, sqlc.narg(portions)::integer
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
-- name. One never recorded is unknown, not low (migration 00039).
SELECT id, branch_id, name, name_am, unit, warn_at, stock, active
FROM ingredients
WHERE branch_id = $1 AND active AND recorded AND stock <= warn_at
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
-- The branch's ingredients that are switched on and recorded: the ones the
-- stock counts.
SELECT id, stock, warn_at
FROM ingredients
WHERE branch_id = $1 AND active AND recorded;

-- ---- The staff pages' stock (/manage/, migration 00039) ----------------------------

-- name: CafeIngredients :many
-- The cafe's ingredients switched on, by name.
SELECT id, name, name_am, unit, kind, unit_name, unit_name_am, packs
FROM cafe_ingredients
WHERE active
ORDER BY lower(name), id;

-- name: CafeIngredientForUpdate :one
SELECT id, name, name_am, unit, kind, active, unit_name, unit_name_am, packs
FROM cafe_ingredients
WHERE id = $1
FOR UPDATE;

-- name: CafeIngredientNamed :one
-- The cafe's ingredient of a name, switched on.
SELECT id, name, name_am, unit, kind
FROM cafe_ingredients
WHERE active AND lower(name) = lower(@name::text);

-- name: CreateCafeIngredient :one
INSERT INTO cafe_ingredients (name, name_am, unit, kind, unit_name, unit_name_am, packs)
VALUES (@name, sqlc.narg(name_am), @unit, @kind, sqlc.narg(unit_name), sqlc.narg(unit_name_am), @packs)
RETURNING id;

-- name: UpdateCafeIngredient :exec
UPDATE cafe_ingredients SET name = @name, name_am = sqlc.narg(name_am), unit = @unit,
    unit_name = sqlc.narg(unit_name), unit_name_am = sqlc.narg(unit_name_am), packs = @packs
WHERE id = @id;

-- name: CafeIngredientUsed :one
-- Whether stock was ever counted of the ingredient in a branch, or a recipe
-- uses it: then its unit only changes within its base (g and kg, ml and l).
SELECT EXISTS (SELECT 1 FROM ingredients i WHERE i.cafe_ingredient_id = @id::uuid
                 AND (EXISTS (SELECT 1 FROM stock_movements m WHERE m.ingredient_id = i.id)
                      OR EXISTS (SELECT 1 FROM recipe_lines l WHERE l.ingredient_id = i.id)))
    OR EXISTS (SELECT 1 FROM cafe_recipe_lines c WHERE c.ingredient_id = @id::uuid)
    OR EXISTS (SELECT 1 FROM stock_transfers t WHERE t.ingredient_id = @id::uuid) AS used;

-- name: RenameBranchRows :exec
-- Every branch's row of a cafe ingredient takes its names, and its unit when
-- the base unit changed (allowed only while nothing counts or uses it).
UPDATE ingredients SET name = @name, name_am = sqlc.narg(name_am), unit = @unit
WHERE cafe_ingredient_id = @cafe_ingredient_id
  AND (name <> @name OR name_am IS DISTINCT FROM sqlc.narg(name_am) OR unit <> @unit);

-- name: BranchRow :one
-- A branch's row of a cafe ingredient, switched on.
SELECT id FROM ingredients
WHERE branch_id = @branch_id AND cafe_ingredient_id = @cafe_ingredient_id AND active;

-- name: MakeBranchRow :one
-- A branch's row of a cafe ingredient it never had: not counted until its
-- first movement.
INSERT INTO ingredients (branch_id, name, name_am, unit, cafe_ingredient_id, recorded)
SELECT @branch_id, c.name, c.name_am,
       CASE c.unit WHEN 'kg' THEN 'g' WHEN 'l' THEN 'ml' ELSE c.unit END, c.id, false
FROM cafe_ingredients c
WHERE c.id = @cafe_ingredient_id
RETURNING id;

-- name: ActiveBranch :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1 AND active) AS active;

-- name: ActiveBranches :many
SELECT id FROM branches WHERE active ORDER BY name, id;

-- name: BranchName :one
SELECT name FROM branches WHERE id = $1;

-- ---- Recipes

-- name: CafeDish :one
-- A dish of the cafe menu, switched on.
SELECT i.id
FROM menu_items i JOIN menus m ON m.id = i.menu_id
WHERE i.id = $1 AND m.cafe_menu AND i.active;

-- name: BranchMenu :one
-- The branch's copy of the cafe menu, switched on.
SELECT m.id
FROM menus m JOIN menus c ON c.id = m.source_menu_id AND c.cafe_menu
WHERE m.branch_id = $1 AND m.active;

-- name: BranchAnyMenu :one
-- Whether the branch serves a menu switched on, a copy of the cafe menu or not.
SELECT EXISTS (SELECT 1 FROM menus WHERE branch_id = $1 AND active) AS has;

-- name: BranchDish :one
-- A dish of the branch's menu switched on, by its own ID or, for a copy, by
-- the cafe dish's it copies.
SELECT i.id, i.source_id, i.own_recipe, i.menu_id
FROM menu_items i JOIN menus m ON m.id = i.menu_id
WHERE m.branch_id = @branch_id AND m.active AND i.active AND (i.id = @id OR i.source_id = @id)
ORDER BY (i.id = @id) DESC
LIMIT 1;

-- name: ItemParts :many
-- The sizes and options of an item switched on, and the cafe's each copies.
SELECT z.id, z.source_id, true AS is_size FROM item_sizes z WHERE z.item_id = @item_id::uuid AND z.active
UNION ALL
SELECT o.id, o.source_id, false AS is_size FROM item_options o WHERE o.item_id = @item_id::uuid AND o.active;

-- name: CafeRecipe :many
SELECT item_id, size_id, option_id, ingredient_id, amount
FROM cafe_recipe_lines
WHERE item_id = ANY(@item_ids::uuid[]);

-- name: ClearCafeRecipe :exec
DELETE FROM cafe_recipe_lines WHERE item_id = $1;

-- name: AddCafeRecipeLine :exec
INSERT INTO cafe_recipe_lines (item_id, size_id, option_id, ingredient_id, amount)
VALUES (@item_id, sqlc.narg(size_id), sqlc.narg(option_id), @ingredient_id, @amount);

-- name: BranchRecipe :many
-- A branch item's recipe lines, with the cafe ingredient of each.
SELECT l.id, l.size_id, l.option_id, l.ingredient_id, i.cafe_ingredient_id, l.amount
FROM recipe_lines l JOIN ingredients i ON i.id = l.ingredient_id
WHERE l.item_id = $1;

-- name: DeleteRecipeLine :exec
DELETE FROM recipe_lines WHERE id = $1;

-- name: UpdateRecipeLine :exec
UPDATE recipe_lines SET amount = @amount WHERE id = @id;

-- name: AddRecipeLine :exec
INSERT INTO recipe_lines (branch_id, menu_id, item_id, size_id, option_id, ingredient_id, amount)
VALUES (@branch_id, @menu_id, @item_id, sqlc.narg(size_id), sqlc.narg(option_id), @ingredient_id, @amount);

-- name: SetOwnRecipe :exec
UPDATE menu_items SET own_recipe = @own WHERE id = @id AND own_recipe <> @own;

-- name: FollowingCopies :many
-- The dishes of branches' copies of the cafe menu that follow the cafe's
-- recipe: all of them, or of one branch.
SELECT i.id, i.source_id, i.menu_id, m.branch_id
FROM menu_items i JOIN menus m ON m.id = i.menu_id JOIN menus c ON c.id = m.source_menu_id AND c.cafe_menu
WHERE m.active AND i.source_id IS NOT NULL AND NOT i.own_recipe
  AND (sqlc.narg(branch_id)::uuid IS NULL OR m.branch_id = sqlc.narg(branch_id)::uuid)
ORDER BY m.branch_id, i.id;

-- name: CafeUses :many
-- Which dishes of the cafe menu use each cafe ingredient.
SELECT DISTINCT l.ingredient_id, i.id, i.name, coalesce(i.name_am, '')::text AS name_am
FROM cafe_recipe_lines l JOIN menu_items i ON i.id = l.item_id
WHERE i.active AND l.amount > 0
ORDER BY l.ingredient_id, i.name, i.id;

-- name: BranchUses :many
-- Which dishes of a branch's menu use each cafe ingredient.
SELECT DISTINCT g.cafe_ingredient_id AS ingredient_id, i.id, i.name, coalesce(i.name_am, '')::text AS name_am
FROM recipe_lines l JOIN menu_items i ON i.id = l.item_id JOIN ingredients g ON g.id = l.ingredient_id
JOIN menus m ON m.id = i.menu_id
WHERE l.branch_id = $1 AND m.active AND i.active AND l.amount > 0
ORDER BY g.cafe_ingredient_id, i.name, i.id;

-- name: CafeHasRecipe :many
-- The cafe dishes that have a recipe.
SELECT DISTINCT item_id FROM cafe_recipe_lines WHERE item_id = ANY(@item_ids::uuid[]);

-- ---- The stock as the pages show it

-- name: StockLines :many
-- Every cafe ingredient switched on, with the branch's row: its stock, whether
-- it was ever recorded, what orders took of it in [day_from, day_to), what
-- was used (orders and by hand) in [use_from, use_to], and when its first
-- movement was.
SELECT c.id, c.name, coalesce(c.name_am, '')::text AS name_am, c.unit, c.kind,
       c.unit_name, c.unit_name_am, c.packs,
       coalesce(g.stock, 0)::bigint AS stock, coalesce(g.recorded, false)::boolean AS recorded,
       coalesce(g.warn_at, 0)::bigint AS warn_at,
       coalesce((SELECT -sum(m.amount) FROM stock_movements m
                 WHERE m.ingredient_id = g.id AND m.kind IN ('sold', 'cancelled')
                   AND m.at >= @day_from::timestamptz AND m.at < @day_to::timestamptz), 0)::bigint AS used,
       coalesce((SELECT -sum(m.amount) FROM stock_movements m
                 WHERE m.ingredient_id = g.id AND m.kind IN ('sold', 'cancelled', 'used')
                   AND m.at >= @use_from::timestamptz AND m.at <= @use_to::timestamptz), 0)::bigint AS use7,
       coalesce((SELECT m.at FROM stock_movements m WHERE m.ingredient_id = g.id ORDER BY m.seq LIMIT 1),
                '9999-12-31T00:00:00Z'::timestamptz)::timestamptz AS first_at
FROM cafe_ingredients c
LEFT JOIN ingredients g ON g.cafe_ingredient_id = c.id AND g.branch_id = @branch_id::uuid AND g.active
WHERE c.active
ORDER BY lower(c.name), c.id;

-- name: StockAfter :many
-- What the branch's movements after a time added to each cafe ingredient:
-- the stock then (with what happened at that instant) is the stock now less
-- this.
SELECT g.cafe_ingredient_id, sum(m.amount)::bigint AS amount
FROM stock_movements m JOIN ingredients g ON g.id = m.ingredient_id
WHERE m.branch_id = @branch_id AND m.at > @after::timestamptz
GROUP BY g.cafe_ingredient_id;

-- name: UsedByDish :many
-- What the orders of [from, to) took, by cafe ingredient and dish: the
-- portions (sold less cancelled) and the amount, with the orders' codes.
SELECT g.cafe_ingredient_id AS ingredient_id, oi.item_id,
       max(oi.name)::text AS name, coalesce(max(oi.name_am), '')::text AS name_am,
       sum(CASE m.kind WHEN 'sold' THEN 1 ELSE -1 END * coalesce(m.portions, oi.quantity))::bigint AS portions,
       (-sum(m.amount))::bigint AS amount,
       array_remove(array_agg(DISTINCT o.code), NULL)::text[] AS codes
FROM stock_movements m
JOIN ingredients g ON g.id = m.ingredient_id
JOIN order_items oi ON oi.id = m.order_item_id
JOIN orders o ON o.id = oi.order_id
WHERE m.branch_id = @branch_id AND m.kind IN ('sold', 'cancelled')
  AND m.at >= @from_at::timestamptz AND m.at < @to_at::timestamptz
GROUP BY g.cafe_ingredient_id, oi.item_id
HAVING sum(m.amount) <> 0
ORDER BY -sum(m.amount) DESC, max(oi.name), oi.item_id;

-- name: StockMoves :many
-- The branch's movements of [from, to), newest first, as the pages show them.
SELECT m.id, g.cafe_ingredient_id AS ingredient_id, m.kind, m.amount, m.at,
       coalesce(s.name, '')::text AS by_name,
       (m.kind = 'counted' AND NOT EXISTS (
           SELECT 1 FROM stock_movements p WHERE p.ingredient_id = m.ingredient_id AND p.seq < m.seq))::boolean AS first,
       t.from_branch AS transfer_from, t.to_branch AS transfer_to,
       e.supplier, e.day, e.reason, coalesce(e.note, m.note) AS note,
       o.id AS order_id, o.code AS order_code,
       oi.item_id AS dish_id, oi.name AS dish_name, oi.name_am AS dish_name_am,
       coalesce(m.portions, oi.quantity, 0)::integer AS portions
FROM stock_movements m
JOIN ingredients g ON g.id = m.ingredient_id
LEFT JOIN staff s ON s.id = m.staff_id
LEFT JOIN stock_entries e ON e.id = m.entry_id
LEFT JOIN stock_transfers t ON t.id = m.transfer_id
LEFT JOIN order_items oi ON oi.id = m.order_item_id
LEFT JOIN orders o ON o.id = oi.order_id
WHERE m.branch_id = @branch_id AND m.at >= @from_at::timestamptz AND m.at < @to_at::timestamptz
ORDER BY m.seq DESC;

-- name: OpenTransfers :many
-- Transfers sent and not yet received or taken back, to or from a branch.
SELECT id, from_branch, to_branch, ingredient_id, amount, sent_at
FROM stock_transfers
WHERE state = 'sent' AND (from_branch = $1 OR to_branch = $1)
ORDER BY sent_at DESC, id;

-- name: AddManageEntry :one
INSERT INTO stock_entries (branch_id, kind, note, staff_id, at, reason, supplier, day)
VALUES (@branch_id, @kind, sqlc.narg(note), @staff_id, @at, sqlc.narg(reason), sqlc.narg(supplier), sqlc.narg(day))
RETURNING id;

-- name: AddTransfer :one
INSERT INTO stock_transfers (from_branch, to_branch, ingredient_id, amount, sent_by, sent_at)
VALUES (@from_branch, @to_branch, @ingredient_id, @amount, @sent_by, @sent_at)
RETURNING id;

-- name: TransferForUpdate :one
SELECT id, from_branch, to_branch, ingredient_id, amount, state
FROM stock_transfers
WHERE id = $1
FOR UPDATE;

-- name: EndTransfer :exec
UPDATE stock_transfers SET state = @state, done_by = @done_by, done_at = @done_at
WHERE id = @id;

-- ---- The night report's stock

-- name: NightMissing :many
-- Counts of [from, to) that found less than there should have been, by an
-- ingredient that was counted before.
SELECT g.cafe_ingredient_id AS ingredient_id, (-sum(m.amount))::bigint AS amount
FROM stock_movements m JOIN ingredients g ON g.id = m.ingredient_id
WHERE m.branch_id = @branch_id AND m.kind = 'counted' AND m.amount < 0
  AND m.at >= @from_at::timestamptz AND m.at < @to_at::timestamptz
  AND EXISTS (SELECT 1 FROM stock_movements p WHERE p.ingredient_id = m.ingredient_id AND p.seq < m.seq)
GROUP BY g.cafe_ingredient_id;

-- name: NightCounted :one
SELECT EXISTS (SELECT 1 FROM stock_movements
               WHERE branch_id = @branch_id AND kind = 'counted'
                 AND at >= @from_at::timestamptz AND at < @to_at::timestamptz) AS counted;

-- name: NightWaste :many
-- What was thrown away in [from, to), each line with its reason.
SELECT g.cafe_ingredient_id AS ingredient_id, (-m.amount)::bigint AS amount, e.reason, coalesce(e.note, m.note) AS note
FROM stock_movements m JOIN ingredients g ON g.id = m.ingredient_id
LEFT JOIN stock_entries e ON e.id = m.entry_id
WHERE m.branch_id = @branch_id AND m.kind = 'waste'
  AND m.at >= @from_at::timestamptz AND m.at < @to_at::timestamptz
ORDER BY m.seq;

-- name: NightSoldOut :many
-- The branch's dishes a person marked sold out in [from, to), from the audit
-- log, with the cafe ingredients their recipe takes.
SELECT a.at, i.id AS item_id, i.name, coalesce(i.name_am, '')::text AS name_am,
       array_remove(array_agg(DISTINCT g.cafe_ingredient_id), NULL)::uuid[] AS ingredients
FROM audit_log a
JOIN menu_items i ON i.id = a.thing_id
LEFT JOIN recipe_lines l ON l.item_id = i.id AND l.amount > 0
LEFT JOIN ingredients g ON g.id = l.ingredient_id
WHERE a.branch_id = @branch_id AND a.thing_type = 'menu_item'
  AND a.details -> 'sold_out' ->> 'to' = 'true'
  AND a.at >= @from_at::timestamptz AND a.at < @to_at::timestamptz
GROUP BY a.seq, a.at, i.id, i.name, i.name_am
ORDER BY a.seq;

-- name: ShortRows :many
-- The branch's rows switched on and recorded, with their cafe ingredient,
-- their warning level and what was used (orders and by hand) in
-- [use_from, use_to]: what the staff pages' menu warns of.
SELECT g.id, g.cafe_ingredient_id, g.name, g.name_am, g.stock, g.warn_at,
       coalesce((SELECT -sum(m.amount) FROM stock_movements m
                 WHERE m.ingredient_id = g.id AND m.kind IN ('sold', 'cancelled', 'used')
                   AND m.at >= @use_from::timestamptz AND m.at <= @use_to::timestamptz), 0)::bigint AS use7
FROM ingredients g
WHERE g.branch_id = @branch_id AND g.active AND g.recorded
ORDER BY lower(g.name), g.id;
