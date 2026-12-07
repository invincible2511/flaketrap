-- Times are Unix milliseconds (UTC).

CREATE TABLE repos (
    id   INTEGER PRIMARY KEY,
    name TEXT NOT NULL UNIQUE
);

CREATE TABLE suites (
    id      INTEGER PRIMARY KEY,
    repo_id INTEGER NOT NULL REFERENCES repos(id),
    name    TEXT NOT NULL,
    UNIQUE (repo_id, name)
);

CREATE TABLE runs (
    id             INTEGER PRIMARY KEY,
    suite_id       INTEGER NOT NULL REFERENCES suites(id),
    sha            TEXT NOT NULL DEFAULT '',
    branch         TEXT NOT NULL DEFAULT '',
    pr             INTEGER NOT NULL DEFAULT 0,
    ci_run_id      TEXT NOT NULL DEFAULT '',
    ci_job         TEXT NOT NULL DEFAULT '',
    ci_attempt     INTEGER NOT NULL DEFAULT 0,
    variant        TEXT NOT NULL DEFAULT '',
    total          INTEGER NOT NULL,
    failed         INTEGER NOT NULL,
    infra_excluded INTEGER NOT NULL DEFAULT 0,
    cancelled      INTEGER NOT NULL DEFAULT 0,
    started_at     INTEGER NOT NULL,
    commit_time    INTEGER,
    created_at     INTEGER NOT NULL,
    idem_key       TEXT NOT NULL UNIQUE
);
CREATE INDEX runs_started_at ON runs (started_at);
CREATE INDEX runs_suite_sha ON runs (suite_id, sha);

CREATE TABLE tests (
    id         INTEGER PRIMARY KEY,
    suite_id   INTEGER NOT NULL REFERENCES suites(id),
    key_hash   TEXT NOT NULL,
    key        TEXT NOT NULL,
    classname  TEXT NOT NULL,
    name       TEXT NOT NULL,
    file       TEXT NOT NULL DEFAULT '',
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    UNIQUE (suite_id, key_hash)
);

-- variant is the effective variant: the run's variant joined with any
-- per-result variant (a Playwright project) by "/".
CREATE TABLE results (
    run_id          INTEGER NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    test_id         INTEGER NOT NULL REFERENCES tests(id),
    variant         TEXT NOT NULL DEFAULT '',
    outcome         TEXT NOT NULL CHECK (outcome IN ('passed', 'failed', 'skipped')),
    attempts        INTEGER NOT NULL,
    failed_attempts INTEGER NOT NULL,
    duration_ms     INTEGER NOT NULL,
    failure_fp      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, test_id, variant)
);
CREATE INDEX results_test ON results (test_id, variant);

CREATE TABLE test_status (
    test_id       INTEGER NOT NULL REFERENCES tests(id),
    variant       TEXT NOT NULL DEFAULT '',
    state         TEXT NOT NULL,
    score         REAL NOT NULL,
    rank          REAL NOT NULL,
    runs          INTEGER NOT NULL,
    red_runs      INTEGER NOT NULL,
    commits       INTEGER NOT NULL,
    mixed_commits INTEGER NOT NULL,
    flips         INTEGER NOT NULL,
    last_evidence INTEGER,
    since         INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL,
    PRIMARY KEY (test_id, variant)
);
CREATE INDEX test_status_state ON test_status (state);

CREATE TABLE quarantine (
    test_id    INTEGER PRIMARY KEY REFERENCES tests(id),
    mode       TEXT NOT NULL CHECK (mode IN ('mute', 'skip')),
    source     TEXT NOT NULL CHECK (source IN ('auto', 'manual')),
    reason     TEXT NOT NULL DEFAULT '',
    owner      TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER
);

CREATE TABLE failure_samples (
    id         INTEGER PRIMARY KEY,
    test_id    INTEGER NOT NULL REFERENCES tests(id),
    run_id     INTEGER REFERENCES runs(id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL,
    failure_fp TEXT NOT NULL DEFAULT '',
    message    TEXT NOT NULL
);
CREATE INDEX failure_samples_test ON failure_samples (test_id, created_at);

CREATE TABLE audit_events (
    id      INTEGER PRIMARY KEY,
    at      INTEGER NOT NULL,
    actor   TEXT NOT NULL,
    action  TEXT NOT NULL,
    test_id INTEGER REFERENCES tests(id),
    detail  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE tokens (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL,
    hash         TEXT NOT NULL UNIQUE,
    scope        TEXT NOT NULL CHECK (scope IN ('ingest', 'read', 'admin')),
    repo_id      INTEGER REFERENCES repos(id),
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER,
    revoked_at   INTEGER
);
