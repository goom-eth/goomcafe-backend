-- The waiter app signs in with the staff code and PIN, as the Goom Verify app
-- does (GOO-163; Bisrat Beriso, 10 Dec 2026: no join code). A phone is known
-- by its own random id, which the app makes once and sends with every
-- sign-in, so that the manager still sees which phones are used and can sign
-- a lost one out. The id is not a secret: the token is.
--
-- A waiter's "Ready for my shift" is kept with the waiter: off, nothing
-- buzzes their phone.

-- +goose Up

DROP TABLE join_codes;

-- A phone joined before has no id from the app: it gets one no app sends,
-- and is a new phone on its next sign-in.
ALTER TABLE staff_devices ADD COLUMN phone_id text;
UPDATE staff_devices SET phone_id = 'joined-' || id::text;
ALTER TABLE staff_devices
    ALTER COLUMN phone_id SET NOT NULL,
    ADD CONSTRAINT staff_devices_phone_id_check CHECK (phone_id <> '' AND length(phone_id) <= 128);
CREATE UNIQUE INDEX staff_devices_staff_phone_key ON staff_devices (staff_id, phone_id);

DROP INDEX staff_devices_secret_hash_key;
ALTER TABLE staff_devices DROP COLUMN secret_hash;

ALTER TABLE staff ADD COLUMN on_shift boolean NOT NULL DEFAULT false;

-- +goose Down

ALTER TABLE staff DROP COLUMN on_shift;

-- A phone gets a secret no phone holds: it must join again.
ALTER TABLE staff_devices ADD COLUMN secret_hash text;
UPDATE staff_devices SET secret_hash = encode(sha256(convert_to('signed-in-' || id::text, 'UTF8')), 'hex');
ALTER TABLE staff_devices
    ALTER COLUMN secret_hash SET NOT NULL,
    ADD CONSTRAINT staff_devices_secret_hash_check CHECK (secret_hash <> '');
CREATE UNIQUE INDEX staff_devices_secret_hash_key ON staff_devices (secret_hash);

DROP INDEX staff_devices_staff_phone_key;
ALTER TABLE staff_devices DROP COLUMN phone_id;

CREATE TABLE join_codes (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    branch_id  uuid        NOT NULL REFERENCES branches (id),
    staff_id   uuid        NOT NULL REFERENCES staff (id),
    code_hash  text        NOT NULL CHECK (code_hash <> ''),
    created_by uuid        NOT NULL REFERENCES staff (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    device_id  uuid REFERENCES staff_devices (id),

    CONSTRAINT join_codes_expire_after_creation CHECK (expires_at > created_at),
    CONSTRAINT join_codes_used_together
        CHECK ((used_at IS NULL) = (device_id IS NULL))
);

CREATE UNIQUE INDEX join_codes_code_hash_key ON join_codes (code_hash);
CREATE INDEX join_codes_staff_id_idx ON join_codes (staff_id);
