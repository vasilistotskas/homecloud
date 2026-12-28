# Architecture

How the parts fit together and why they are what they are. The decisions, sources and findings behind them are in [design.md](design.md).

## How it works

`homecloud-agent` runs at logon and owns everything. Every `schedule.sync_interval` it runs one
cycle; after a cycle it runs whichever maintenance job is due. Every step is recorded in a SQLite
ledger (`homecloud.db`) with an append-only audit log, and every problem sends an
[ntfy](https://ntfy.sh) alert.

```mermaid
flowchart TB
    subgraph apple["Apple"]
        icloud[("iCloud Photos")]
        drivesvc[("iCloud sign-in<br/>+ iCloud Drive")]
        devices["Apple Devices app<br/>(encrypted local backups)"]
    end
    subgraph apps["Your apps"]
        browser["Browser"]
        desktop["Desktop app (Tauri 2)"]
    end
    cli["homecloud CLI"]

    subgraph agent["homecloud-agent · per-user at logon, or a container on a NAS"]
        api["Local API · 127.0.0.1<br/>Connect-RPC, signed /media,<br/>embedded web app"]
        cycle["Cycle<br/>preflight → repairs → download → ingest<br/>→ verify → drive health → export → previews<br/>→ viewer (optional)"]
        maint["Maintenance, each on its own interval<br/>iCloud Drive sync · integrity scrub<br/>· ledger backup · iPhone backup check (optional)<br/>· off-site copy (optional)"]
    end

    kei["kei (pinned downloader)"]
    ffmpeg["ffprobe / ffmpeg (pinned)"]
    smart["Drive health: NVMe log (Windows) ·<br/>udisks, pinned smartctl or the<br/>container's smartctl sidecar (Linux)"]
    restic["restic → rclone (pinned)"]
    cloud[("Off-site repository<br/>(e.g. Google Drive, encrypted)")]

    subgraph archive["Archive storage · storage.root<br/>(one drive, or a RAID of several)"]
        photos[("Photos/ + *.xmp")]
        drivedir[("Drive/ + .versions/<br/>+ manifest.csv")]
        ledger[("homecloud.db<br/>ledger + audit log")]
        exports[("manifest.csv · README.txt<br/>safe-to-delete.csv")]
        thumbs[(".cache/thumbnails")]
        iphonecopies[("iPhone backups/<br/>verified copies")]
        damaged[("Damaged/<br/>files a repair replaced")]
    end

    subgraph outside["Outside the archive"]
        iphone[("iphone_backup.dirs<br/>MobileSync\Backup")]
        incoming[("iphone_backup.incoming<br/>(a NAS shared folder)")]
        backups[("backup.dir · ledger snapshots<br/>(another drive)")]
        logs[("Logs · state dir (Windows),<br/>journald or docker logs (Linux)")]
    end
    phone["Phone (ntfy app)"]

    browser -- "session cookie" --> api
    desktop -- "bearer token" --> api
    icloud --> kei
    cycle -- "runs" --> kei
    cycle -- "runs" --> ffmpeg
    cycle -- "every drive + md array<br/>under the archive" --> smart
    kei --> photos
    cycle -- "repair: move the damaged file aside" --> damaged
    cycle --> ledger
    cycle --> exports
    ffmpeg --> thumbs
    api --> ledger
    api --> thumbs
    maint -- "re-hash" --> photos
    drivesvc -- "list · download" --> maint
    maint -- "verified copies" --> drivedir
    maint -- "checked snapshot" --> backups
    maint -- "snapshot · read back a part ·<br/>restore a sample, compare SHA-256" --> restic
    restic --> cloud
    devices --> iphone
    maint -- "read only" --> iphone
    maint -- "verified, deduplicated copies" --> iphonecopies
    push["homecloud iphone push<br/>(the computer that backs up)"] -- "signed: changed files + manifest" --> incoming
    incoming -- "signature, files and plists checked, taken in" --> maint
    cli -- "one ledger writer at a time" --> ledger
    cli -- "icloud login · drive ls<br/>(read only)" --> drivesvc
    cli --> session[("icloud-session.json<br/>state dir, owner only")]
    agent -. "alerts" .-> phone
    agent -- "JSON lines, one run each" --> logs
```

A cycle never touches a drive it cannot confirm, and quarantine is the only reaction to a file
that fails a check. You then release it (the check was wrong) or repair it (download it again):

```mermaid
flowchart TD
    start(["Every sync_interval, or Sync now"]) --> vol{"The configured archive<br/>is at storage.root?"}
    vol -- no --> stop["Stop the cycle, alert<br/>(nothing downloaded, checked or deleted)"]
    vol -- yes --> repairs["Repairs you asked for: move each damaged file<br/>to Damaged/, then kei reconcile marks it missing<br/>(put back if kei would not download it again)"]
    repairs --> space{"Free space ≥<br/>min_free_percent?"}
    space -- no --> skip["Skip the download, alert<br/>(repeated every notify.repeat_every)"]
    space -- yes --> kei["kei sync"]
    skip --> ingest
    kei --> held{"kei kept its place in iCloud<br/>kei.checkpoint_alert_cycles syncs in a row?"}
    held -- yes --> heldalert["Alert (repeated every notify.repeat_every):<br/>every sync lists the whole library again"]
    held -- no --> ingest
    heldalert --> ingest["Ingest kei's manifest into the ledger<br/>(changed or moved files lose their checks;<br/>a repaired asset leaves quarantine)"]
    ingest --> quiet{"kei listed every change, and nothing was<br/>added to iCloud Photos for icloud.quiet_after?"}
    quiet -- yes --> quietalert["Alert (repeated every notify.repeat_every):<br/>the phone may have stopped uploading"]
    quiet -- no --> intake
    quietalert --> intake["Copy what the iPhone sent by itself (iphone_photos.inbox)<br/>and iCloud did not bring into iPhone photos/"]
    intake --> verify["Verify every unverified file:<br/>size + SHA-256, MP4/MOV box walk, ffprobe"]
    verify --> bad{"Mismatch or<br/>missing file?"}
    bad -- yes --> q["Quarantine the asset, urgent alert<br/>(never deleted from iCloud)"]
    bad -- no --> ok["Verified"]
    q --> after
    ok --> after["Health of every drive and RAID array under the archive<br/>(SMART, md) · manifest.csv · thumbnails"]
    after --> std["safe-to-delete.csv: items whose every file was verified,<br/>then re-hashed by a scrub, in iCloud longer than<br/>safe_to_delete.min_age, not quarantined or under repair, and in the off-site copy<br/>(lists nothing unless every drive is OK<br/>and the off-site copy is current)"]
    std --> due{"Maintenance due?"}
    due -- "scrub (schedule.scrub_interval)" --> scrub["Re-hash the photos no scrub has read back yet, and the photo<br/>and Drive files confirmed longest ago<br/>(schedule.scrub_fraction of each per run)"]
    due -- "iCloud Drive (drive.sync_interval)" --> dsync["List iCloud Drive; download new/changed files,<br/>check size + Apple's signature (ZIP check for packages),<br/>keep replaced copies in .versions, record deletions"]
    due -- "backup (backup.interval)" --> snap["Checked ledger snapshot to backup.dir"]
    due -- "iPhone backups, when set (iphone_backup.check_interval)" --> phone["Judge every device backup: encrypted, finished,<br/>newer than max_age, not shrunk; read every file<br/>once per read_interval; copy healthy ones (and take in<br/>pushed ones) as verified copies, keep iphone_backup.keep"]
    due -- "off-site copy (offsite.interval)" --> off["restic snapshot of the archive and backup.dir<br/>(at most offsite.max_duration; the next run continues),<br/>read back the next of offsite.read_parts parts,<br/>restore a sample and compare it with the ledger;<br/>then a snapshot of each folder of the Files page"]
    due -- no --> wait(["Wait for the next cycle"])
    scrub --> wait
    snap --> wait
    phone --> wait
    dsync --> wait
    off --> wait
```

The agent serves a local API ([Connect](https://connectrpc.com), contract in
`proto/homecloud/agent/v3`) on `web.listen` (always `127.0.0.1`). Same-user clients read the
bearer token from the owner-only discovery file `agent.json` in the per-user state directory
(`%LOCALAPPDATA%\homecloud` on Windows, `$XDG_STATE_HOME/homecloud` on Linux); the token changes
every time the agent starts. Browsers sign in with a one-time code from `homecloud open`, at
`http://homecloud.localhost:<port>` on this computer, so the session cookie stays the app's own.

## The parts

| Part | What it is | Where it runs |
|---|---|---|
| `homecloud-agent` | The service. It alone runs kei, verifies files, schedules every job, writes the ledger, sends alerts, and serves the API and the web app. | At logon for the owner (Windows Task Scheduler, systemd `--user`), or a container on a NAS |
| `homecloud` | The command-line tool: setup (`archive init`, `install`), sign-in (`icloud login`), checks (`doctor`, `status`), and `iphone push`. It shares the agent's packages and takes the same lock before writing the ledger. | The same computer, or `docker compose exec` on the NAS |
| Web app (`ui/`) | The whole interface: Overview, Library, Files, Activity, Quarantine, Safe to delete, Settings. Built once and embedded in the agent's binary. | Any browser, served by the agent |
| Desktop app (`desktop/`) | A native window around the same web app. It talks to this PC's agent or to a paired homecloud on a NAS and keeps its credentials in the OS credential store. | Windows, Linux |
| kei, FFmpeg, smartctl | Pinned external tools: kei downloads iCloud Photos, `ffprobe` checks videos and `ffmpeg` renders thumbnails, `smartctl` reads drive health in the container. | Next to the agent |
| The archive | Plain files you can use without homecloud (`Photos/`, `iPhone photos/`, `Drive/`, `iPhone backups/`, and `Damaged/` for the files repairs replaced) plus `homecloud.db`, the ledger of what was downloaded, when and how it was verified, `manifest.csv`, and `safe-to-delete.csv`. | One folder: `storage.root` |

```mermaid
flowchart LR
    subgraph pc["Mode 1 · one computer"]
        direction TB
        pcagent["homecloud-agent<br/>(logon task)"]
        pcdesk["Desktop app"]
        pcdevices["Apple Devices app"]
        pcdisk[("A local drive · the archive")]
        pcdesk -- "127.0.0.1 + token" --> pcagent
        pcagent --> pcdisk
        pcdevices -- "iPhone backups" --> pcagent
    end
    subgraph nas["Mode 2 · a NAS or Linux server"]
        direction TB
        ts["Tailscale container<br/>(Serve: HTTPS)"]
        nasagent["homecloud-agent container<br/>(127.0.0.1 only; no capabilities,<br/>no devices, read-only system)"]
        smartsc["smartctl sidecar container<br/>(no network; the drives only)"]
        pool[("Storage pool · the archive")]
        ts -- "shared network namespace" --> nasagent
        nasagent -- "drive health · Unix socket" --> smartsc
        smartsc -- "SMART, read only" --> pool
        nasagent --> pool
    end
    subgraph pc2["The PC, with a NAS"]
        direction TB
        desk2["Desktop app<br/>(paired device token)"]
        push["homecloud iphone push<br/>(hourly task)"]
    end
    phone["Phone<br/>(ntfy, browser)"]
    desk2 -- "https://…ts.net" --> ts
    push -- "SMB share: changed files + manifest" --> nasagent
    phone -- "tailnet" --> ts
    nasagent -. "alerts" .-> phone
    pcagent -. "alerts" .-> phone
```

Both modes run the same agent; only where it runs and how you reach it change. On a NAS the
agent still listens on loopback only: the Tailscale container shares its network and publishes
it to your own devices at `https://<name>.<tailnet>.ts.net` with a real certificate, and nowhere
else.

## Why this stack

| Layer | Choice | Why | Instead of |
|---|---|---|---|
| Agent and CLI | **Go** | One self-contained binary per platform, built without C (`CGO_ENABLED=0`), so Windows and Linux on amd64 and arm64 all come from one machine and the NAS image needs no runtime. The standard library covers most of what the agent needs (HTTP server, SHA-256, XML, files confined with `os.Root`, the web app embedded with `go:embed`); the few formats it lacks, binary plists and DNG previews, are small parsers of our own. Goroutines run verification and Drive downloads in parallel within set limits. | A runtime to install on every host (Node, Python, .NET) |
| Ledger | **SQLite** through `modernc.org/sqlite` (pure Go): WAL, `synchronous=FULL`, STRICT tables, an append-only event log enforced by triggers | One transactional file next to the archive, with no server to run. Scheduled snapshots, checked with `integrity_check` before they count, go to another drive. On a NAS the ledger stays on the NAS's own disk: SQLite's WAL does not work over a network share. | A database server for a single writer; plain JSON files without transactions |
| Photos download | **kei** (pinned, driven through its CLI and JSON manifest) | Maintained, checksum-verified downloads, and a manifest homecloud can verify against; deleting from iCloud is outside its scope. | icloudpd: its move mode deletes assets whose download failed (#1312), it truncates videos over 1 GB (#1311), and it is looking for a maintainer |
| iCloud Drive | **homecloud's own client** (`internal/icloud`, `internal/drive`) | No maintained tool archives Drive without deleting: rclone's backend deletes valid Pages/Numbers/Keynote downloads (#8404) and exposes no hashes. Apple's download signature lets every file be checked end to end. | rclone, pyicloud |
| API | **Connect** with a Protobuf contract (Buf) | One typed contract generates both the Go server and the TypeScript client. It runs over plain HTTP on loopback, server streaming included (the live Overview), and a browser calls it directly, without a gRPC-Web proxy. CI rejects an incompatible change to an API version (`buf breaking`); a breaking change gets a new version (`v3` now). | REST with hand-written types; gRPC, which needs a proxy for browsers |
| Interface | **React 19 + Fluent UI v9**, TypeScript, Vite | Fluent is Microsoft's design system, so the app looks native on Windows 11. One app serves the browser, the desktop window and the NAS. | Separate native interfaces per platform |
| Desktop | **Tauri 2** (a Rust shell) | Uses the system's web view (WebView2, WebKitGTK), so the installer is about 2.5 MB. The page can call only seven small commands (where its agent is and how to sign in to it, pairing with a NAS, starting the agent, showing a file in its folder), and its content security policy lets it reach only the local agent and `*.ts.net`. It runs on Windows and Linux. | Electron (ships its own Chromium); Wails v3 (beta); WinUI 3 (Windows only); MAUI (no Linux); Flutter and Avalonia (another UI stack) |
| Remote access | **Tailscale Serve** | Your devices only, with real HTTPS, and nothing opened on the LAN or the internet; the agent never leaves loopback. | Listening on the LAN (cleartext, or a private CA on every device); Cloudflare Tunnel (puts the app on the internet) |
| Alerts | **ntfy** | Push notifications to the phone with no account; a long random topic is the secret, and alerts never name files or devices. | Email, an account-based push service |
| Container | Debian 13 image for amd64 and arm64, pinned by digest | Every input is pinned: kei by its release checksums, FFmpeg by its signed release tarball, smartmontools by its Debian package. It runs as your NAS user; only `smartctl` gets the rights to query drives. | A general-purpose image with tools fetched at run time |

## Principles the code follows

- **Fail closed.** A missing drive, a hash mismatch or a health problem stops the step and alerts.
  Nothing is ever taken as fine by default.
- **Verify everything, keep everything.** Every downloaded file is checked against what iCloud
  says it is (SHA-256, video structure, `ffprobe`) and re-checked on a schedule. A file that
  fails is quarantined and kept; repairing it downloads it again and moves the damaged file to
  `Damaged/`. Nothing is deleted, from iCloud or from the archive, except
  homecloud's own derived data: the thumbnail cache, rotated logs, old ledger snapshots, and
  iPhone backup copies beyond `keep`.
- **One writer.** Only one process writes the ledger at a time (the agent, or the CLI while the
  agent is stopped).
- **No lock-in.** The archive is ordinary files in dated folders, with XMP sidecars,
  `manifest.csv` and `README.txt`. iPhone backup copies can be restored by copying them back.
- **The operating system stays in one place.** OS-specific code lives in `internal/platform`
  (`*_windows.go`, `*_linux.go`), but for the agent's log destination, the smartctl sidecar (Linux
  only) and which drive health source a system has; everything else is shared.
- **Pinned, verified dependencies.** Tools and libraries are pinned and their versions checked
  (`homecloud doctor`). Third-party libraries are used only where no official one exists and
  writing our own would be worse ([docs/design.md §9](design.md#9-dependencies)).

## Repository layout

| Path | What is there |
|---|---|
| `cmd/homecloud`, `cmd/homecloud-agent` | The CLI and the agent (built windowless on Windows) |
| `internal/app` | The agent: the cycle, maintenance jobs, live status |
| `internal/config` | `config.toml`: its settings and their checks |
| `internal/ledger` | The SQLite ledger and its migrations |
| `internal/archive`, `internal/doctor` | Recognising the archive by its marker, and its files by paths that move with it; the environment checks |
| `internal/kei`, `internal/verify` | Running kei; the verification tiers |
| `internal/policy`, `internal/export` | What is safe to delete from iCloud; `manifest.csv` and the other exports |
| `internal/restic` | Running restic for the off-site copy |
| `internal/icloud`, `internal/drive` | homecloud's own iCloud sign-in and the iCloud Drive archive |
| `internal/inbox`, `internal/takeout` | Photos without iCloud: which files belong to one photo; unpacking a Google Photos export |
| `internal/iphonebackup`, `internal/iphonecopy` | Judging iPhone backups; their verified copies and pushes |
| `internal/health`, `internal/smartctl` | Drive and RAID health |
| `internal/alert`, `internal/notify` | When the owner is told of a problem; sending it through ntfy |
| `internal/thumbs`, `internal/media` | Thumbnails and previews; the signed links that serve them |
| `internal/viewer` | The optional viewer: stacking each edit over its original in Immich |
| `internal/files` | The Files page: the folders you name, resumable uploads (tus), downloads, the trash |
| `internal/api`, `internal/web`, `internal/auth` | The Connect API, the HTTP server (Host, Origin, CORS checks), tokens and sign-in codes |
| `internal/platform` | What is specific to Windows or Linux |
| `internal/tool`, `internal/parallel`, `internal/logging`, `internal/logfile` | Pinned external programs, bounded parallel work, logging and log rotation |
| `proto/`, `gen/`, `ui/src/gen/` | The API contract and the code generated from it |
| `ui/`, `desktop/` | The web app and the Tauri desktop shell |
| `Dockerfile`, `deploy/` | The container image and the NAS compose setup |
| `docs/` | The guides, and in `design.md` the decisions, sources and findings behind all of the above |
