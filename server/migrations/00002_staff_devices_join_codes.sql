-- Waiter phones: a phone joins once, with a one-time code from the manager's
-- screen, and then proves itself on every request.
--
-- First version, from the technical design's table list. GOO-88 builds the
-- joining and may still change these tables with the phase 1 contract.

-- +goose Up

-- A phone that joined. It belongs to one person; the branch is that person's.
CREATE TABLE staff_devices (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    staff_id     uuid        NOT NULL REFERENCES staff (id),
    -- The phone's own secret, made at joining and kept on the phone. Only
    -- its SHA-256 is stored here: the secret is long and random, so a fast
    -- hash is safe, and it is checked on every request.
    secret_hash  text        NOT NULL CHECK (secret_hash <> ''),
    -- What the phone calls itself ("Samsung A14"), for the manager's list.
    label        text        NOT NULL DEFAULT '',
    -- Google's notification token for this phone. The buzzes use it.
    push_token   text,
    last_seen_at timestamptz,
    -- A removed phone is refused at once. The row stays, as the record.
    removed_at   timestamptz,
    removed_by   uuid REFERENCES staff (id),
    created_at   timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT staff_devices_removed_together
        CHECK ((removed_at IS NULL) = (removed_by IS NULL))
);

CREATE UNIQUE INDEX staff_devices_secret_hash_key ON staff_devices (secret_hash);
CREATE INDEX staff_devices_staff_id_idx ON staff_devices (staff_id);

-- A one-time code, shown as a QR on the manager's screen, for one person's
-- phone. It works once and has a short life.
CREATE TABLE join_codes (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id  uuid        NOT NULL REFERENCES branches (id),
    -- Whose phone may join with it.
    staff_id   uuid        NOT NULL REFERENCES staff (id),
    -- The SHA-256 of the code. The code itself is shown once and not kept.
    code_hash  text        NOT NULL CHECK (code_hash <> ''),
    created_by uuid        NOT NULL REFERENCES staff (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    -- Set by the one request that wins: "UPDATE … WHERE used_at IS NULL".
    used_at    timestamptz,
    device_id  uuid REFERENCES staff_devices (id),

    CONSTRAINT join_codes_expire_after_creation CHECK (expires_at > created_at),
    CONSTRAINT join_codes_used_together
        CHECK ((used_at IS NULL) = (device_id IS NULL))
);

CREATE UNIQUE INDEX join_codes_code_hash_key ON join_codes (code_hash);
CREATE INDEX join_codes_staff_id_idx ON join_codes (staff_id);

-- +goose Down
DROP TABLE join_codes;
DROP TABLE staff_devices;
