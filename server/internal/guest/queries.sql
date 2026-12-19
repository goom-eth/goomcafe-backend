-- name: GetTable :one
-- What a sticker opens: its table, only while the table, its area and its
-- branch are switched on. A code that was replaced is in no row.
SELECT c.name      AS cafe_name,
       c.languages AS cafe_languages,
       c.logo      AS cafe_logo,
       b.id        AS branch_id,
       b.name      AS branch_name,
       b.name_am   AS branch_name_am,
       b.cover     AS branch_cover,
       t.number,
       a.name      AS area_name,
       a.name_am   AS area_name_am
FROM tables t
JOIN areas a    ON a.id = t.area_id
JOIN branches b ON b.id = t.branch_id
CROSS JOIN cafe c
WHERE t.sticker_code = $1
  AND t.active AND a.active AND b.active;

-- name: GetBranch :one
-- A branch whose menu anybody may read: one that is switched on.
SELECT c.name      AS cafe_name,
       c.languages AS cafe_languages,
       c.logo      AS cafe_logo,
       b.name      AS branch_name,
       b.name_am   AS branch_name_am,
       b.cover     AS branch_cover
FROM branches b
CROSS JOIN cafe c
WHERE b.id = $1 AND b.active;

-- The guest's menu is the branch's menu that is switched on, and on it only
-- what is switched on: a category switched off hides its items. An item
-- sold out is shown, marked.

-- name: ListCategories :many
SELECT c.id, c.name, c.name_am
FROM menu_categories c
JOIN menus m ON m.id = c.menu_id
WHERE m.branch_id = $1 AND m.active
  AND c.active
ORDER BY c.sort_order, c.name, c.id;

-- name: ListItems :many
SELECT i.id, i.category_id, i.name, i.name_am, i.description, i.description_am, i.price_cents, i.photo, i.sold_out,
       i.fasting, i.popular, i.option_choice, c.kind
FROM menu_items i
JOIN menu_categories c ON c.id = i.category_id
JOIN menus m           ON m.id = i.menu_id
WHERE m.branch_id = $1 AND m.active
  AND c.active AND i.active
ORDER BY c.sort_order, c.name, c.id, i.sort_order, i.name, i.id;

-- name: ListSizes :many
SELECT s.id, s.item_id, s.name, s.name_am, s.price_cents
FROM item_sizes s
JOIN menus m ON m.id = s.menu_id
WHERE m.branch_id = $1 AND m.active
  AND s.active
ORDER BY s.sort_order, s.name, s.id;

-- name: ListOptions :many
SELECT o.id, o.item_id, o.name, o.name_am, o.extra_price_cents
FROM item_options o
JOIN menus m ON m.id = o.menu_id
WHERE m.branch_id = $1 AND m.active
  AND o.active
ORDER BY o.sort_order, o.name, o.id;
