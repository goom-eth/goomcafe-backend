-- The owner's "3 price changes today" (GOO-94): the log's price changes,
-- by time. A price is changed by menu_item.updated or item_size.updated
-- with a price_cents, and by item_option.updated with an
-- extra_price_cents; a new item, size or option is not a change. The
-- index holds those entries alone, so that counting a day's reads a few
-- rows of a log of years. Its condition is the queries', word for word
-- (package reports): PostgreSQL uses it only for a query that says the
-- same.

-- +goose Up

CREATE INDEX audit_log_price_changes_idx ON audit_log (at)
    WHERE (action IN ('menu_item.updated', 'item_size.updated') AND details ? 'price_cents')
       OR (action = 'item_option.updated' AND details ? 'extra_price_cents');

-- +goose Down

DROP INDEX audit_log_price_changes_idx;
