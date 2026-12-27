-- Scoring reads results only through this index, never the table.
CREATE INDEX results_score ON results (test_id, variant, run_id, attempts, failed_attempts);
DROP INDEX results_test;
-- Finds the tests that failed at all, which are few.
CREATE INDEX results_failed ON results (test_id) WHERE failed_attempts > 0;
