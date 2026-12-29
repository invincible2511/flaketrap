-- See ../0006_known_failures.sql.
CREATE TABLE known_failures (
    test_id      BIGINT NOT NULL REFERENCES tests(id),
    failure_fp   TEXT NOT NULL,
    learned_at   BIGINT NOT NULL,
    learned_from TEXT NOT NULL CHECK (learned_from IN ('evidence', 'quarantine')),
    PRIMARY KEY (test_id, failure_fp)
);

ALTER TABLE quarantine DROP CONSTRAINT quarantine_mode_check;
ALTER TABLE quarantine ADD CONSTRAINT quarantine_mode_check CHECK (mode IN ('mute-known', 'mute', 'skip'));
