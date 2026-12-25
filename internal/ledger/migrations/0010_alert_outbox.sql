-- 0010: alerts about something that happened once (a file that no longer
-- matches, a device that was paired), kept here until ntfy has taken them.
-- An alert about a condition that lasts needs no row: it is sent again while
-- the condition holds (alert_throttle).
CREATE TABLE alert_outbox (
    id        INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    queued_at TEXT    NOT NULL,
    title     TEXT    NOT NULL,
    body      TEXT    NOT NULL,
    priority  INTEGER NOT NULL,
    tags      TEXT    NOT NULL -- a JSON array
) STRICT;
