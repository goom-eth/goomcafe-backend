-- The owner's own settings. They are kept with his account, not on a
-- screen, so that they follow him to another phone or computer.
--
-- One setting so far: whether the owner's pages also show the managers'
-- setup screens. Off until he switches it on (decisions, section 11).

-- +goose Up

ALTER TABLE staff
    ADD COLUMN show_setup_tools boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT staff_only_the_owner_has_setup_tools
        CHECK (role = 'owner' OR NOT show_setup_tools);

-- +goose Down
ALTER TABLE staff
    DROP CONSTRAINT staff_only_the_owner_has_setup_tools,
    DROP COLUMN show_setup_tools;
