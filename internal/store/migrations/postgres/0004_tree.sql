-- The git tree of the commit: the same for two commits with the same files.
ALTER TABLE runs ADD COLUMN tree TEXT NOT NULL DEFAULT '';
