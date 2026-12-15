-- The staff pages read days, weeks and months of a branch: the Orders list
-- (up to 92 days) and the night reports (Reports, and Overview's 30 days).
-- On a year of a busy branch two reads scanned the whole table:
--
-- - the orders sent in a time (orders.sent_at), every order of the year;
-- - each day's third calls (requests.alert_at), every request of the year.
--
-- These indexes find a time's rows at once.

-- +goose Up
CREATE INDEX orders_branch_sent_idx ON orders (branch_id, sent_at);
CREATE INDEX requests_branch_alert_idx ON requests (branch_id, alert_at) WHERE alert_at IS NOT NULL;

-- +goose Down
DROP INDEX requests_branch_alert_idx;
DROP INDEX orders_branch_sent_idx;
