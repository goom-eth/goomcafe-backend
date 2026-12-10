-- The cafe's two keys to the outside (GOO-117): its partner key at Goom
-- Verify, for payment checks, and its key at the buzz relay.
--
-- Both are typed on the server with "goomcafe keys set", and kept sealed
-- with the setting GOOMCAFE_SECRET_KEY (package platform/secretbox): the
-- database never holds them in plain text, so a copy of it does not give
-- them away. They have a table of their own, read by package keys only, so
-- that no other query of the cafe carries them.

-- +goose Up

-- One row, once a key is stored. NULL is a key that was never stored.
CREATE TABLE cafe_keys (
    one            boolean PRIMARY KEY DEFAULT true CHECK (one),
    goomverify_key bytea,
    buzz_key       bytea
);

-- +goose Down

DROP TABLE cafe_keys;
