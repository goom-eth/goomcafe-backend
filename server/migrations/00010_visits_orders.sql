-- Visits, guest phones, orders and requests (GOO-8).
--
-- A visit is a table's guests, from the first confirmed order until they pay
-- (phase B4). A guest's phone opens a table's sticker and gets a code; with
-- it, it sees its own visit and sends orders. Every order is confirmed by a
-- waiter: nothing a guest sends is real by itself. An order that waits is a
-- request to the table's waiter; calls and "bill please" are requests too
-- (GOO-32).

-- +goose Up

CREATE TABLE table_visits (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id     uuid        NOT NULL,
    table_id      uuid        NOT NULL,
    state         text        NOT NULL DEFAULT 'open'
        CHECK (state IN ('open', 'bill', 'settled', 'closed_unpaid')),
    opened_at     timestamptz NOT NULL,
    -- Who confirmed its first order.
    opened_by     uuid        NOT NULL REFERENCES staff (id),
    bill_asked_at timestamptz,
    closed_at     timestamptz,

    CONSTRAINT table_visits_id_branch_key UNIQUE (id, branch_id),
    CONSTRAINT table_visits_table_in_branch FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id),
    -- A visit is closed exactly when it is settled or closed unpaid; at the
    -- bill stage, the bill was asked for.
    CONSTRAINT table_visits_times_follow_state CHECK (
        (state IN ('open', 'bill')) = (closed_at IS NULL)
        AND (state <> 'bill' OR bill_asked_at IS NOT NULL)
    )
);

-- A table has at most one visit that is open or at the bill stage.
CREATE UNIQUE INDEX table_visits_one_open_per_table ON table_visits (table_id) WHERE state IN ('open', 'bill');

-- A guest's phone. Its code is a cookie that scripts cannot read; only its
-- SHA-256 is kept (hex), so this table cannot be used to act as a phone.
CREATE TABLE guest_devices (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code_hash    text        NOT NULL CHECK (code_hash <> ''),
    branch_id    uuid        NOT NULL,
    -- The table whose sticker it opened last, with the sticker's code then:
    -- replacing a sticker cuts off the phones that opened it.
    table_id     uuid        NOT NULL,
    sticker_code text        NOT NULL,
    -- The visit it sees (point 15): the one open when it opened the
    -- sticker, or the one its first order joins.
    visit_id     uuid,
    -- When it opened the sticker last. Its code lasts a day from then.
    seen_at      timestamptz NOT NULL,

    CONSTRAINT guest_devices_code_hash_key UNIQUE (code_hash),
    CONSTRAINT guest_devices_table_in_branch FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id),
    CONSTRAINT guest_devices_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id)
);

CREATE INDEX guest_devices_visit_id_idx ON guest_devices (visit_id);

CREATE TABLE orders (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id       uuid        NOT NULL,
    table_id        uuid        NOT NULL,
    -- NULL while it waits at a table with no visit, and when it was refused
    -- there. A confirmed order always has its visit.
    visit_id        uuid,
    source          text        NOT NULL CHECK (source IN ('guest', 'waiter')),
    -- The ID the phone made for it: the same ID twice is one order.
    client_id       uuid        NOT NULL,
    -- The guest's phone that sent it.
    guest_device_id uuid REFERENCES guest_devices (id),
    -- The waiter who added it by mouth.
    sent_by         uuid REFERENCES staff (id),
    state           text        NOT NULL CHECK (state IN ('waiting', 'confirmed', 'refused')),
    sent_at         timestamptz NOT NULL,
    -- Who confirmed or refused it; its sales go to them.
    handled_by      uuid REFERENCES staff (id),
    handled_at      timestamptz,

    CONSTRAINT orders_id_branch_key UNIQUE (id, branch_id),
    CONSTRAINT orders_table_in_branch FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id),
    CONSTRAINT orders_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT orders_source_names_sender CHECK (
        (source = 'guest' AND guest_device_id IS NOT NULL AND sent_by IS NULL) OR
        (source = 'waiter' AND sent_by IS NOT NULL AND guest_device_id IS NULL)
    ),
    CONSTRAINT orders_handled_follows_state CHECK (
        (state = 'waiting') = (handled_by IS NULL) AND (handled_by IS NULL) = (handled_at IS NULL)
    ),
    CONSTRAINT orders_confirmed_has_visit CHECK (state <> 'confirmed' OR visit_id IS NOT NULL)
);

-- The same ID from the same phone, or the same waiter, is one order (rule 6).
CREATE UNIQUE INDEX orders_guest_client_key ON orders (guest_device_id, client_id) WHERE source = 'guest';
CREATE UNIQUE INDEX orders_waiter_client_key ON orders (sent_by, client_id) WHERE source = 'waiter';
CREATE INDEX orders_waiting_idx ON orders (table_id, sent_at) WHERE state = 'waiting';
CREATE INDEX orders_visit_id_idx ON orders (visit_id, sent_at);

-- One line of an order. Its names and prices are copied from the menu when
-- it is sent (point 12), and never change: only its state does.
CREATE TABLE order_items (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id         uuid        NOT NULL REFERENCES orders (id),
    position         integer     NOT NULL CHECK (position >= 0),
    item_id          uuid        NOT NULL REFERENCES menu_items (id),
    size_id          uuid REFERENCES item_sizes (id),
    name             text        NOT NULL,
    name_am          text,
    size_name        text,
    size_name_am     text,
    -- [{"option_id", "name", "name_am", "extra_price_cents"}]
    options          jsonb       NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(options) = 'array'),
    quantity         integer     NOT NULL CHECK (quantity BETWEEN 1 AND 50),
    -- One of it, with its size and options, VAT included.
    unit_price_cents bigint      NOT NULL CHECK (unit_price_cents >= 0),
    note             text CHECK (note IS NULL OR char_length(note) BETWEEN 1 AND 140),
    state            text        NOT NULL CHECK (state IN ('waiting', 'confirmed', 'refused', 'cancelled')),
    refused_reason   text CHECK (refused_reason IN ('sold_out', 'other')),
    -- A manager took it off the bill. The line stays, marked.
    cancelled_by     uuid REFERENCES staff (id),
    cancelled_at     timestamptz,
    cancel_reason    text CHECK (cancel_reason IS NULL OR btrim(cancel_reason) <> ''),

    CONSTRAINT order_items_order_position_key UNIQUE (order_id, position),
    CONSTRAINT order_items_refused_has_reason CHECK ((state = 'refused') = (refused_reason IS NOT NULL)),
    CONSTRAINT order_items_cancelled_says_who CHECK (
        (state = 'cancelled') = (cancelled_by IS NOT NULL)
        AND (cancelled_by IS NULL) = (cancelled_at IS NULL)
        AND (cancelled_by IS NULL) = (cancel_reason IS NULL)
    )
);

-- What an item is and costs never changes once sent: only its state, and
-- who cancelled it and why.
-- +goose StatementBegin
CREATE FUNCTION order_items_keep_price() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.order_id, NEW.position, NEW.item_id, NEW.size_id, NEW.name, NEW.name_am,
        NEW.size_name, NEW.size_name_am, NEW.options, NEW.quantity, NEW.unit_price_cents, NEW.note)
       IS DISTINCT FROM
       (OLD.order_id, OLD.position, OLD.item_id, OLD.size_id, OLD.name, OLD.name_am,
        OLD.size_name, OLD.size_name_am, OLD.options, OLD.quantity, OLD.unit_price_cents, OLD.note) THEN
        RAISE EXCEPTION 'an order item keeps what it was sent as: only its state changes'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER order_items_keep_price
    BEFORE UPDATE ON order_items
    FOR EACH ROW EXECUTE FUNCTION order_items_keep_price();

-- A request to the table's waiter: an order to confirm, "call the waiter"
-- or "bill please". It goes to the table's waiter in the open shift, or to
-- every waiter of the branch when the table has none (waiter_id NULL).
CREATE TABLE requests (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id   uuid        NOT NULL,
    table_id    uuid        NOT NULL,
    visit_id    uuid,
    kind        text        NOT NULL CHECK (kind IN ('order', 'call', 'bill')),
    order_id    uuid,
    waiter_id   uuid REFERENCES staff (id),
    taps        integer     NOT NULL DEFAULT 1 CHECK (taps >= 1),
    state       text        NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'called_again', 'alert', 'ended')),
    opened_at   timestamptz NOT NULL,
    last_tap_at timestamptz NOT NULL,
    -- The second tap, and the third, which reached every waiter.
    reminded_at timestamptz,
    alert_at    timestamptz,
    ended_at    timestamptz,
    end_reason  text CHECK (end_reason IN ('confirmed', 'handled', 'cleared', 'quiet', 'settled')),
    ended_by    uuid REFERENCES staff (id),

    CONSTRAINT requests_table_in_branch FOREIGN KEY (table_id, branch_id) REFERENCES tables (id, branch_id),
    CONSTRAINT requests_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id),
    CONSTRAINT requests_order_in_branch FOREIGN KEY (order_id, branch_id) REFERENCES orders (id, branch_id),
    CONSTRAINT requests_order_kind CHECK ((kind = 'order') = (order_id IS NOT NULL)),
    CONSTRAINT requests_end_follows_state CHECK (
        (state = 'ended') = (ended_at IS NOT NULL) AND (ended_at IS NULL) = (end_reason IS NULL)
    )
);

-- An order has one request. A table has at most one open call and one open
-- "bill please": the next tap is a tap on it.
CREATE UNIQUE INDEX requests_order_id_key ON requests (order_id);
CREATE UNIQUE INDEX requests_one_open_per_kind ON requests (table_id, kind) WHERE state <> 'ended' AND kind <> 'order';
CREATE INDEX requests_open_idx ON requests (branch_id, opened_at) WHERE state <> 'ended';
CREATE INDEX requests_table_id_idx ON requests (table_id, opened_at);

-- Nothing of an order, nor a request, is ever deleted.
-- +goose StatementBegin
CREATE FUNCTION service_refuse_delete() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION '% rows are never deleted', TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER orders_no_delete
    BEFORE DELETE ON orders
    FOR EACH ROW EXECUTE FUNCTION service_refuse_delete();

CREATE TRIGGER order_items_no_delete
    BEFORE DELETE ON order_items
    FOR EACH ROW EXECUTE FUNCTION service_refuse_delete();

CREATE TRIGGER requests_no_delete
    BEFORE DELETE ON requests
    FOR EACH ROW EXECUTE FUNCTION service_refuse_delete();

-- +goose Down
DROP TABLE requests;
DROP TABLE order_items;
DROP TABLE orders;
DROP FUNCTION service_refuse_delete();
DROP FUNCTION order_items_keep_price();
DROP TABLE guest_devices;
DROP TABLE table_visits;
