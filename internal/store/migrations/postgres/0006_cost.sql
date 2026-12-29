-- How long the tests of the run took, as the command measured it; 0 when it
-- did not.
ALTER TABLE runs ADD COLUMN duration_ms BIGINT NOT NULL DEFAULT 0;

-- Why the test failed when the change is not to blame: 'flaky', or 'broken'
-- when it already failed before. Empty when nothing shows that.
ALTER TABLE results ADD COLUMN cause TEXT NOT NULL DEFAULT '';
-- Whether quarantine kept the failure from breaking the build. Entries that
-- ended are deleted, so this cannot be found out later.
ALTER TABLE results ADD COLUMN muted BOOLEAN NOT NULL DEFAULT FALSE;
-- Before this version nobody recorded it, so take every failure since the test
-- first went into quarantine.
UPDATE results SET muted = TRUE
    WHERE failed_attempts > 0 AND outcome = 'failed'
        AND test_id IN (SELECT test_id FROM audit_events WHERE action = 'quarantine')
        AND EXISTS (SELECT 1 FROM audit_events a, runs ru WHERE a.test_id = results.test_id AND a.action = 'quarantine'
            AND ru.id = results.run_id AND a.at <= ru.created_at);

-- What the test cost in the scoring window.
ALTER TABLE test_status ADD COLUMN builds_broken INTEGER NOT NULL DEFAULT 0;
ALTER TABLE test_status ADD COLUMN lost_ms BIGINT NOT NULL DEFAULT 0;
ALTER TABLE test_status ADD COLUMN lost_estimated BOOLEAN NOT NULL DEFAULT FALSE;

-- What flaky tests cost on each day (UTC). suite_id is 0 for the repository
-- as a whole, because one build can have several suites. flaky_tests is the
-- number of FLAKY tests at the end of the day, NULL if nobody counted them.
CREATE TABLE cost_days (
    repo_id        BIGINT NOT NULL REFERENCES repos(id),
    suite_id       BIGINT NOT NULL,
    day            BIGINT NOT NULL,
    builds         INTEGER NOT NULL,
    builds_broken  INTEGER NOT NULL,
    lost_ms        BIGINT NOT NULL,
    lost_estimated BOOLEAN NOT NULL,
    flaky_tests    INTEGER,
    PRIMARY KEY (repo_id, suite_id, day)
);
