-- The names in the owner's list of price changes (GOO-134).
--
-- A price change names the item, and the size or option, as they were
-- called then. The log holds every rename, with the name before and after:
-- the name at a moment is the "from" of the thing's first rename after
-- it, or the name it has now when it was not renamed since. This index
-- holds the renames alone, by thing and order. Its condition is the
-- query's, word for word (package reports).

-- +goose Up

CREATE INDEX audit_log_renames_idx ON audit_log (thing_id, seq)
    WHERE action IN ('menu_item.updated', 'item_size.updated', 'item_option.updated') AND details ? 'name';

-- +goose Down

DROP INDEX audit_log_renames_idx;
