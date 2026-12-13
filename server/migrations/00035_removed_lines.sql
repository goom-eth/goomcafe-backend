-- A line the waiter app took off before it was confirmed (contract 0.20.0).
--
-- Setting a waiting line to 0 refused it as "other", the same as a refusal
-- for another reason, so the two could not be told apart: the waiter app hid
-- both, and a report would have counted a correction as a refusal. Now it is
-- refused as "removed". The lines taken off before this are found in the
-- audit log: the waiter app's change of a line that took it from waiting to
-- refused (package service, action order_item.changed).

-- +goose Up

ALTER TABLE order_items
    DROP CONSTRAINT order_items_refused_reason_check,
    ADD CONSTRAINT order_items_refused_reason_check CHECK (refused_reason IN ('sold_out', 'other', 'removed'));

UPDATE order_items oi SET refused_reason = 'removed'
WHERE oi.state = 'refused' AND oi.refused_reason = 'other'
  AND EXISTS (
      SELECT 1 FROM audit_log a
      WHERE a.thing_type = 'order_item' AND a.thing_id = oi.id AND a.action = 'order_item.changed'
        AND a.details -> 'state' ->> 'from' = 'waiting' AND a.details -> 'state' ->> 'to' = 'refused');

-- +goose Down

UPDATE order_items SET refused_reason = 'other' WHERE refused_reason = 'removed';

ALTER TABLE order_items
    DROP CONSTRAINT order_items_refused_reason_check,
    ADD CONSTRAINT order_items_refused_reason_check CHECK (refused_reason IN ('sold_out', 'other'));
