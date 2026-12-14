-- The staff pages' Live board (docs/WEB-LIVE-REPORTS.md, stage A).
--
-- 1. Every order gets a short code a guest can say aloud: 4 capital letters
--    without I and O, unique in its branch for its day (an Addis day). The
--    database gives it, so that every way of making an order (a guest's
--    phone, the waiter app, the staff pages) gets one, and none of them has
--    to change. An order made with a code keeps it: the items moved to
--    another table go there as a new order with the same code.
--
-- 2. Each try at checking a receipt writes an event, "try.recorded", so that
--    the staff pages see a refused try at once. It is one of the pages' own
--    events: the waiter app's line (GET /events) never sends it.

-- +goose Up

ALTER TABLE orders ADD COLUMN code text;

-- +goose StatementBegin
-- A new code, not yet used in the branch on the day of `at`. The caller
-- holds the branch's code lock.
CREATE FUNCTION order_code(branch uuid, at timestamptz) RETURNS text
    LANGUAGE plpgsql AS
$$
DECLARE
    letters   constant text := 'ABCDEFGHJKLMNPQRSTUVWXYZ';
    day_start timestamptz;
    c         text;
BEGIN
    -- The Addis day (UTC+3, no summer time) that `at` falls in.
    day_start := (date_trunc('day', (at AT TIME ZONE 'UTC') + interval '3 hours') - interval '3 hours') AT TIME ZONE 'UTC';
    LOOP
        c := '';
        FOR i IN 1..4 LOOP
            c := c || substr(letters, 1 + floor(random() * 24)::int, 1);
        END LOOP;
        EXIT WHEN NOT EXISTS (
            SELECT 1 FROM orders
            WHERE branch_id = branch AND code = c
              AND sent_at >= day_start AND sent_at < day_start + interval '1 day');
    END LOOP;
    RETURN c;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION orders_give_code() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.code IS NULL THEN
        -- Two orders of a branch at the same moment take turns, so that they
        -- never get the same code.
        PERFORM pg_advisory_xact_lock(hashtextextended('orders.code:' || NEW.branch_id::text, 0));
        NEW.code := order_code(NEW.branch_id, NEW.sent_at);
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- The orders already made, oldest first.
-- +goose StatementBegin
DO $$
DECLARE
    o record;
BEGIN
    FOR o IN SELECT id, branch_id, sent_at FROM orders ORDER BY sent_at, id LOOP
        UPDATE orders SET code = order_code(o.branch_id, o.sent_at) WHERE id = o.id;
    END LOOP;
END
$$;
-- +goose StatementEnd

ALTER TABLE orders
    ALTER COLUMN code SET NOT NULL,
    ADD CONSTRAINT orders_code_form CHECK (code ~ '^[A-HJ-NP-Z]{4}$');

CREATE TRIGGER orders_give_code
    BEFORE INSERT ON orders
    FOR EACH ROW EXECUTE FUNCTION orders_give_code();

CREATE INDEX orders_branch_code_idx ON orders (branch_id, code);

-- +goose StatementBegin
CREATE FUNCTION check_tries_event() RETURNS trigger
    LANGUAGE plpgsql AS
$$
DECLARE
    t uuid;
BEGIN
    IF NEW.visit_id IS NOT NULL THEN
        SELECT table_id INTO t FROM table_visits WHERE id = NEW.visit_id;
    ELSE
        SELECT v.table_id INTO t
        FROM pay_group_visits g
        JOIN table_visits v ON v.id = g.visit_id
        WHERE g.pay_group_id = NEW.pay_group_id
        ORDER BY g.position
        LIMIT 1;
    END IF;
    -- The same turn as package events takes (events.turn, "goomev"), so that
    -- events become visible in the order of their numbers.
    PERFORM pg_advisory_xact_lock(113728308471158);
    INSERT INTO events (at, kind, branch_id, table_id, visit_id)
    VALUES (NEW.at, 'try.recorded', NEW.branch_id, t, NEW.visit_id);
    PERFORM pg_notify('goomcafe_events', '');
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER check_tries_event
    AFTER INSERT ON check_tries
    FOR EACH ROW EXECUTE FUNCTION check_tries_event();

-- +goose Down

DROP TRIGGER check_tries_event ON check_tries;
DROP FUNCTION check_tries_event();
DROP INDEX orders_branch_code_idx;
DROP TRIGGER orders_give_code ON orders;
ALTER TABLE orders DROP COLUMN code;
DROP FUNCTION orders_give_code();
DROP FUNCTION order_code(uuid, timestamptz);
