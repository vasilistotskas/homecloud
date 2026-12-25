-- 0011: resources.local_path relative to the archive, '/'-separated
-- (Photos/2024/03/IMG_1.HEIC), as icloud_drive_files and rendition_repairs
-- already are: an absolute path changes with the drive or computer, and a
-- file that moved has to be verified, scrubbed and copied all over again.
--
-- :archive_root is the folder of this ledger, storage.root, with its
-- separator at the end. On Linux '\' is a character of a name, not a
-- separator. A path outside the archive becomes NULL, which the column
-- refuses: the migration then changes nothing.
UPDATE resources SET local_path = CASE
    WHEN substr(local_path, 1, length(:archive_root)) <> :archive_root THEN NULL
    WHEN substr(:archive_root, 1, 1) = '/' THEN substr(local_path, length(:archive_root) + 1)
    ELSE replace(substr(local_path, length(:archive_root) + 1), '\', '/')
END;
