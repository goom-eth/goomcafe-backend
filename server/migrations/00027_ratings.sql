-- +goose Up

-- The guests' ratings (GOO-55): stars for a visit, and a thumb up or down
-- for a dish of their own order. Only after the visit is settled; all of
-- it optional. A rating is never changed or removed.

-- Stars for a visit, once for each phone that saw it (point 21): every
-- guest at the table may rate. They go to the person who settled the visit
-- (closed_by), for tables that paid together the one who settled the
-- group: waiter_id keeps who that was. It is NULL only for a visit settled
-- before migration 00025, which did not record it.
CREATE TABLE ratings (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id       uuid        NOT NULL,
    visit_id        uuid        NOT NULL,
    guest_device_id uuid        NOT NULL REFERENCES guest_devices (id),
    waiter_id       uuid REFERENCES staff (id),
    stars           integer     NOT NULL CHECK (stars BETWEEN 1 AND 5),
    rated_at        timestamptz NOT NULL,

    CONSTRAINT ratings_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT ratings_once UNIQUE (visit_id, guest_device_id)
);

-- A waiter's stars, by when: the branch's list, and My day.
CREATE INDEX ratings_waiter_idx ON ratings (branch_id, waiter_id, rated_at);

-- A thumb for one line of an order the phone sent, once.
CREATE TABLE dish_ratings (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id       uuid        NOT NULL,
    visit_id        uuid        NOT NULL,
    order_item_id   uuid        NOT NULL REFERENCES order_items (id),
    guest_device_id uuid        NOT NULL REFERENCES guest_devices (id),
    thumb           text        NOT NULL CHECK (thumb IN ('up', 'down')),
    rated_at        timestamptz NOT NULL,

    CONSTRAINT dish_ratings_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT dish_ratings_once UNIQUE (order_item_id, guest_device_id)
);

CREATE INDEX dish_ratings_branch_idx ON dish_ratings (branch_id, rated_at);
CREATE INDEX dish_ratings_visit_idx ON dish_ratings (visit_id, guest_device_id);

-- +goose StatementBegin
CREATE FUNCTION ratings_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION 'a rating is never changed or removed' USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER ratings_keep
    BEFORE UPDATE OR DELETE ON ratings
    FOR EACH ROW EXECUTE FUNCTION ratings_keep();

CREATE TRIGGER dish_ratings_keep
    BEFORE UPDATE OR DELETE ON dish_ratings
    FOR EACH ROW EXECUTE FUNCTION ratings_keep();

-- +goose Down

DROP TABLE dish_ratings;
DROP TABLE ratings;
DROP FUNCTION ratings_keep();
