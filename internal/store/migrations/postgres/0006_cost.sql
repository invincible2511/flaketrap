-- How long the tests of the run took, as the command measured it; 0 when it
-- did not.
ALTER TABLE runs ADD COLUMN duration_ms BIGINT NOT NULL DEFAULT 0;

-- The time of all tests of the run added up, or NULL until something needs it.
ALTER TABLE runs ADD COLUMN tests_ms BIGINT;

-- The results with a failed attempt, which are few. They have a table of their
-- own, so that what is found out about them later does not rewrite results.
CREATE TABLE failures (
    run_id     BIGINT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    test_id    BIGINT NOT NULL REFERENCES tests(id),
    -- The time of the failed attempts.
    lost_ms    DOUBLE PRECISION NOT NULL,
    -- Whether no attempt passed.
    red        BOOLEAN NOT NULL,
    -- Whether quarantine kept the failure from breaking the build. Entries that
    -- ended are deleted, so this cannot be found out later.
    muted      BOOLEAN NOT NULL,
    variant    TEXT COLLATE "C" NOT NULL,
    -- Why the test failed when the change is not to blame: 'flaky', or 'broken'
    -- when it already failed before. Empty when nothing shows that.
    cause      TEXT NOT NULL DEFAULT '',
    failure_fp TEXT NOT NULL,
    PRIMARY KEY (run_id, test_id, variant)
) WITH (fillfactor = 80); -- so that a new cause does not touch the indexes
CREATE INDEX failures_test ON failures (test_id, run_id);
-- Nobody recorded before this version what was muted, so take every failure
-- since the test first went into quarantine.
INSERT INTO failures (run_id, test_id, variant, red, lost_ms, failure_fp, muted)
    SELECT r.run_id, r.test_id, r.variant, r.outcome = 'failed',
        1.0 * r.duration_ms * r.failed_attempts / CASE WHEN r.attempts > r.failed_attempts THEN r.attempts ELSE r.failed_attempts END,
        r.failure_fp,
        r.outcome = 'failed' AND EXISTS (SELECT 1 FROM audit_events a, runs ru WHERE a.test_id = r.test_id AND a.action = 'quarantine'
            AND ru.id = r.run_id AND a.at <= ru.created_at)
    FROM results r WHERE r.failed_attempts > 0;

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
