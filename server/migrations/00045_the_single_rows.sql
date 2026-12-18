-- Two tables always hold exactly one row, which their own migrations put in:
-- bank_account_list (00014) and buzz_cursor (00012). Emptying a cafe's data
-- by hand on 18 December 2026 took those rows too: the owner's Bank accounts
-- answered 500, and no phone buzzed. This puts each one back where it is
-- missing, and changes nothing where it is there.

-- +goose Up

INSERT INTO bank_account_list DEFAULT VALUES ON CONFLICT (one) DO NOTHING;

-- Buzzes start after the last event that exists now, so that no phone is
-- told of something old.
INSERT INTO buzz_cursor (last_event_id)
SELECT coalesce(max(id), 0) FROM events
ON CONFLICT (one) DO NOTHING;

-- +goose Down

-- The rows belong to 00012 and 00014, which need them: nothing to undo.
SELECT 1;
