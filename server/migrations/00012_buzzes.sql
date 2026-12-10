-- Buzzes: what makes a waiter's locked phone buzz (GOO-36).
--
-- Package buzz reads the events in order, from where it stopped, and turns
-- those that are a waiter's into buzzes, by the waiter's setting. A buzz
-- waits in buzzes until it is sent: at most one a minute per waiter, the
-- later ones of the minute together. The phone's notification token is
-- staff_devices.push_token.

-- +goose Up

-- What buzzes a person's phone. A person with no row has the default,
-- important.
CREATE TABLE buzz_settings (
    staff_id uuid PRIMARY KEY REFERENCES staff (id),
    setting  text NOT NULL CHECK (setting IN ('all', 'important', 'silent'))
);

-- How far the buzzes have read the events: one row. Buzzes start from the
-- events after the last one that exists now.
CREATE TABLE buzz_cursor (
    one           boolean PRIMARY KEY DEFAULT true CHECK (one),
    last_event_id bigint  NOT NULL
);
INSERT INTO buzz_cursor (last_event_id) SELECT coalesce(max(id), 0) FROM events;

-- A buzz for one person's phone. Kept for a day after it is made, as the
-- record of what was sent.
CREATE TABLE buzzes (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    staff_id uuid        NOT NULL REFERENCES staff (id),
    event_id bigint      NOT NULL,
    -- Short, with no names and no amounts: "Table 7: new order".
    text     text        NOT NULL CHECK (text <> ''),
    -- When what it is about happened: the event's time.
    at       timestamptz NOT NULL,
    -- When it was sent, with others of its minute, or given up.
    sent_at  timestamptz,
    -- sent; failed (the relay refused it or did not answer); no_phone (the
    -- person has no phone with a token); late (too old to be worth a buzz).
    outcome  text CHECK (outcome IN ('sent', 'failed', 'no_phone', 'late')),

    CONSTRAINT buzzes_outcome_when_done CHECK ((sent_at IS NULL) = (outcome IS NULL))
);

CREATE INDEX buzzes_waiting_idx ON buzzes (staff_id, id) WHERE sent_at IS NULL;
CREATE INDEX buzzes_staff_sent_idx ON buzzes (staff_id, sent_at) WHERE outcome IN ('sent', 'failed');
CREATE INDEX buzzes_at_idx ON buzzes (at);

-- +goose Down
DROP TABLE buzzes;
DROP TABLE buzz_cursor;
DROP TABLE buzz_settings;
