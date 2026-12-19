-- name: CreateCafe :one
-- A second cafe is refused by the index cafe_only_one_row.
INSERT INTO cafe (name, address, calendar, vat_rate_bp)
VALUES ($1, $2, $3, $4)
RETURNING id;

-- name: CreateOwner :one
INSERT INTO staff (role, name, login, secret_hash)
VALUES ('owner', $1, $2, $3)
RETURNING id;

-- name: CreateCafeMenu :one
-- The cafe menu (menus.cafe_menu), made with the cafe, so that the staff
-- pages start from its four categories. The name is the one the menus
-- package gives it.
INSERT INTO menus (name, cafe_menu)
VALUES ('Cafe menu', true)
RETURNING id;

-- name: CreateFirstCategory :exec
INSERT INTO menu_categories (menu_id, name, name_am, sort_order, kind)
VALUES ($1, $2, $3, $4, $5);
