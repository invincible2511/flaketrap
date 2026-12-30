-- The test runners that wrote the reports, separated by commas.
ALTER TABLE runs ADD COLUMN runner TEXT NOT NULL DEFAULT '';
