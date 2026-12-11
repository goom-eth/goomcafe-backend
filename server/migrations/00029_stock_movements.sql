-- Stock movements (GOO-48).
--
-- The stock of an ingredient is the sum of its movements. A movement is
-- never changed or deleted. Confirming an item takes what its recipe uses
-- off the stock, times its quantity (sold); cancelling it, or some of it,
-- puts back exactly what it took (cancelled), whatever the recipe says by
-- then. A delivery, a count and waste (delivered, counted, waste) are
-- entered by a manager (GOO-53, which adds their entries' table).
--
-- ingredients.stock keeps the sum, so that the stock list does not add up
-- a year of sales: a trigger adds each movement to it, in the movement's
-- own transaction. Movements are written in the order of their
-- ingredients' IDs, so that two transactions that each lock several
-- ingredients wait for each other and never deadlock.

-- +goose Up

ALTER TABLE ingredients ADD COLUMN stock bigint NOT NULL DEFAULT 0;

CREATE TABLE stock_movements (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- The order of writing: the pages of an ingredient's movements.
    seq           bigint      GENERATED ALWAYS AS IDENTITY UNIQUE,
    branch_id     uuid        NOT NULL,
    ingredient_id uuid        NOT NULL,
    kind          text        NOT NULL CHECK (kind IN ('sold', 'cancelled', 'delivered', 'counted', 'waste')),
    -- What it added to the stock, in the ingredient's unit; negative when it
    -- took some off.
    amount        bigint      NOT NULL,
    -- counted: the number counted.
    counted       bigint,
    -- sold and cancelled: the order item.
    order_item_id uuid REFERENCES order_items (id),
    -- delivered, counted and waste: the entry it is part of (GOO-53).
    entry_id      uuid,
    note          text,
    staff_id      uuid        NOT NULL REFERENCES staff (id),
    at            timestamptz NOT NULL,

    CONSTRAINT stock_movements_ingredient_of_branch
        FOREIGN KEY (ingredient_id, branch_id) REFERENCES ingredients (id, branch_id),
    CONSTRAINT stock_movements_sold_takes CHECK (kind <> 'sold' OR amount < 0),
    CONSTRAINT stock_movements_cancelled_gives_back CHECK (kind <> 'cancelled' OR amount > 0),
    CONSTRAINT stock_movements_of_an_order_item
        CHECK ((kind IN ('sold', 'cancelled')) = (order_item_id IS NOT NULL)),
    CONSTRAINT stock_movements_count CHECK ((kind = 'counted') = (counted IS NOT NULL))
);

CREATE INDEX stock_movements_ingredient_idx ON stock_movements (ingredient_id, seq);
CREATE INDEX stock_movements_order_item_idx ON stock_movements (order_item_id) WHERE order_item_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION stock_movements_add() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE ingredients SET stock = stock + NEW.amount WHERE id = NEW.ingredient_id;
    RETURN NULL;
END;
$$;

CREATE FUNCTION stock_movements_keep() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a stock movement is never changed or deleted'
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER stock_movements_add
    AFTER INSERT ON stock_movements
    FOR EACH ROW EXECUTE FUNCTION stock_movements_add();

CREATE TRIGGER stock_movements_keep
    BEFORE UPDATE OR DELETE ON stock_movements
    FOR EACH ROW EXECUTE FUNCTION stock_movements_keep();

-- +goose Down
DROP TABLE stock_movements;
DROP FUNCTION stock_movements_keep();
DROP FUNCTION stock_movements_add();
ALTER TABLE ingredients DROP COLUMN stock;
