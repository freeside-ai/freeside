-- The unmerged issues beside a prerequisites_unmerged hold (issue #4974), as
-- JSON: a list of issues, each with whether it closed without a merge, has no
-- columns of its own, as cordoned_launch doesn't. It is NULL on every other
-- hold. domain.PrerequisiteHold.Validate guards it on write and decode.
--
-- One added column, with no rebuild and nothing backfilled.
ALTER TABLE run_hold_observations ADD COLUMN prerequisites TEXT
    CHECK (prerequisites IS NULL OR prerequisites <> '');
