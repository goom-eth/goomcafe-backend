-- Every order gets a number of its day, for people to say aloud ("order 57"):
-- 1 for a branch's first order of an Addis day, then 2, 3 and so on. The next
-- day starts at 1 again. The code (00038) stays the order's name for good;
-- the number is for talking inside the day.
--
-- The database gives it with the code, under the same branch lock, so that
-- two orders sent at the same moment never get the same number. It counts
-- every order sent, refused ones too, so a refused order leaves a gap. An
-- order made with a code (items moved to another table) is given its
-- number too, the one of the order it comes from.

-- +goose Up

ALTER TABLE orders ADD COLUMN day_number integer;

-- +goose StatementBegin
-- The next number in the branch on the day of `at`. The caller holds the
-- branch's code lock.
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

-- The orders already made: each branch's day numbered by when its orders were
-- sent. Orders that share a code (items moved) share the number of the first.
WITH firsts AS (
    SELECT branch_id, code,
           (date_trunc('day', (min(sent_at) AT TIME ZONE 'UTC') + interval '3 hours'))::date AS day,
           min(sent_at) AS first_at, min(id::text) AS first_id
    FROM orders
    GROUP BY branch_id, code,
             (date_trunc('day', (sent_at AT TIME ZONE 'UTC') + interval '3 hours'))::date
), numbered AS (
    SELECT branch_id, code, day,
           row_number() OVER (PARTITION BY branch_id, day ORDER BY first_at, first_id)::integer AS n
    FROM firsts
)
UPDATE orders o
SET day_number = numbered.n
FROM numbered
WHERE o.branch_id = numbered.branch_id AND o.code = numbered.code
  AND (date_trunc('day', (o.sent_at AT TIME ZONE 'UTC') + interval '3 hours'))::date = numbered.day;

ALTER TABLE orders
    ALTER COLUMN day_number SET NOT NULL,
    ADD CONSTRAINT orders_day_number_positive CHECK (day_number >= 1);

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION orders_give_code() RETURNS trigger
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

ALTER TABLE orders DROP COLUMN day_number;
DROP FUNCTION order_day_number(uuid, timestamptz);
