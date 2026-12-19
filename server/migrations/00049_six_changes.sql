-- The owner's list of 19 December 2026 (contract 0.36.0).

-- +goose Up

-- Fasting (ጾም) or not (ፍስክ) need not be said: injera and other extras are
-- neither. NULL is not said; guests see no label, as on a drink.
ALTER TABLE menu_items ALTER COLUMN fasting DROP NOT NULL, ALTER COLUMN fasting DROP DEFAULT;

-- A person or a branch can be deleted: gone from every list, for good, while
-- the orders, payments and reports they are named on stay. The row stays, so
-- that the history keeps its names; a code or a branch name is free again.
ALTER TABLE staff ADD COLUMN deleted_at timestamptz,
    ADD CONSTRAINT staff_deleted_is_off CHECK (deleted_at IS NULL OR NOT active);
DROP INDEX staff_login_key;
CREATE UNIQUE INDEX staff_login_key ON staff (lower(login)) WHERE deleted_at IS NULL;

ALTER TABLE branches ADD COLUMN deleted_at timestamptz,
    ADD CONSTRAINT branches_deleted_is_off CHECK (deleted_at IS NULL OR NOT active);
DROP INDEX branches_name_key;
CREATE UNIQUE INDEX branches_name_key ON branches (lower(name)) WHERE deleted_at IS NULL;

-- The cafe's own measures. unit_name is what one of a counted ingredient is
-- called ("tray"); packs are the larger measures it comes in, each a whole
-- number of the base unit: [{"name": "box", "name_am": "ሳጥን", "size": 24}].
-- Stock stays in the base unit, so a pack changed later changes no record.
ALTER TABLE cafe_ingredients
    ADD COLUMN unit_name    text,
    ADD COLUMN unit_name_am text,
    ADD COLUMN packs        jsonb NOT NULL DEFAULT '[]',
    ADD CONSTRAINT cafe_ingredients_named_unit CHECK (unit_name IS NULL OR unit = 'piece'),
    ADD CONSTRAINT cafe_ingredients_unit_name_am CHECK (unit_name_am IS NULL OR unit_name IS NOT NULL),
    ADD CONSTRAINT cafe_ingredients_packs CHECK (jsonb_typeof(packs) = 'array');

-- A buzz goes from the phone once what it is about is done. What it is about:
-- the request, its table, and the waiter app's kind of it. No foreign keys: a
-- buzz is kept a day, and is not a record.
ALTER TABLE buzzes
    ADD COLUMN request_id uuid,
    ADD COLUMN table_id   uuid,
    ADD COLUMN kind       text,
    ADD COLUMN cleared_at timestamptz,
    DROP CONSTRAINT buzzes_outcome_check,
    ADD CONSTRAINT buzzes_outcome_check CHECK (outcome IN ('sent', 'failed', 'no_phone', 'late', 'done'));
CREATE INDEX buzzes_to_clear_idx ON buzzes (request_id) WHERE outcome = 'sent' AND cleared_at IS NULL;

-- Whether the phone's app knows "done": an older one would show it as a buzz.
ALTER TABLE staff_devices ADD COLUMN push_clears boolean NOT NULL DEFAULT false;

-- +goose Down

ALTER TABLE staff_devices DROP COLUMN push_clears;

DROP INDEX buzzes_to_clear_idx;
UPDATE buzzes SET outcome = 'late' WHERE outcome = 'done';
ALTER TABLE buzzes
    DROP CONSTRAINT buzzes_outcome_check,
    ADD CONSTRAINT buzzes_outcome_check CHECK (outcome IN ('sent', 'failed', 'no_phone', 'late')),
    DROP COLUMN cleared_at,
    DROP COLUMN kind,
    DROP COLUMN table_id,
    DROP COLUMN request_id;

ALTER TABLE cafe_ingredients DROP COLUMN packs, DROP COLUMN unit_name_am, DROP COLUMN unit_name;

-- A name taken again since keeps the one in use; the deleted one is renamed.
UPDATE branches SET name = name || ' (' || left(id::text, 8) || ')' WHERE deleted_at IS NOT NULL;
DROP INDEX branches_name_key;
CREATE UNIQUE INDEX branches_name_key ON branches (lower(name));
ALTER TABLE branches DROP COLUMN deleted_at;

UPDATE staff SET login = login || '-' || left(id::text, 8) WHERE deleted_at IS NOT NULL;
DROP INDEX staff_login_key;
CREATE UNIQUE INDEX staff_login_key ON staff (lower(login));
ALTER TABLE staff DROP COLUMN deleted_at;

UPDATE menu_items SET fasting = false WHERE fasting IS NULL;
ALTER TABLE menu_items ALTER COLUMN fasting SET DEFAULT false, ALTER COLUMN fasting SET NOT NULL;
