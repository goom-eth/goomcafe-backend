-- name: StoredKeys :one
-- The cafe's two keys, sealed. No row: none was ever stored.
SELECT goomverify_key, buzz_key FROM cafe_keys;

-- name: StoreGoomVerifyKey :exec
INSERT INTO cafe_keys (goomverify_key) VALUES (@sealed)
ON CONFLICT (one) DO UPDATE SET goomverify_key = excluded.goomverify_key;

-- name: StoreBuzzKey :exec
INSERT INTO cafe_keys (buzz_key) VALUES (@sealed)
ON CONFLICT (one) DO UPDATE SET buzz_key = excluded.buzz_key;
