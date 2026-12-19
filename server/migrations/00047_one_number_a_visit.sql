-- One number for a table's whole visit (decided 19 December 2026). Since
-- 00044 every order had a number of its own, so guests who ordered twice were
-- "#57, #58". Now the first order gives the table its number, and what they
-- order later has the same one, until the bill is settled. The next guests
-- get the next number; each branch's Addis day still starts at 1.
--
--   * Before the first order is confirmed there is no visit: the orders that
--     wait at the table together share a number.
--   * Guests who change tables keep theirs: the visit goes with them.
--   * Items moved to another table's bill have that table's number (they keep
--     their order's code).
--   * A visit that goes past midnight keeps its number, and uses none of the
--     new day's: the day's count is kept here, not worked out of the orders.

-- +goose Up

CREATE TABLE order_numbers (
    branch_id uuid    NOT NULL REFERENCES branches (id),
    -- The Addis day (UTC+3, no summer time), and the last number given in it.
    day       date    NOT NULL,
    last      integer NOT NULL CHECK (last >= 1),
    PRIMARY KEY (branch_id, day)
);
INSERT INTO order_numbers (branch_id, day, last)
SELECT branch_id, ((sent_at AT TIME ZONE 'UTC') + interval '3 hours')::date, max(day_number)
FROM orders
GROUP BY 1, 2;

-- The orders already made: those of a visit have the number of its first.
UPDATE orders o SET day_number = f.day_number
FROM (SELECT DISTINCT ON (visit_id) visit_id, day_number
      FROM orders WHERE visit_id IS NOT NULL
      ORDER BY visit_id, sent_at, id) f
WHERE o.visit_id = f.visit_id AND o.day_number <> f.day_number;

-- +goose StatementBegin
-- The next number of the branch's day that `at` falls in.
CREATE FUNCTION next_order_number(branch uuid, at timestamptz) RETURNS integer
    LANGUAGE plpgsql AS
$$
DECLARE
    d date := ((at AT TIME ZONE 'UTC') + interval '3 hours')::date;
    n integer;
BEGIN
    UPDATE order_numbers SET last = last + 1 WHERE branch_id = branch AND day = d RETURNING last INTO n;
    IF n IS NULL THEN
        -- The day's first. Not worked out of the day's orders: those of a visit
        -- open since yesterday have yesterday's number.
        INSERT INTO order_numbers AS o (branch_id, day, last) VALUES (branch, d, 1)
        ON CONFLICT (branch_id, day) DO UPDATE SET last = o.last + 1
        RETURNING last INTO n;
    END IF;
    RETURN n;
END
$$;
-- +goose StatementEnd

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
-- An order that waited joins a visit: it has the visit's number. The first of
-- a new visit brings its own, unless that is an earlier visit's: it was sent
-- while that visit was open, and is confirmed after it was settled.
CREATE FUNCTION orders_join_visit() RETURNS trigger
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

CREATE TRIGGER orders_join_visit
    BEFORE UPDATE OF visit_id ON orders
    FOR EACH ROW
    WHEN (NEW.visit_id IS NOT NULL AND NEW.visit_id IS DISTINCT FROM OLD.visit_id)
    EXECUTE FUNCTION orders_join_visit();

DROP FUNCTION order_day_number(uuid, timestamptz);

-- +goose Down

DROP TRIGGER orders_join_visit ON orders;
DROP FUNCTION orders_join_visit();

-- +goose StatementBegin
CREATE FUNCTION order_day_number(branch uuid, at timestamptz) RETURNS integer
    LANGUAGE plpgsql AS
$$
DECLARE
    day_start timestamptz;
    n         integer;
BEGIN
    -- The Addis day (UTC+3, no summer time) that `at` falls in.
    day_start := (date_trunc('day', (at AT TIME ZONE 'UTC') + interval '3 hours') - interval '3 hours') AT TIME ZONE 'UTC';
    SELECT coalesce(max(day_number), 0) + 1 INTO n
    FROM orders
    WHERE branch_id = branch AND sent_at >= day_start AND sent_at < day_start + interval '1 day';
    RETURN n;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_give_code() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF NEW.code IS NULL OR NEW.day_number IS NULL THEN
        -- Two orders of a branch at the same moment take turns, so that they
        -- never get the same code or number.
        PERFORM pg_advisory_xact_lock(hashtextextended('orders.code:' || NEW.branch_id::text, 0));
        IF NEW.code IS NULL THEN
            NEW.code := order_code(NEW.branch_id, NEW.sent_at);
        END IF;
        IF NEW.day_number IS NULL THEN
            NEW.day_number := order_day_number(NEW.branch_id, NEW.sent_at);
        END IF;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

DROP FUNCTION next_order_number(uuid, timestamptz);
DROP TABLE order_numbers;
