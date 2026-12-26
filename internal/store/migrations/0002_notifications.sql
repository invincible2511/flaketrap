-- One row per event delivered to a sink, so each event is sent once.
CREATE TABLE notifications_sent (
    sink    TEXT NOT NULL,
    id      TEXT NOT NULL,
    sent_at INTEGER NOT NULL,
    PRIMARY KEY (sink, id)
);
CREATE INDEX notifications_sent_at ON notifications_sent (sent_at);
