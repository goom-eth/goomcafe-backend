-- +goose Up

-- The report queries (GOO-49) read a branch's day: the rows of a few
-- branches over a time. Without these they read every row of the year.
-- On a year of two busy branches (internal/yeardata), what each person
-- did in a day takes 12 ms with them, and 170 ms without.

-- The money taken, by when it was taken.
CREATE INDEX payments_branch_taken_idx ON payments (branch_id, taken_at);

-- The orders confirmed, by when.
CREATE INDEX orders_branch_confirmed_idx ON orders (branch_id, handled_at) WHERE state = 'confirmed';

-- The visits closed, by when: settled, or closed unpaid.
CREATE INDEX table_visits_branch_closed_idx ON table_visits (branch_id, closed_at) WHERE closed_at IS NOT NULL;

-- The visits open at a moment: when it is inside the time they were open.
-- A visit still open has no end. A visit closed before it opened (a clock
-- moved back) was open at no moment: an empty range, never an error, which
-- would refuse to close it. The query repeats the expression exactly.
CREATE INDEX table_visits_open_range_idx ON table_visits USING gist (
    tstzrange(opened_at, CASE WHEN closed_at < opened_at THEN opened_at ELSE closed_at END, '[)'));

-- The guests' calls, by when.
CREATE INDEX requests_branch_calls_idx ON requests (branch_id, opened_at) WHERE kind = 'call';

-- The discounts and the printed receipts, by when.
CREATE INDEX discounts_branch_given_idx ON discounts (branch_id, given_at);
CREATE INDEX printed_receipts_branch_saved_idx ON printed_receipts (branch_id, saved_at);

-- +goose Down

DROP INDEX printed_receipts_branch_saved_idx;
DROP INDEX discounts_branch_given_idx;
DROP INDEX requests_branch_calls_idx;
DROP INDEX table_visits_open_range_idx;
DROP INDEX table_visits_branch_closed_idx;
DROP INDEX orders_branch_confirmed_idx;
DROP INDEX payments_branch_taken_idx;
