-- +goose Up

-- The payers' names that are still kept: the daily job (GOO-10) removes
-- those older than 30 days, and reads only these.
CREATE INDEX payments_named ON payments (taken_at) WHERE payer_name IS NOT NULL;

-- +goose Down

DROP INDEX payments_named;
