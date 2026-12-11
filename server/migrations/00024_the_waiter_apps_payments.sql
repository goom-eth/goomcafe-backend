-- +goose Up

-- The waiter app saves a printed receipt whose number could not be read
-- with no number: the owner sees it had none. A number still pays only one
-- visit of the branch. And it says whether the waiter changed the total
-- the phone read, without that total: edited keeps it, for either way.
ALTER TABLE printed_receipts
    DROP CONSTRAINT printed_receipts_number_check,
    ADD CONSTRAINT printed_receipts_number_check CHECK (char_length(number) <= 40),
    DROP CONSTRAINT printed_receipts_number_once,
    ADD COLUMN edited boolean NOT NULL DEFAULT false;

CREATE UNIQUE INDEX printed_receipts_number_once ON printed_receipts (branch_id, number) WHERE number <> '';

UPDATE printed_receipts SET edited = read_total_cents IS NOT NULL AND read_total_cents <> total_cents;

-- +goose Down

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM printed_receipts WHERE number = '') THEN
        RAISE EXCEPTION 'a printed receipt has no number, which the schema before 00024 does not allow';
    END IF;
END;
$$;
-- +goose StatementEnd

DROP INDEX printed_receipts_number_once;

ALTER TABLE printed_receipts
    DROP COLUMN edited,
    DROP CONSTRAINT printed_receipts_number_check,
    ADD CONSTRAINT printed_receipts_number_check CHECK (char_length(number) BETWEEN 1 AND 40),
    ADD CONSTRAINT printed_receipts_number_once UNIQUE (branch_id, number);
