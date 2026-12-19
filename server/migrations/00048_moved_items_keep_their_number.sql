-- Items moved to another table's bill keep the number of the guests who
-- ordered them, and that table shows both (decided 19 December 2026, the same
-- day as 00047, which gave them the new table's). They are marked, so that the
-- table's own number stays its own: what it orders next is not given the
-- number of what was moved to it.

-- +goose Up

ALTER TABLE orders ADD COLUMN moved boolean NOT NULL DEFAULT false;

-- The ones already there: a later order with the code of one of another visit
-- of the same day. They take that one's number back.
UPDATE orders o SET moved = true, day_number = f.day_number
FROM (SELECT DISTINCT ON (branch_id, code, d) branch_id, code, d, id, visit_id, day_number
      FROM (SELECT x.*, ((x.sent_at AT TIME ZONE 'UTC') + interval '3 hours')::date AS d FROM orders x) y
      ORDER BY branch_id, code, d, sent_at, id) f
WHERE o.branch_id = f.branch_id AND o.code = f.code AND o.id <> f.id AND o.visit_id IS DISTINCT FROM f.visit_id
  AND ((o.sent_at AT TIME ZONE 'UTC') + interval '3 hours')::date = f.d;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_give_code() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.code IS NULL OR NEW.day_number IS NULL THEN
        -- Two orders of a branch at the same moment take turns, so that they
        -- never get the same code, nor two tables the same number.
        PERFORM pg_advisory_xact_lock(hashtextextended('orders.code:' || NEW.branch_id::text, 0));
    END IF;
    IF NEW.code IS NULL THEN
        NEW.code := order_code(NEW.branch_id, NEW.sent_at);
    END IF;
    IF NEW.day_number IS NULL AND NEW.visit_id IS NOT NULL THEN
        SELECT day_number INTO NEW.day_number FROM orders
        WHERE visit_id = NEW.visit_id AND NOT moved ORDER BY sent_at, id LIMIT 1;
    END IF;
    IF NEW.day_number IS NULL THEN
        -- What waits at the table for its first waiter is of the same guests.
        SELECT day_number INTO NEW.day_number FROM orders
        WHERE table_id = NEW.table_id AND state = 'waiting' AND visit_id IS NULL
          AND sent_at > NEW.sent_at - interval '12 hours'
        ORDER BY sent_at, id LIMIT 1;
    END IF;
    IF NEW.day_number IS NULL THEN
        NEW.day_number := next_order_number(NEW.branch_id, NEW.sent_at);
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_join_visit() RETURNS trigger
    LANGUAGE plpgsql AS
$$
DECLARE
    n integer;
BEGIN
    SELECT day_number INTO n FROM orders
    WHERE visit_id = NEW.visit_id AND id <> NEW.id AND NOT moved ORDER BY sent_at, id LIMIT 1;
    IF n IS NULL AND OLD.visit_id IS NOT NULL THEN
        n := next_order_number(NEW.branch_id, NEW.sent_at);
    END IF;
    NEW.day_number := coalesce(n, NEW.day_number);
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_give_code() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.code IS NULL OR NEW.day_number IS NULL THEN
        -- Two orders of a branch at the same moment take turns, so that they
        -- never get the same code, nor two tables the same number.
        PERFORM pg_advisory_xact_lock(hashtextextended('orders.code:' || NEW.branch_id::text, 0));
    END IF;
    IF NEW.code IS NULL THEN
        NEW.code := order_code(NEW.branch_id, NEW.sent_at);
    END IF;
    IF NEW.day_number IS NULL AND NEW.visit_id IS NOT NULL THEN
        SELECT day_number INTO NEW.day_number FROM orders
        WHERE visit_id = NEW.visit_id ORDER BY sent_at, id LIMIT 1;
    END IF;
    IF NEW.day_number IS NULL THEN
        -- What waits at the table for its first waiter is of the same guests.
        SELECT day_number INTO NEW.day_number FROM orders
        WHERE table_id = NEW.table_id AND state = 'waiting' AND visit_id IS NULL
          AND sent_at > NEW.sent_at - interval '12 hours'
        ORDER BY sent_at, id LIMIT 1;
    END IF;
    IF NEW.day_number IS NULL THEN
        NEW.day_number := next_order_number(NEW.branch_id, NEW.sent_at);
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_join_visit() RETURNS trigger
    LANGUAGE plpgsql AS
$$
DECLARE
    n integer;
BEGIN
    SELECT day_number INTO n FROM orders
    WHERE visit_id = NEW.visit_id AND id <> NEW.id ORDER BY sent_at, id LIMIT 1;
    IF n IS NULL AND OLD.visit_id IS NOT NULL THEN
        n := next_order_number(NEW.branch_id, NEW.sent_at);
    END IF;
    NEW.day_number := coalesce(n, NEW.day_number);
    RETURN NEW;
END
$$;
-- +goose StatementEnd

ALTER TABLE orders DROP COLUMN moved;
