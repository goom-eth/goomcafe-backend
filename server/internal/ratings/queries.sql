-- The guests' ratings (GOO-55). The ratings and dish_ratings tables are
-- this feature's; it reads the visits and the orders, and changes nothing
-- of them.

-- name: PhoneVisit :one
-- The visit a guest's phone sees (point 15), where it stands, and who
-- settled it. visit_id is NULL when the phone has none.
SELECT d.visit_id, v.branch_id, v.state, v.closed_by
FROM guest_devices d
LEFT JOIN table_visits v ON v.id = d.visit_id
WHERE d.id = @phone_id::uuid;

-- name: PhoneOrdered :one
-- Whether the phone sent an order at the visit that the waiter confirmed:
-- only such a phone gives the visit stars (GOO-171).
SELECT EXISTS (
    SELECT 1 FROM orders
    WHERE visit_id = @visit_id::uuid AND guest_device_id = @phone_id::uuid AND state = 'confirmed'
)::bool;

-- name: PhoneStars :one
-- The stars a phone gave a visit.
SELECT stars FROM ratings WHERE visit_id = @visit_id::uuid AND guest_device_id = @phone_id::uuid;

-- name: PhoneThumbs :many
-- The thumbs a phone gave for a visit's dishes, in the order given.
SELECT order_item_id, thumb
FROM dish_ratings
WHERE visit_id = @visit_id::uuid AND guest_device_id = @phone_id::uuid
ORDER BY rated_at, id;

-- name: AddStars :exec
INSERT INTO ratings (branch_id, visit_id, guest_device_id, waiter_id, stars, rated_at)
VALUES (@branch_id::uuid, @visit_id::uuid, @phone_id::uuid, sqlc.narg(waiter_id)::uuid, @stars::int, @rated_at::timestamptz);

-- name: OwnConfirmedItem :one
-- Whether an order line may have the phone's thumb: a line of an order the
-- phone sent at this visit, confirmed, and not refused or cancelled.
SELECT EXISTS (
    SELECT 1
    FROM order_items i
    JOIN orders o ON o.id = i.order_id
    WHERE i.id = @order_item_id::uuid AND o.guest_device_id = @phone_id::uuid AND o.visit_id = @visit_id::uuid
      AND o.state = 'confirmed' AND i.state = 'confirmed'
)::bool;

-- name: AddThumb :exec
INSERT INTO dish_ratings (branch_id, visit_id, order_item_id, guest_device_id, thumb, rated_at)
VALUES (@branch_id::uuid, @visit_id::uuid, @order_item_id::uuid, @phone_id::uuid, @thumb::text, @rated_at::timestamptz);

-- name: BranchWaiters :many
-- The stars of each person of a branch with at least one, best first: the
-- average to one decimal, then the most ratings, then by name.
SELECT s.id AS staff_id, s.name,
       count(*)::int AS ratings,
       round(avg(r.stars), 1)::float8 AS stars_average
FROM ratings r
JOIN staff s ON s.id = r.waiter_id
WHERE r.branch_id = @branch_id::uuid
GROUP BY s.id, s.name
ORDER BY stars_average DESC, ratings DESC, s.name, s.id;

-- name: BranchDishes :many
-- The thumbs of each dish of a branch with at least one, by name: the
-- menu's item, as it is called now.
SELECT m.id AS item_id, m.name, m.name_am,
       (count(*) FILTER (WHERE d.thumb = 'up'))::int AS up,
       (count(*) FILTER (WHERE d.thumb = 'down'))::int AS down
FROM dish_ratings d
JOIN order_items i ON i.id = d.order_item_id
JOIN menu_items m ON m.id = i.item_id
WHERE d.branch_id = @branch_id::uuid
GROUP BY m.id, m.name, m.name_am
ORDER BY m.name, m.id;

-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = @branch_id::uuid)::bool;
