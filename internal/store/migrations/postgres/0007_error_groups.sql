-- The problem behind the message, which different tests can share: '' when the
-- message does not tell, NULL when nobody looked yet.
ALTER TABLE failure_samples ADD COLUMN error_id TEXT COLLATE "C";
CREATE INDEX failure_samples_error ON failure_samples (error_id, test_id);
