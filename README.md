# homecloud

homecloud keeps a safe copy of your iPhone photos, iCloud Drive and iPhone backups on a drive you own.
It downloads them, checks every file, checks them again on a schedule, and tells you on your phone when
something is wrong. The archive is ordinary files in dated folders, usable without homecloud.

It runs on Windows and Linux, on one computer or on a NAS, for one person. It is in daily use by its
author and not a finished product: there is no installer for the service and no support.

## What it does

- **Photos and videos** from iCloud Photos, with their edits, Live Photo videos and Hidden album; and without
  iCloud, from an app on the iPhone or an export of Google Photos.
- **iCloud Drive**, keeping every replaced version.
- **iPhone backups** made by Apple's Devices app or iTunes: whether they are recent, encrypted and whole, with
  verified copies of them.
- **Checks:** every file by SHA-256 and every video by its structure and by FFmpeg, on arrival and again on a
  schedule. A file that fails is set apart, never deleted, and can be downloaded again.
- **An encrypted off-site copy** (optional, with [restic](https://restic.net), for example on Google Drive) that
  reads itself back and restores a sample on every run.
- **A web app and a desktop app** to browse, upload and download files, and see how everything is doing.
- **Alerts** on your phone through [ntfy](https://ntfy.sh).
- **A list of what is safe to delete from iCloud.** homecloud itself deletes nothing there.

## How it works

```mermaid
flowchart LR
    icloud[("iCloud Photos<br/>and Drive")] --> agent
    phone["iPhone<br/>(an app, or its backups)"] --> agent
    google["Google Photos<br/>export"] --> agent
    agent["homecloud-agent<br/>downloads, checks, records"] --> archive[("The archive<br/>on your drive")]
    agent --> offsite[("Off-site copy<br/>encrypted, optional")]
    apps["Web and desktop app"] --> agent
    agent -. "alerts" .-> ntfy["Your phone"]
```

One service, `homecloud-agent`, does the work and records every step in a ledger (SQLite). It serves the
app on `127.0.0.1` only; other devices reach it through [Tailscale](https://tailscale.com). The command
`homecloud` sets it up and checks it.

## Get started

1. [Install](docs/install.md) it on a computer, or run the [container on a NAS](docs/nas.md).
2. Write the [configuration](docs/configuration.md).
3. Run `homecloud doctor`, then `homecloud open`.

## Documentation

| Guide | What is in it |
|---|---|
| [Install](docs/install.md) | Requirements, building it, the desktop app |
| [On a NAS](docs/nas.md) | The container, access from your devices, the photo viewer (Immich), iPhone backups from a PC |
| [Configuration](docs/configuration.md) | Every setting of `config.toml` |
| [Using homecloud](docs/usage.md) | Commands, problems, freeing up iCloud, the Files page, photos without iCloud |
| [Off-site copy](docs/offsite-copy.md) | Setting it up with Google Drive, and restoring from it |
| [Architecture](docs/architecture.md) | How the parts fit together, why this stack, where the code is |
| [Development](docs/development.md) | Checks, the API contract, running it while you change it |
| [Design](docs/design.md) | Decisions with their reasons, sources and measurements |

The order of work is in issue [#40](https://github.com/vasilistotskas/homecloud/issues/40). Code adapted from
other projects is named in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
