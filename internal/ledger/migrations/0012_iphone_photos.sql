-- 0012: photos an iPhone sends by itself (docs/design.md §8o). They are
-- assets of the library 'iPhone', recorded, verified and scrubbed like the
-- ones from iCloud.

-- The digest of every photo and video in the folder the phone's app delivers
-- to, so each is read once. A file is read again when its size or time
-- changed; a row goes when its file does.
CREATE TABLE inbox_files (
    -- Relative to the folder, '/'-separated.
    path        TEXT    NOT NULL PRIMARY KEY,
    size_bytes  INTEGER NOT NULL CHECK (size_bytes >= 0),
    modified_at TEXT    NOT NULL,
    sha256      TEXT    NOT NULL CHECK (length(sha256) = 64)
) STRICT;

-- Which archived files hold the same bytes: a photo that came both through
-- iCloud and from the phone is shown once.
CREATE INDEX resources_sha256 ON resources (kei_sha256);
