-- The staff pages' and the guest page's handoff of 16 December 2026
-- (goomcafe-Website, docs/backend-handoff-2026-12-16.md).
--
-- 1. One logo for the whole cafe, set by the owner or any manager, shown in
--    every branch and on the guest page (B2). The photo store keeps the
--    file; the row keeps its name, as a dish's photo.
-- 2. Each branch's own cover, and its name in Amharic, for the top of the
--    guest page (C4).
-- 3. When something last happened in a visit (A1): its opening, an order
--    sent or handled in it, a tap on one of its requests, "bill please".
--    A guest's phone stops seeing an open visit nothing happened in for six
--    hours.

-- +goose Up
ALTER TABLE cafe ADD COLUMN logo text CHECK (logo IS NULL OR logo <> '');

ALTER TABLE branches
    ADD COLUMN name_am text CHECK (name_am IS NULL OR btrim(name_am) <> ''),
    ADD COLUMN cover   text CHECK (cover IS NULL OR cover <> '');

-- +goose StatementBegin
CREATE FUNCTION visit_active_at(visit uuid) RETURNS timestamptz
    LANGUAGE sql STABLE AS
$$
    SELECT greatest(
        v.opened_at,
        v.bill_asked_at,
        (SELECT max(greatest(o.sent_at, o.handled_at)) FROM orders o WHERE o.visit_id = v.id),
        (SELECT max(r.last_tap_at) FROM requests r WHERE r.visit_id = v.id))
    FROM table_visits v
    WHERE v.id = visit
$$;
-- +goose StatementEnd

-- What the guest phones read on every request: a visit's requests, the
-- table's orders in no visit, the table's last closing.
CREATE INDEX requests_visit_id_idx ON requests (visit_id) WHERE visit_id IS NOT NULL;
CREATE INDEX orders_no_visit_idx ON orders (table_id, sent_at) WHERE visit_id IS NULL;
CREATE INDEX table_visits_closed_idx ON table_visits (table_id, closed_at) WHERE closed_at IS NOT NULL;

-- +goose Down
DROP INDEX table_visits_closed_idx;
DROP INDEX orders_no_visit_idx;
DROP INDEX requests_visit_id_idx;
DROP FUNCTION visit_active_at(uuid);

ALTER TABLE branches
    DROP COLUMN cover,
    DROP COLUMN name_am;

ALTER TABLE cafe DROP COLUMN logo;
