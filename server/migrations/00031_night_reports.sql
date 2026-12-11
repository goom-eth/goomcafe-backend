-- The night report (GOO-62): each branch's closing time, which ends its
-- day (point 24), and the night reports, one a branch a day, kept as they
-- were made at the closing time.
--
-- A day is named by its date. Monday's day ends at Monday's closing time,
-- or, for a closing time before noon, at that time on Tuesday morning; it
-- begins where the day before ended. A report keeps its own start and end,
-- so a new closing time changes no day that has ended.

-- +goose Up

-- Minutes after midnight, Addis time: 0 is midnight, until a manager sets
-- it.
ALTER TABLE branches
    ADD COLUMN closing_minute smallint NOT NULL DEFAULT 0
        CONSTRAINT branches_closing_minute_in_a_day CHECK (closing_minute BETWEEN 0 AND 1439);

CREATE TABLE night_reports (
    branch_id   uuid        NOT NULL REFERENCES branches (id),
    day         date        NOT NULL,
    starts_at   timestamptz NOT NULL,
    ends_at     timestamptz NOT NULL,
    produced_at timestamptz NOT NULL,
    -- The report, as the contract's NightReport, written as it was made.
    -- json, not jsonb: it keeps the very text.
    report      json        NOT NULL,

    PRIMARY KEY (branch_id, day),
    CONSTRAINT night_reports_day_has_time CHECK (starts_at < ends_at),
    CONSTRAINT night_reports_made_after CHECK (produced_at >= ends_at)
);

-- +goose StatementBegin
CREATE FUNCTION night_reports_keep() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    RAISE EXCEPTION 'a night report is never changed or removed' USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER night_reports_keep
    BEFORE UPDATE OR DELETE ON night_reports
    FOR EACH ROW EXECUTE FUNCTION night_reports_keep();

-- +goose Down

DROP TABLE night_reports;
DROP FUNCTION night_reports_keep();
ALTER TABLE branches DROP COLUMN closing_minute;
