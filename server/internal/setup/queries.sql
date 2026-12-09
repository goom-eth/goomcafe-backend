-- name: CreateCafe :one
-- A second cafe is refused by the index cafe_only_one_row.
INSERT INTO cafe (name, address, calendar, vat_rate_bp)
VALUES ($1, $2, $3, $4)
RETURNING id;

-- name: CreateOwner :one
INSERT INTO staff (role, name, login, secret_hash)
VALUES ('owner', $1, $2, $3)
RETURNING id;
