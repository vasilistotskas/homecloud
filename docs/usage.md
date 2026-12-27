# Using homecloud

## Commands

| Command | Purpose |
|---|---|
| `homecloud archive init --root R` | Mark `R` as a new archive (writes `homecloud-archive.json`, never replaces one) and print its id for `storage.archive_id` |
| `homecloud doctor` | Read-only checks: archive root and identity, that the archive, the ledger backups and kei's folder are this account's alone, free space, backup dir on another drive, generated kei config, pinned tool versions, the health of every drive and RAID array under the archive, iPhone backup folders and the incoming folder, the Files locations, and with `[offsite]` restic's and rclone's versions and the state folder holding their secrets |
| `homecloud open [--print]` | Open the web app in the browser (`http://homecloud.localhost:<port>`, or the public origin) with a one-time sign-in code, which you confirm on the page; `--print` prints the link instead (another device, or a NAS) |
| `homecloud pair` | Print a one-time code that pairs the desktop app on another computer with this agent (needs `web.public_origin`); each pairing sends an alert |
| `homecloud status` | Asset counts by state |
| `homecloud quarantine list` | Files that failed a check, with the reason |
| `homecloud quarantine release --library L --asset A --reason R` | Lift a quarantine (audited); the asset's files are checked again |
| `homecloud quarantine repair --library L --asset A` | Download the failing files again: the agent's next sync moves each one to `Damaged/<time>/` and has kei download it; the asset leaves quarantine once every file is back, and is checked again. If kei will not download a file again, it is put back and the asset stays quarantined |
| `homecloud verify` | Ingest kei's manifest and run all outstanding verification, without iCloud |
| `homecloud notify-test` | Send a test push notification |
| `homecloud install` / `uninstall` | Register / remove the logon task (Windows) or systemd user unit (Linux); either starts an agent that ended again |
| `homecloud icloud login` | Sign in to iCloud in a terminal (password, then a code from a trusted device or `sms N`); the password is used once and never stored |
| `homecloud icloud status` | Check that the saved iCloud session still works |
| `homecloud drive ls [--folder ID]` | List an iCloud Drive folder (read only) |
| `homecloud iphone push --from DIR --to DIR [--log]` | Send each device's finished backup in `DIR` (repeatable) to another device's `iphone_backup.incoming`: only files that differ from its newest copy, with the backup's manifest; a backup in progress or changing meanwhile waits for the next push. `--log` writes what it does to `iphone-push.log` in homecloud's log folder instead of the terminal |
| `homecloud iphone install-push --from … --to … --every 1h` / `uninstall-push` | Push on a schedule while you are logged on: a Task Scheduler task that pushes with `--log` and opens no window, or a systemd user timer whose output goes to the journal |
| `homecloud iphone push-key` / `push-key --set` | Show this computer's key for pushed backups, creating it (run where the archive is); `--set` saves that key on the computer that pushes (pasted, or on standard input) |
| `homecloud viewer key` / `key --set` | Say whether the agent has the viewer's Immich API key; `--set` saves it (pasted, or on standard input) |
| `homecloud offsite init` | Create the off-site copy's password in the per-user state folder (unless one is there; it is never printed) and its repository (unless it exists) |
| `homecloud google-photos unpack --from DIR` | Unpack a Google Takeout export of Google Photos (all its .zip files in `DIR`) into `iphone_photos.inbox`, whole or not at all; the agent's next sync archives what is new |
| `homecloud smartctl serve` | Linux: answer the agent's drive health requests on `smartctl.socket`, the container's smartctl sidecar (`deploy/compose.yaml`) |

`verify`, `quarantine release` and `quarantine repair` write the ledger, which the running agent
owns: while it runs they refuse, and the same actions are in the app (Sync now, Quarantine →
Release or Repair).

## When something is wrong

When the agent cannot start (the archive drive is missing or another one is in its place, kei or
FFmpeg is not at its pinned version, someone else can reach the archive's records) it sends the alert "homecloud: not running" with the names of the checks that failed, at most every
`notify.repeat_every`, and is started again within minutes. `homecloud doctor` shows the details. A
configuration it cannot read, or a computer that is off, sends nothing. A drive that is full or
failing, a viewer or Files folder that is down, and a wrong restic or rclone never stop the agent: the
job each belongs to reports it, and the rest goes on.

When kei's Apple session expires the agent alerts every `notify.repeat_every`; re-authenticate with
`kei login --config <kei config>` and approve the code on a trusted device.

When kei keeps its place in iCloud for `kei.checkpoint_alert_cycles` syncs in a row, every sync lists
the whole library again (Activity shows "place in iCloud kept"; the banner gives kei's reason). Nothing
is missed. If it does not clear: stop the agent, run `kei reset sync-token --yes --config <kei config>`
(it keeps kei's download history, so nothing is downloaded again), and start the agent; the next sync
lists the library once and saves a new place.

## Free up iCloud space

Use the app's Safe to delete page (also written to
`<storage.root>/safe-to-delete.csv` after every sync, scrub and off-site run). It lists, by the month they were taken and
with the space each month frees, the photos and videos whose every archived file was verified and
then re-hashed by a later scrub, that have been in iCloud Photos longer than
`safe_to_delete.min_age`, and that are neither quarantined nor being repaired. With `[offsite]`
set, it lists only items that the last good off-site run holds. It lists nothing, and says why,
while a drive under the archive is not OK or was not checked for `safe_to_delete.health_max_age`,
and while the off-site copy is incomplete, damaged or older than `offsite.stale_after`. Without
`[offsite]` it warns that the archive becomes the only copy (`offsite_copy` is `no` in the CSV).
The next scrub reads new files back, so items join the list within `schedule.scrub_interval`
of being archived, once they are old enough. homecloud deletes nothing: delete them in Apple's
Photos app, which keeps them in Recently Deleted for 30 days, but only while iCloud storage is
within its limit; over it [they are gone at once](https://support.apple.com/en-us/108922). An item you already deleted in iCloud stays listed: the kei
homecloud uses does not report deletions yet (newer ones do: homecloud #16, #30).

## Restore the ledger

To bring it back from a snapshot, stop the agent, delete `homecloud.db-wal` and
`homecloud.db-shm` next to `<storage.root>\homecloud.db` if they exist, copy the newest
`homecloud-*.db` from `backup.dir` over `homecloud.db`, and start the agent again.

## Logs

Windows: `%LOCALAPPDATA%\homecloud\logs\homecloud-agent.log` and `kei.log` (off the
archive drive, so a missing drive is logged too), rotated at `logs.max_size_mb` into
`homecloud-agent-<UTC time>.log` backups (newest `logs.max_backups` kept). Beside them,
`agent-startup.log` holds failures from before the log is open and
`homecloud-agent-crash-<UTC time>.log` a crash, which the next start reports, and `iphone-push.log`
what the scheduled iPhone push did (on a computer that pushes). Linux: the journal
(`journalctl --user -u homecloud-agent`; add `-p warning` for problems only). Agent lines are
JSON: each run logs `run started` and `run finished` (`ok`, `duration_ms`, `err`), and the
lines between carry its `run` id; `kei sync finished` sums up kei's sync (downloads, failed
assets), while kei itself logs only warnings and errors. The desktop app logs to
`%LOCALAPPDATA%\io.github.vasilistotskas.homecloud\logs`
(`~/.local/share/io.github.vasilistotskas.homecloud/logs` on Linux). Details: [design](design.md) §8l.

## Files

The Files page lets a phone or another computer signed in to homecloud browse the folders you
name, upload into them, download, create folders, rename, move and delete, like a small Google
Drive on your own drive. Name each folder in `config.toml`:

```toml
[files]
trash_retention = "720h"
upload_expiry = "168h"

[[files.locations]]
name = "Uploads"
path = 'E:\Uploads'
```

Only these folders are reachable, never the archive: a location must be apart from
`storage.root`, so name `E:\Uploads` and `E:\Videos` rather than `E:\`. A folder added to the
drive later shows only once it is named here. Uploads resume after a dropped connection, and
nothing is ever replaced: a file with a taken name is saved as `name (2).ext`. On an iPhone, save
photos and videos to the Files app and upload them with **Choose Files**: from **Photo Library**, Safari
sends converted copies without the video of a Live Photo ([design](design.md) §8m). Deleting moves to
the location's trash (`.homecloud/trash` inside it), which the app restores from until
`trash_retention` ends. With `[offsite]` set, every folder is part of the [off-site copy](offsite-copy.md); the page
says as of when, or that the files are on this drive only. On the NAS, mount each folder into the container and name the path the
container sees.

## Photos straight from the iPhone

Photos can reach the archive without iCloud: an app on the iPhone sends them to a folder on this
computer, and every sync homecloud copies what is new from that folder (`iphone_photos.inbox`) into
`<storage.root>/iPhone photos`, verifies it like every other photo and shows it in the Library. The
off-site copy holds it from its next run.

- homecloud only reads the inbox. A photo deleted on the phone, and so from the inbox, stays in the archive.
- A photo that also came through iCloud is not copied, and one that comes through iCloud later is shown once.
- Edits and the videos of Live Photos are kept with their photo.
- A file homecloud does not know or cannot copy raises an alert and is tried again at every sync.
- Nothing new for `iphone_photos.quiet_after` raises an alert too: the phone may have stopped sending.
- These photos are not on the Safe to delete page, which is about iCloud.

homecloud knows the file names of [Synctrain](https://github.com/pixelspark/sushitrain), a free
[Syncthing](https://syncthing.net) app. To set it up:

1. Run Syncthing on this computer, started at logon, with a **receive only** folder inside the inbox. Let it listen on
   `127.0.0.1:22000` only, with discovery, relays and NAT traversal off, and publish that port to your own devices with
   `tailscale serve --bg --tcp=22000 tcp://127.0.0.1:22000`.
2. In Synctrain add this computer (`tcp://<name>.<tailnet>.ts.net:22000`) and share a folder with it.
3. In Synctrain's Photo back-up settings choose Camera roll and that folder, and turn on Photos, Live photos, Videos, "Save photo
   adjustment data" and "Copy photos periodically in the background". Leave "Remove saved photos from source" and
   "Do not save photos older than six months" off.
4. In its Background synchronization settings turn on "While charging (long)": iOS then lets it copy while the phone
   charges, when iOS sees fit. Do not swipe the app away, or iOS stops giving it time.

The app makes its copies on the phone first, so what it sends takes the space twice there, and of two photos with
the same name on the same day it sends one.

## Photos from Google Photos

What Google Photos holds comes in as an export. Google gives other apps only the photos they
uploaded themselves, so there is no way to sync with it.

1. On [takeout.google.com](https://takeout.google.com) choose only Google Photos, and there the years
   you need rather than albums, as .zip files. "Add to Drive" or a download both work.
2. Put all of the export's .zip files in one folder, with no other export's.
3. Run `homecloud google-photos unpack --from <folder>`. It writes the photos and videos to a new folder in
   `iphone_photos.inbox`, which needs as much free space as the export.
4. The next sync takes them in like the ones an iPhone sends (see above), so what came through iCloud is not
   copied again.
5. Once they are verified and in the off-site copy, the .zip files and the unpacked folder can go.

A file the command cannot place (no record of when it was taken, a kind it does not know, a file the
export describes but does not hold, as when one of the .zip files is missing) is named, and then
nothing is unpacked. Dates come from Google's records; its albums, descriptions and places edited in Google
Photos are not kept. In "Storage saver" quality Google holds compressed copies, not the originals.

Of a photo edited on the iPhone, Google Photos holds only the edited version. The unedited one is on the
phone, and comes only from there: let the phone's app deliver those photos too, before they are deleted.
