-- Banks and the cafe's bank accounts (GOO-7).
--
-- banks is Goom Verify's list of the banks and wallets it checks, as the
-- server last heard it: it asks every minute (the job banks.refresh). The
-- payment screen's tiles are this list.
--
-- bank_accounts is the owner's list of the cafe's and the branches'
-- accounts, which a payment must reach. Goom Verify holds a copy: the
-- server sends the whole list after each change, and again until it
-- arrives (the job banks.send_accounts).

-- +goose Up

CREATE TABLE banks (
    code     text    PRIMARY KEY CHECK (char_length(code) BETWEEN 1 AND 64),
    name     text    NOT NULL CHECK (btrim(name) <> ''),
    kind     text    NOT NULL CHECK (kind IN ('bank', 'wallet')),
    down     boolean NOT NULL,
    -- Goom Verify's order, which the tiles keep.
    position integer NOT NULL UNIQUE CHECK (position >= 0)
);

-- When Goom Verify last answered with its list. No row: it never has.
CREATE TABLE banks_heard (
    one      boolean     PRIMARY KEY DEFAULT true CHECK (one),
    heard_at timestamptz NOT NULL
);

-- An account of the whole cafe (branch_id NULL) or of one branch. The bank
-- is a code of Goom Verify's list when it was saved; it has no foreign
-- key, because that list changes without the owner.
CREATE TABLE bank_accounts (
    -- The owner's order.
    position  integer PRIMARY KEY CHECK (position >= 0),
    branch_id uuid REFERENCES branches (id),
    bank      text    NOT NULL CHECK (char_length(bank) BETWEEN 1 AND 64),
    number    text    NOT NULL CHECK (number ~ '^[0-9]{1,64}$'),

    -- An account is listed once, for the cafe or for one branch.
    CONSTRAINT bank_accounts_once UNIQUE (bank, number)
);

-- The list as a whole: one row. Each change of the owner's is one more
-- version; Goom Verify holds sent_version.
CREATE TABLE bank_account_list (
    one          boolean     PRIMARY KEY DEFAULT true CHECK (one),
    version      bigint      NOT NULL DEFAULT 0,
    changed_at   timestamptz,
    changed_by   uuid REFERENCES staff (id),
    sent_version bigint      NOT NULL DEFAULT 0 CHECK (sent_version <= version),
    sent_at      timestamptz,

    CONSTRAINT bank_account_list_changed_says_who CHECK ((changed_at IS NULL) = (changed_by IS NULL))
);
INSERT INTO bank_account_list DEFAULT VALUES;

-- +goose Down

DROP TABLE bank_account_list;
DROP TABLE bank_accounts;
DROP TABLE banks_heard;
DROP TABLE banks;
