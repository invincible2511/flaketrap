-- From CODEOWNERS. An owner given with a quarantine entry goes before it.
ALTER TABLE tests ADD COLUMN owner TEXT NOT NULL DEFAULT '';
