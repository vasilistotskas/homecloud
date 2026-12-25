-- 0009: when kei last wrote each file (manifest downloaded_at; NULL: not
-- known). A file kei wrote again has the size and hash it had before, so only
-- this tells that the bytes on disk are not the ones that were verified.
ALTER TABLE resources ADD COLUMN downloaded_at TEXT;
