# Off-site copy

Until the NAS has a second copy, the archive is on one drive in one building. Before you delete
anything from iCloud, keep an encrypted copy elsewhere (homecloud #2). With `[offsite]` set, the
agent runs [restic](https://restic.net) after the other maintenance jobs, every
`offsite.interval`:

1. a snapshot of `storage.root` and `backup.dir` (without `.cache`, the live ledger file and
   downloads in progress), encrypted on this computer before anything leaves it. Only what
   changed is uploaded. A run stops after `offsite.max_duration` and the next run continues, so a
   first copy of hundreds of gigabytes never holds up the photo syncs for long;
2. `restic check --read-data-subset n/t`: downloads and decrypts the next of `offsite.read_parts`
   parts of the copy, so all of it is read back every `read_parts` runs;
3. restores `offsite.sample_files` Photos files and as many iCloud Drive files (those checked
   longest ago first) and one file of an iPhone backup copy from the new snapshot, and compares
   each with the SHA-256 in the ledger. A file that differs is an Events entry (Off-site copy).

Then, as a run of its own, a snapshot of every folder of the Files page (`[[files.locations]]`),
without unfinished uploads and the trash. A folder that cannot be read alerts and is tried again
at the next cycle, and never affects the archive's copy. The check in step 2 reads their data
back too; there is no recorded checksum to compare them with, as step 3 does. What you delete
from a folder stays in its older snapshots.

Damage, a failed run and a copy older than `offsite.stale_after` alert. The Overview card shows
how current the archive's copy is, the Files page the same for each folder, and the Activity tab
every run.

**Set it up with Google Drive** (any restic repository works; Drive is reached through
[rclone](https://rclone.org), with the `drive.file` scope, so rclone sees only the files it made):

1. In Google Cloud Console create a project, enable the Google Drive API, configure the OAuth
   consent screen (External) with only the `.../auth/drive.file` scope, **publish** it (an app
   left in Testing loses its sign-in every 7 days), and create an OAuth client of type
   *Desktop app* (rclone's docs, "Making your own client_id": rclone's shared client is being
   retired). Keep the client's JSON in your password manager.
2. Create rclone's remote in the per-user state folder; it opens Google's consent page, where you
   pick the account and allow access:
   `rclone config create homecloud-offsite drive scope=drive.file client_id=<id> client_secret=<secret> --config "%LOCALAPPDATA%\homecloud\rclone.conf"`
3. Add `[offsite]` to the config, run `homecloud offsite init`, and **save
   `%LOCALAPPDATA%\homecloud\offsite-password` in your password manager**: without it the copy
   cannot be restored. Restart the agent; `homecloud doctor` checks the pinned versions and that
   the state folder is this account's alone.

Google Drive has no object lock: anyone holding this computer's rclone token could delete the
copy (Drive's trash keeps deleted files for 30 days). homecloud never deletes from the repository
and never prunes it.

**Restore** on any computer with restic, rclone, the password and the rclone remote:
`restic -r rclone:homecloud-offsite:homecloud-offsite snapshots`, then
`restic -r … restore latest --tag homecloud --target <folder>` for the archive (or `--include`
one path; Windows paths read `/E/HomeCloud/...` inside a snapshot), and
`restic -r … restore latest --tag homecloud-files --path <the folder's path> --target <folder>`
for a folder of the Files page.
