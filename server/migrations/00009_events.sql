-- The events of live service (GOO-6): what changed, numbered.
--
-- Every change of service writes one, in the same transaction as the change
-- itself (internal/events). The hub reads them by number and sends them on
-- the open lines (GET /events); a screen that dropped catches up from here,
-- so what it receives live and what it receives later are the same rows.
--
-- An event names what changed by ID only: never a name, an amount or a
-- receipt reference. It is never changed, and it is deleted after 24 hours.

-- +goose Up

CREATE TABLE events (
    -- The event's number. Events become visible in the order of their
    -- numbers: package events takes a lock before it writes one and holds it
    -- until the transaction ends (docs/BACKEND-PLAN.md, section 3.3, rule 4).
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at          timestamptz NOT NULL,
    -- What happened, as "thing.verb": "order.sent". The list is in the API
    -- contract (EventKind).
    kind        text        NOT NULL CHECK (kind ~ '^[a-z][a-z_]*\.[a-z][a-z_]*$'),
    branch_id   uuid        NOT NULL REFERENCES branches (id),
    -- What it is about. The rows these name may come and go; the event is
    -- only a pointer, kept for a day.
    table_id    uuid,
    visit_id    uuid,
    order_id    uuid,
    request_id  uuid,
    -- Who receives it, besides the branch's managers and the owner, who
    -- receive every event of the branch: these waiters, or all of them;
    -- these guest phones, or all of the branch's.
    waiters     uuid[]      NOT NULL DEFAULT '{}',
    all_waiters boolean     NOT NULL DEFAULT false,
    guests      uuid[]      NOT NULL DEFAULT '{}',
    all_guests  boolean     NOT NULL DEFAULT false
);

-- The job that deletes the events older than a day.
CREATE INDEX events_at_idx ON events (at);

-- An event is never changed. Deleting is allowed: that is how old ones go.
-- +goose StatementBegin
CREATE FUNCTION events_refuse_update() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION 'an event is never changed: UPDATE is refused'
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER events_no_update
    BEFORE UPDATE ON events
    FOR EACH ROW EXECUTE FUNCTION events_refuse_update();

-- +goose Down
DROP TABLE events;
DROP FUNCTION events_refuse_update();
