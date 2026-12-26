-- A UI sign-in. The cookie holds a random secret of its own, so signing out
-- ends access and the API token never sits in a browser.
CREATE TABLE sessions (
    hash       TEXT PRIMARY KEY,
    token_id   INTEGER NOT NULL REFERENCES tokens(id),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX sessions_token ON sessions (token_id);
CREATE INDEX sessions_expires_at ON sessions (expires_at);
