-- Payment checks as Goom Verify really checks them (GOO-161).
--
-- The bank of a check and of a payment is now the receipt's bank, where the
-- payer paid from, as in Goom Verify and the waiter app: the waiter's tile.
-- "Bank to bank" names the bank of the cafe's account the money went into
-- (into_bank). Before, bank was the bank paid into and from_bank the other;
-- no real payment was taken then.
--
-- A receipt is used by the receipt's bank and its reference, as Goom Verify
-- keeps it; a payment with two numbers (CBE Birr into CBE) is used under
-- both, so a payment may hold two rows of used_receipts.
--
-- Goom Verify holds one account per bank for each branch, and one per bank
-- for the whole cafe; so does the owner's list.

-- +goose Up

ALTER TABLE used_receipts DROP CONSTRAINT used_receipts_payment_id_key;
CREATE INDEX used_receipts_payment_idx ON used_receipts (payment_id);

ALTER TABLE check_tries RENAME COLUMN from_bank TO into_bank;
ALTER TABLE check_tries ADD CONSTRAINT check_tries_into_another_bank CHECK (into_bank <> bank);
ALTER TABLE check_tries DROP CONSTRAINT check_tries_result_check;
ALTER TABLE check_tries ADD CONSTRAINT check_tries_result_check CHECK (result IN (
    'verified', 'already_used', 'not_found', 'wrong_account', 'old_receipt', 'bank_slow',
    'bank_down', 'bank_off', 'invalid', 'checks_off', 'over_limit', 'unreachable'));

-- A bank or wallet payment's bank is where it came from; into_bank is the
-- bank of the cafe's account it reached, when it is another.
ALTER TABLE payments ADD COLUMN into_bank text;
ALTER TABLE payments ADD CONSTRAINT payments_into_another_bank CHECK (into_bank IS NULL OR into_bank <> bank);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.pay_group_id, NEW.kind, NEW.client_id, NEW.amount_cents,
        NEW.sales_cents, NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.into_bank, NEW.reference, NEW.paid_at,
        NEW.taken_by, NEW.taken_at, NEW.moved_payment_id, NEW.moved_by, NEW.moved_at, NEW.move_reason)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.pay_group_id, OLD.kind, OLD.client_id, OLD.amount_cents,
        OLD.sales_cents, OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.into_bank, OLD.reference, OLD.paid_at,
        OLD.taken_by, OLD.taken_at, OLD.moved_payment_id, OLD.moved_by, OLD.moved_at, OLD.move_reason)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER TABLE bank_accounts ADD CONSTRAINT bank_accounts_one_per_bank UNIQUE NULLS NOT DISTINCT (branch_id, bank);

-- +goose Down

ALTER TABLE bank_accounts DROP CONSTRAINT bank_accounts_one_per_bank;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.pay_group_id, NEW.kind, NEW.client_id, NEW.amount_cents,
        NEW.sales_cents, NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.reference, NEW.paid_at, NEW.taken_by,
        NEW.taken_at, NEW.moved_payment_id, NEW.moved_by, NEW.moved_at, NEW.move_reason)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.pay_group_id, OLD.kind, OLD.client_id, OLD.amount_cents,
        OLD.sales_cents, OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.reference, OLD.paid_at, OLD.taken_by,
        OLD.taken_at, OLD.moved_payment_id, OLD.moved_by, OLD.moved_at, OLD.move_reason)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER TABLE payments DROP CONSTRAINT payments_into_another_bank;
ALTER TABLE payments DROP COLUMN into_bank;

ALTER TABLE check_tries DROP CONSTRAINT check_tries_result_check;
ALTER TABLE check_tries ADD CONSTRAINT check_tries_result_check CHECK (result IN (
    'verified', 'already_used', 'not_found', 'wrong_account', 'old_receipt', 'bank_slow',
    'bank_down', 'invalid', 'checks_off', 'over_limit', 'unreachable'));
ALTER TABLE check_tries DROP CONSTRAINT check_tries_into_another_bank;
ALTER TABLE check_tries RENAME COLUMN into_bank TO from_bank;

DROP INDEX used_receipts_payment_idx;
ALTER TABLE used_receipts ADD CONSTRAINT used_receipts_payment_id_key UNIQUE (payment_id);
