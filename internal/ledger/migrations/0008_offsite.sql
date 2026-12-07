-- 0008: the off-site copy (restic, docs/design.md §8n). When each archived
-- file was last restored from an off-site snapshot and matched its SHA-256
-- (NULL: never, or the file changed since), so each run samples those checked
-- longest ago first. An iPhone backup copy is sampled as a whole: one of its
-- files per run.
ALTER TABLE resources ADD COLUMN offsite_checked_at TEXT;
ALTER TABLE icloud_drive_files ADD COLUMN offsite_checked_at TEXT;
ALTER TABLE iphone_backup_copies ADD COLUMN offsite_checked_at TEXT;
