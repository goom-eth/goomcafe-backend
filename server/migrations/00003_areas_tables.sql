-- Areas and tables of a branch. Each table has a sticker code: the random
-- part of the address its QR sticker opens (/t/<sticker code>).
--
-- First version, from the technical design's table list. GOO-123 builds the
-- endpoints and may still change these tables with the phase 1 contract.

-- +goose Up

CREATE TABLE areas (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id  uuid        NOT NULL REFERENCES branches (id),
    name       text        NOT NULL CHECK (btrim(name) <> ''),
    name_am    text,
    sort_order integer     NOT NULL DEFAULT 0,
    active     boolean     NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),

    -- Lets a table point at (area, branch) together, so that a table's area
    -- is always in the table's own branch.
    CONSTRAINT areas_id_branch_key UNIQUE (id, branch_id)
);

CREATE UNIQUE INDEX areas_branch_name_key ON areas (branch_id, lower(name)) WHERE active;

CREATE TRIGGER areas_set_updated_at
    BEFORE UPDATE ON areas
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE tables (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id    uuid        NOT NULL REFERENCES branches (id),
    area_id      uuid        NOT NULL,
    -- The number on the sticker and on every screen: table 7.
    number       integer     NOT NULL CHECK (number > 0),
    -- Random, and long enough that nobody guesses one. Replacing a lost
    -- sticker writes a new code here; the old one then opens nothing.
    sticker_code text        NOT NULL CHECK (length(sticker_code) >= 12),
    active       boolean     NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT tables_area_in_same_branch
        FOREIGN KEY (area_id, branch_id) REFERENCES areas (id, branch_id)
);

-- One sticker opens one table, in the whole cafe.
CREATE UNIQUE INDEX tables_sticker_code_key ON tables (sticker_code);
-- A branch has one table 7 at a time.
CREATE UNIQUE INDEX tables_branch_number_key ON tables (branch_id, number) WHERE active;
CREATE INDEX tables_area_id_idx ON tables (area_id);

CREATE TRIGGER tables_set_updated_at
    BEFORE UPDATE ON tables
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE tables;
DROP TABLE areas;
