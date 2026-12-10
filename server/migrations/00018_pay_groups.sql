-- Paying together (GOO-5): open visits of one branch, paid as one. The
-- group holds the payments; each visit keeps its own bill.

-- +goose Up

CREATE TABLE pay_groups (
    id        uuid PRIMARY KEY,
    branch_id uuid        NOT NULL REFERENCES branches (id),
    -- open, settled at 0 with its visits, closed unpaid with them, or
    -- undone before its first payment: the tables then pay alone.
    state     text        NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'settled', 'closed_unpaid', 'undone')),
    made_by   uuid        NOT NULL REFERENCES staff (id),
    made_at   timestamptz NOT NULL,
    undone_by uuid REFERENCES staff (id),
    undone_at timestamptz,

    CONSTRAINT pay_groups_id_branch_key UNIQUE (id, branch_id),
    CONSTRAINT pay_groups_undone_says_who CHECK (
        (state = 'undone') = (undone_by IS NOT NULL) AND (undone_by IS NULL) = (undone_at IS NULL)
    )
);

-- A group's visits, in the order they were given. A visit is in one group
-- that is not undone at most: the group is made with the visits' tables
-- locked, and refuses a visit in an open group, or one that is closed.
CREATE TABLE pay_group_visits (
    pay_group_id uuid    NOT NULL,
    branch_id    uuid    NOT NULL,
    visit_id     uuid    NOT NULL,
    position     integer NOT NULL CHECK (position >= 0),

    PRIMARY KEY (pay_group_id, visit_id),
    CONSTRAINT pay_group_visits_position_key UNIQUE (pay_group_id, position),
    CONSTRAINT pay_group_visits_group_in_branch FOREIGN KEY (pay_group_id, branch_id) REFERENCES pay_groups (id, branch_id),
    CONSTRAINT pay_group_visits_visit_in_branch FOREIGN KEY (visit_id, branch_id) REFERENCES table_visits (id, branch_id)
);

CREATE INDEX pay_group_visits_visit_id_idx ON pay_group_visits (visit_id);

-- A payment, and a check's try, are a visit's or a group's.
ALTER TABLE payments
    ALTER COLUMN visit_id DROP NOT NULL,
    ADD COLUMN pay_group_id uuid,
    ADD CONSTRAINT payments_group_in_branch FOREIGN KEY (pay_group_id, branch_id) REFERENCES pay_groups (id, branch_id),
    ADD CONSTRAINT payments_pays_one CHECK ((visit_id IS NULL) <> (pay_group_id IS NULL));

CREATE INDEX payments_pay_group_id_idx ON payments (pay_group_id, taken_at) WHERE pay_group_id IS NOT NULL;

ALTER TABLE check_tries
    ALTER COLUMN visit_id DROP NOT NULL,
    ADD COLUMN pay_group_id uuid,
    ADD CONSTRAINT check_tries_group_in_branch FOREIGN KEY (pay_group_id, branch_id) REFERENCES pay_groups (id, branch_id),
    ADD CONSTRAINT check_tries_for_one CHECK ((visit_id IS NULL) <> (pay_group_id IS NULL));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.pay_group_id, NEW.kind, NEW.client_id, NEW.amount_cents,
        NEW.sales_cents, NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.reference, NEW.paid_at, NEW.taken_by,
        NEW.taken_at, NEW.moved_payment_id, NEW.moved_by, NEW.moved_at, NEW.move_reason)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.pay_group_id, OLD.kind, OLD.client_id, OLD.amount_cents,
        OLD.sales_cents, OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.reference, OLD.paid_at, OLD.taken_by,
        OLD.taken_at, OLD.moved_payment_id, OLD.moved_by, OLD.moved_at, OLD.move_reason)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION payments_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    IF (NEW.id, NEW.branch_id, NEW.visit_id, NEW.kind, NEW.client_id, NEW.amount_cents, NEW.sales_cents,
        NEW.rounding_cents, NEW.tip_cents, NEW.bank, NEW.reference, NEW.paid_at, NEW.taken_by, NEW.taken_at,
        NEW.moved_payment_id, NEW.moved_by, NEW.moved_at, NEW.move_reason)
       IS DISTINCT FROM
       (OLD.id, OLD.branch_id, OLD.visit_id, OLD.kind, OLD.client_id, OLD.amount_cents, OLD.sales_cents,
        OLD.rounding_cents, OLD.tip_cents, OLD.bank, OLD.reference, OLD.paid_at, OLD.taken_by, OLD.taken_at,
        OLD.moved_payment_id, OLD.moved_by, OLD.moved_at, OLD.move_reason)
       OR (NEW.payer_name IS DISTINCT FROM OLD.payer_name AND NEW.payer_name IS NOT NULL) THEN
        RAISE EXCEPTION 'a payment is never changed: only its payer''s name is removed'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

ALTER TABLE check_tries
    DROP CONSTRAINT check_tries_for_one,
    DROP CONSTRAINT check_tries_group_in_branch,
    DROP COLUMN pay_group_id,
    ALTER COLUMN visit_id SET NOT NULL;

DROP INDEX payments_pay_group_id_idx;
ALTER TABLE payments
    DROP CONSTRAINT payments_pays_one,
    DROP CONSTRAINT payments_group_in_branch,
    DROP COLUMN pay_group_id,
    ALTER COLUMN visit_id SET NOT NULL;

DROP TABLE pay_group_visits;
DROP TABLE pay_groups;
