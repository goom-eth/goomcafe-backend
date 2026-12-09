-- The cafe, its branches and its staff: what a login needs.
--
-- Conventions for every table (server/ARCHITECTURE.md, section 6):
--   * IDs are UUIDs, made by the database.
--   * Times are timestamptz, in UTC.
--   * Money is a whole number of cents, in a bigint. Never a float.
--   * A list of allowed values is text with a CHECK, not an enum type: a new
--     value is then one small migration.
--   * Rows are switched off (active = false), not deleted, once anything can
--     point at them.

-- +goose Up

-- Keeps updated_at right whoever writes the UPDATE.
-- +goose StatementBegin
CREATE FUNCTION set_updated_at() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    NEW.updated_at := now();
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- One installation is one cafe: this table holds exactly one row.
CREATE TABLE cafe (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text        NOT NULL CHECK (btrim(name) <> ''),
    address     text        NOT NULL DEFAULT '',
    -- The languages the guest page offers. The first one is shown first.
    languages   text[]      NOT NULL DEFAULT ARRAY ['en', 'am']
        CHECK (cardinality(languages) > 0 AND languages <@ ARRAY ['en', 'am']),
    -- The calendar for dates on pages and reports.
    calendar    text        NOT NULL CHECK (calendar IN ('ethiopian', 'gregorian')),
    -- VAT is inside every price. The rate is in hundredths of a percent:
    -- 1500 is 15%. The VAT part of a price is price * rate / (10000 + rate).
    vat_rate_bp integer     NOT NULL CHECK (vat_rate_bp BETWEEN 0 AND 10000),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- A second row cannot be inserted: every row has the same value here.
CREATE UNIQUE INDEX cafe_only_one_row ON cafe ((true));

CREATE TRIGGER cafe_set_updated_at
    BEFORE UPDATE ON cafe
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE branches (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    address    text        NOT NULL DEFAULT '',
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- "Bole" and "bole" are the same branch to everyone who reads a report.
CREATE UNIQUE INDEX branches_name_key ON branches (lower(name));

CREATE TRIGGER branches_set_updated_at
    BEFORE UPDATE ON branches
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE staff (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- The owner belongs to no branch. Everyone else belongs to exactly one.
    branch_id     uuid REFERENCES branches (id),
    role          text        NOT NULL CHECK (role IN ('owner', 'manager', 'waiter')),
    name          text        NOT NULL CHECK (btrim(name) <> ''),
    -- The owner's phone number, or a manager's or waiter's code.
    login         text        NOT NULL CHECK (btrim(login) <> ''),
    -- bcrypt of the owner's password, or of a manager's or waiter's PIN.
    secret_hash   text        NOT NULL CHECK (secret_hash <> ''),
    -- Carried in every token. It grows when the PIN or password changes or
    -- the person is moved, so the tokens given before stop working.
    token_version integer     NOT NULL DEFAULT 1 CHECK (token_version > 0),
    -- What buzzes a waiter's phone (decisions, section 8).
    buzz_setting  text        NOT NULL DEFAULT 'important'
        CHECK (buzz_setting IN ('all', 'important', 'silent')),
    active        boolean     NOT NULL DEFAULT true,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT staff_only_the_owner_has_no_branch
        CHECK ((role = 'owner') = (branch_id IS NULL))
);

-- A login names one person. It stays taken after that person is switched
-- off, so the audit log never points at two people.
CREATE UNIQUE INDEX staff_login_key ON staff (lower(login));
CREATE INDEX staff_branch_id_idx ON staff (branch_id);

CREATE TRIGGER staff_set_updated_at
    BEFORE UPDATE ON staff
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE staff;
DROP TABLE branches;
DROP TABLE cafe;
DROP FUNCTION set_updated_at();
