-- The waiter app's orders (GOO-166). The waiter changes how many of a line
-- the guest gets, and adds up to 99 of an item by mouth. Confirming through
-- the app keeps the action's Idempotency-Key, so that a retry is answered
-- as the first time was.

-- +goose Up

ALTER TABLE order_items DROP CONSTRAINT order_items_quantity_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_quantity_check CHECK (quantity BETWEEN 1 AND 99);

-- What an item is and costs never changes once sent: only its state, who
-- cancelled it and why, and how many of it. A confirmed line only goes
-- down: more of it is a new order.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION order_items_keep_price() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.order_id, NEW.position, NEW.item_id, NEW.size_id, NEW.name, NEW.name_am,
        NEW.size_name, NEW.size_name_am, NEW.options, NEW.unit_price_cents, NEW.note)
       IS DISTINCT FROM
       (OLD.order_id, OLD.position, OLD.item_id, OLD.size_id, OLD.name, OLD.name_am,
        OLD.size_name, OLD.size_name_am, OLD.options, OLD.unit_price_cents, OLD.note) THEN
        RAISE EXCEPTION 'an order item keeps what it was sent as: only its state and how many change'
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF OLD.state = 'confirmed' AND NEW.quantity > OLD.quantity THEN
        RAISE EXCEPTION 'a confirmed order item only goes down'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- The Idempotency-Key the waiter app confirmed or refused the order with.
ALTER TABLE orders ADD COLUMN handled_key text
    CONSTRAINT orders_handled_key_check CHECK (handled_key IS NULL OR char_length(handled_key) BETWEEN 1 AND 80);

-- +goose Down

ALTER TABLE orders DROP COLUMN handled_key;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION order_items_keep_price() RETURNS trigger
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

ALTER TABLE order_items DROP CONSTRAINT order_items_quantity_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_quantity_check CHECK (quantity BETWEEN 1 AND 50);
