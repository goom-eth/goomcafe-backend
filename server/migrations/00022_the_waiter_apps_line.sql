-- The waiter app's open line (GOO-164) tells the app, for each event, what
-- kind it is in the app's words, and the table's name as the app shows it.

-- +goose Up

-- What the waiter app is told of an event: whether the phone buzzes, and
-- how. The feature that records the event decides it; most events only
-- change what the screens show.
ALTER TABLE events ADD COLUMN waiter_kind text NOT NULL DEFAULT 'changed'
    CONSTRAINT events_waiter_kind_check
    CHECK (waiter_kind IN ('new_order', 'extra_order', 'called', 'bill_please', 'all_waiters', 'changed'));

-- A table's name on the waiter app's screens: T7 for table 7.
ALTER TABLE tables ADD COLUMN name text NOT NULL GENERATED ALWAYS AS ('T' || number::text) STORED;

-- +goose Down

ALTER TABLE tables DROP COLUMN name;
ALTER TABLE events DROP COLUMN waiter_kind;
