-- Uploaded runs whose tests have not been scored yet.
CREATE TABLE pending_runs (
    run_id INTEGER PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE
);
INSERT INTO pending_runs (run_id)
    SELECT id FROM runs WHERE created_at >= (SELECT COALESCE(MAX(updated_at), 0) FROM test_status);

-- When background work that covers the whole database last ran.
CREATE TABLE background_jobs (
    name    TEXT PRIMARY KEY,
    last_at INTEGER NOT NULL
);

-- Suites that the last auto-quarantine pass left alone because they have too
-- many flaky tests.
CREATE TABLE over_limit_suites (
    suite_id INTEGER PRIMARY KEY REFERENCES suites(id)
);
