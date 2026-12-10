-- Discounts, and moving a payment (GOO-146).

-- +goose Up

-- A discount on a visit, or on one of its items. It is a manager's or the
-- owner's (given_by). On a waiter's screen a manager of the branch approves
-- it with their code and PIN; asked_by is whose screen it was. A discount is
-- never changed or removed.
CREATE TABLE discounts (
    id            uuid PRIMARY KEY,
    branch_id     uuid        NOT NULL,
    visit_id      uuid        NOT NULL,
    -- The item it is on, or NULL for the whole visit.
    order_item_id uuid REFERENCES order_items (id),
    -- What it takes off: for a percent, worked out once, when it is given.
    amount_cents  bigint      NOT NULL CHECK (amount_cents >= 0),
    percent       integer CHECK (percent BETWEEN 1 AND 100),
    reason        text        NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 200),
    given_by      uuid        NOT NULL REFERENCES staff (id),
    asked_by      uuid        NOT NULL REFERENCES staff (id),
    given_at      timestamptz NOT NULL,

    CONSTRAINT discounts_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id)
);

CREATE INDEX discounts_visit_id_idx ON discounts (visit_id, given_at);

-- +goose StatementBegin
CREATE FUNCTION discounts_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION 'a discount is never changed or removed' USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER discounts_keep
    BEFORE UPDATE OR DELETE ON discounts
    FOR EACH ROW EXECUTE FUNCTION discounts_keep();

-- A move is two rows of payments, which point at the payment moved. One
-- takes it off its visit: every amount below 0. The other puts it on the new
-- visit, split again against what that visit owes. Both are the taker's,
-- taken when the money was; neither has a client_id or repeats the payer's
-- name. A payment moves once, and a row of a move does not move.
ALTER TABLE payments
    ALTER COLUMN client_id DROP NOT NULL,
    ADD COLUMN moved_payment_id uuid REFERENCES payments (id),
    ADD COLUMN moved_by         uuid REFERENCES staff (id),
    ADD COLUMN moved_at         timestamptz,
    ADD COLUMN move_reason      text CHECK (char_length(move_reason) BETWEEN 1 AND 200),
    DROP CONSTRAINT payments_parts_follow_the_rule,
    ADD CONSTRAINT payments_parts_follow_the_rule CHECK (
        (amount_cents > 0 OR (amount_cents < 0 AND moved_payment_id IS NOT NULL))
        AND sign(amount_cents) * sales_cents >= 0
        AND sign(amount_cents) * rounding_cents BETWEEN 0 AND 1000
        AND sign(amount_cents) * tip_cents >= 0
        AND (tip_cents = 0 OR (abs(tip_cents) > 1000 AND rounding_cents = 0))
    ),
    ADD CONSTRAINT payments_move_is_whole CHECK (
        (moved_payment_id IS NULL) = (moved_by IS NULL)
        AND (moved_payment_id IS NULL) = (moved_at IS NULL)
        AND (moved_payment_id IS NULL) = (move_reason IS NULL)
        AND (moved_payment_id IS NULL) = (client_id IS NOT NULL)
        AND (moved_payment_id IS NULL OR payer_name IS NULL)
    );

CREATE UNIQUE INDEX payments_move_once ON payments (moved_payment_id, (amount_cents > 0))
    WHERE moved_payment_id IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.kind, NEW.client_id, NEW.amount_cents, NEW.sales_cents,
        NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.reference, NEW.paid_at, NEW.taken_by, NEW.taken_at,
        NEW.moved_payment_id, NEW.moved_by, NEW.moved_at, NEW.move_reason)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.kind, OLD.client_id, OLD.amount_cents, OLD.sales_cents,
        OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.reference, OLD.paid_at, OLD.taken_by, OLD.taken_at,
        OLD.moved_payment_id, OLD.moved_by, OLD.moved_at, OLD.move_reason)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.kind, NEW.client_id, NEW.amount_cents, NEW.sales_cents,
        NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.reference, NEW.paid_at, NEW.taken_by, NEW.taken_at)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.kind, OLD.client_id, OLD.amount_cents, OLD.sales_cents,
        OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.reference, OLD.paid_at, OLD.taken_by, OLD.taken_at)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

DROP INDEX payments_move_once;
ALTER TABLE payments
    DROP CONSTRAINT payments_move_is_whole,
    DROP CONSTRAINT payments_parts_follow_the_rule,
    ADD CONSTRAINT payments_parts_follow_the_rule CHECK (
        amount_cents > 0 AND sales_cents >= 0
        AND rounding_cents BETWEEN 0 AND 1000
        AND (tip_cents = 0 OR (tip_cents > 1000 AND rounding_cents = 0))
    ),
    DROP COLUMN move_reason,
    DROP COLUMN moved_at,
    DROP COLUMN moved_by,
    DROP COLUMN moved_payment_id,
    ALTER COLUMN client_id SET NOT NULL;

DROP TABLE discounts;
DROP FUNCTION discounts_keep();
