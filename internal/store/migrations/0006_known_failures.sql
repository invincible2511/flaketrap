-- The errors a test is known to fail with. learned_from is 'evidence' when the
-- test also passed on the same code, and 'quarantine' for the errors on record
-- when somebody quarantined it.
CREATE TABLE known_failures (
    test_id      INTEGER NOT NULL REFERENCES tests(id),
    failure_fp   TEXT NOT NULL,
    learned_at   INTEGER NOT NULL,
    learned_from TEXT NOT NULL CHECK (learned_from IN ('evidence', 'quarantine')),
    PRIMARY KEY (test_id, failure_fp)
);

-- SQLite cannot change a CHECK, so the table is built again to add 'mute-known'.
CREATE TABLE quarantine_new (
    test_id    INTEGER PRIMARY KEY REFERENCES tests(id),
    mode       TEXT NOT NULL CHECK (mode IN ('mute-known', 'mute', 'skip')),
    source     TEXT NOT NULL CHECK (source IN ('auto', 'manual')),
    reason     TEXT NOT NULL DEFAULT '',
    owner      TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    expires_at INTEGER
);
INSERT INTO quarantine_new (test_id, mode, source, reason, owner, created_at, expires_at)
    SELECT test_id, mode, source, reason, owner, created_at, expires_at FROM quarantine;
DROP TABLE quarantine;
ALTER TABLE quarantine_new RENAME TO quarantine;
