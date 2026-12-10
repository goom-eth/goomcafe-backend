-- Payments (GOO-114): the money taken for a visit, the receipts that paid,
-- and every try of a bank check.
--
-- What a visit owes is worked out, never stored: its items, less the sales
-- parts of its payments. A payment splits into its sales part, rounding
-- (an extra of 10 ETB or less, the cafe's) and tip (a larger extra, all of
-- it the waiter's), and is never changed.

-- +goose Up

CREATE TABLE payments (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id      uuid        NOT NULL,
    visit_id       uuid        NOT NULL,
    kind           text        NOT NULL CHECK (kind IN ('bank_checked', 'cash', 'not_checked')),
    -- The ID the phone made for it: the same ID twice from one person is one
    -- payment.
    client_id      uuid        NOT NULL,
    amount_cents   bigint      NOT NULL,
    sales_cents    bigint      NOT NULL,
    rounding_cents bigint      NOT NULL,
    tip_cents      bigint      NOT NULL,
    -- The tile's code: where the money went. NULL for cash.
    bank           text,
    -- bank_checked: the bank's reference, when the bank says it was paid,
    -- and the payer's name, which goes after 30 days (GOO-10).
    reference      text,
    paid_at        timestamptz,
    payer_name     text,
    -- Who took the money. The payment and its tip are theirs.
    taken_by       uuid        NOT NULL REFERENCES staff (id),
    taken_at       timestamptz NOT NULL,

    CONSTRAINT payments_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT payments_parts_add_up CHECK (amount_cents = sales_cents + rounding_cents + tip_cents),
    -- Rounding is an extra of at most 10 ETB, a tip a larger one; never both.
    CONSTRAINT payments_parts_follow_the_rule CHECK (
        amount_cents > 0 AND sales_cents >= 0
        AND rounding_cents BETWEEN 0 AND 1000
        AND (tip_cents = 0 OR (tip_cents > 1000 AND rounding_cents = 0))
    ),
    CONSTRAINT payments_kind_says_what_is_known CHECK (
        (kind = 'cash') = (bank IS NULL)
        AND (kind = 'bank_checked') = (reference IS NOT NULL)
        AND (kind = 'bank_checked') = (paid_at IS NOT NULL)
        AND (kind = 'bank_checked' OR payer_name IS NULL)
    )
);

CREATE UNIQUE INDEX payments_client_key ON payments (taken_by, client_id);
CREATE INDEX payments_visit_id_idx ON payments (visit_id, taken_at);

-- A payment is never changed, but for its payer's name, which is removed
-- (GOO-10).
-- +goose StatementBegin
CREATE FUNCTION payments_keep() RETURNS trigger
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

CREATE TRIGGER payments_keep
    BEFORE UPDATE ON payments
    FOR EACH ROW EXECUTE FUNCTION payments_keep();

CREATE TRIGGER payments_no_delete
    BEFORE DELETE ON payments
    FOR EACH ROW EXECUTE FUNCTION service_refuse_delete();

-- A receipt pays once, in the whole cafe: the bank it was paid into, and the
-- bank's reference. It is taken before its payment is written, so that of
-- two checks of one receipt at the same moment, the second waits for the
-- first and finds it used: the payment is checked at the commit.
CREATE TABLE used_receipts (
    bank       text NOT NULL,
    reference  text NOT NULL,
    payment_id uuid NOT NULL UNIQUE REFERENCES payments (id) DEFERRABLE INITIALLY DEFERRED,

    PRIMARY KEY (bank, reference)
);

CREATE TRIGGER used_receipts_no_delete
    BEFORE DELETE ON used_receipts
    FOR EACH ROW EXECUTE FUNCTION service_refuse_delete();

-- Every try of a bank check, and what it found. No payer's name.
CREATE TABLE check_tries (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id    uuid        NOT NULL,
    visit_id     uuid        NOT NULL,
    staff_id     uuid        NOT NULL REFERENCES staff (id),
    -- The phone's ID for the receipt, the same on every try of it.
    client_id    uuid        NOT NULL,
    bank         text        NOT NULL,
    from_bank    text,
    channel      text        NOT NULL CHECK (channel IN ('qr', 'photo', 'typed')),
    query_ref    text        NOT NULL,
    result       text        NOT NULL CHECK (result IN (
        'verified', 'already_used', 'not_found', 'wrong_account', 'old_receipt', 'bank_slow',
        'bank_down', 'invalid', 'checks_off', 'over_limit', 'unreachable')),
    -- The 2-hour rule counts from the receipt's first try.
    first_try_at timestamptz NOT NULL,
    at           timestamptz NOT NULL CHECK (at >= first_try_at),
    -- The payment it made, when it made one.
    payment_id   uuid REFERENCES payments (id),

    CONSTRAINT check_tries_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT check_tries_payment_when_verified CHECK (payment_id IS NULL OR result = 'verified')
);

CREATE INDEX check_tries_client_idx ON check_tries (staff_id, client_id, at);

-- +goose Down

DROP TABLE check_tries;
DROP TABLE used_receipts;
DROP TABLE payments;
DROP FUNCTION payments_keep();
