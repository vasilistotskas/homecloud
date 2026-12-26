# On a NAS or any Linux host

## The container

`Dockerfile` builds one image for `linux/amd64` and `linux/arm64` with the agent, the CLI, kei,
FFmpeg, restic and rclone, every input pinned (base images by digest, kei, restic and rclone by their release checksums, FFmpeg 9.1
from its signed release tarball, with libwebp, libjxl and zlib only). The agent is the entrypoint.

```sh
docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=$(git rev-parse --short HEAD) -t homecloud .
docker run --rm -v /srv/archive:/archive --entrypoint homecloud homecloud archive init --root /archive   # once; prints storage.archive_id
```

| Mount | Holds | Config |
|---|---|---|
| `/archive` | the archive | `storage.root = '/archive'`, `kei.config = '/archive/kei/config.toml'` |
| `/config` (read-only) | `config.toml` | found through `HOMECLOUD_CONFIG` |
| `/state` | the agent's and kei's state, including both iCloud sessions: keep it private | `XDG_STATE_HOME`, `KEI_DATA_DIR` |
| `/backups` | ledger snapshots, **on another drive than `/archive`** (doctor checks) | `backup.dir = '/backups'` |
| `/iphone` | backups pushed from the computer Apple's Devices app backs up to (`homecloud iphone push`) | `iphone_backup.incoming = '/iphone'`, `dirs = []`, `keep` ≥ 1 |
| any you add, e.g. `/files/Uploads` | a NAS folder for the Files page | a `[[files.locations]]` entry with that `path` |

Tools: `kei.binary = '/opt/kei/kei'`, `ffmpeg.ffmpeg = '/opt/ffmpeg/bin/ffmpeg'`,
`ffmpeg.ffprobe = '/opt/ffmpeg/bin/ffprobe'`. Run it as the user that owns the folders
(`--user UID:GID`; the image never runs as root by default): the agent makes `/archive` that
user's alone (mode 0700) when it starts, and `/backups` and kei's folder when it writes to
them, so browse the archive as that user. The agent needs no capability, no device and no
writable system: run it with `--cap-drop ALL --security-opt no-new-privileges:true --read-only
--tmpfs /tmp`, as `deploy/compose.yaml` does. Logs go to the container's output (`docker logs`).

## Drive health in the container

Set `drive_health.source = "smartctl"` and
`[smartctl] binary = '/usr/sbin/smartctl'`, `version = "7.5"`,
`socket = '/run/homecloud-smartctl/smartctl.sock'`. The agent follows the archive's file system
down through LVM and md RAID to every drive under it, plus each md array's state, and asks the
**smartctl sidecar** for each drive's health: a second container from the same image running
`homecloud smartctl serve`, the only one with the drives and the capabilities that query them
(smartmontools 7.5 from Debian's backports). It has no network and answers on a Unix socket in a
volume both containers share; the agent, which parses media downloaded from iCloud, keeps
neither. Pass every drive under the archive to the sidecar read-only by its stable name
(`/dev/disk/by-id/ata-…:/dev/disk/by-id/ata-…:r`) and allow it `SYS_RAWIO`, `SYS_ADMIN` and
`DAC_OVERRIDE`, which only the image's `smartctl` carries (Docker gives a non-root user none).
`deploy/compose.yaml` sets both containers up. `homecloud doctor` lists the drives and arrays it
found and names a drive it could not read.

## With the app on your other devices

`deploy/compose.yaml` runs the image next to
a [Tailscale](https://tailscale.com) container that shares its network: the agent still listens
only on `127.0.0.1`, and Tailscale Serve (`deploy/serve.json`) publishes it to your tailnet,
and nowhere else, at `https://<TS_HOSTNAME>.<tailnet>.ts.net` with a real certificate. Enable
MagicDNS and HTTPS certificates for the tailnet, copy `deploy/homecloud.env.example` to
`deploy/.env` and fill it in (including the archive's drives, `HOMECLOUD_DRIVE_1`/`_2`), set
`web.public_origin` to that address and `smartctl.socket` as above, then
`docker compose up -d` and sign in with the link `docker compose exec homecloud homecloud open
--print` prints.

## Tailnet policy, before the first start

The node joins as `tag:homecloud`
(`TS_EXTRA_ARGS` in the compose file), and your devices may reach port 443 of it and nothing
else. In userspace networking Tailscale hands a connection to any port of the node to
`127.0.0.1` at that port, so without this your devices could also reach the agent's
plain-HTTP port (where requests still need a sign-in). In the admin console's policy file, let
the tailnet's admins own the tag, grant that one port, and add tests, which Tailscale runs on
every change to the policy and refuses the change when one fails (`<you>` is your Tailscale
login, `8790` the port of `web.listen`):

```json
"tagOwners": {
  "tag:homecloud": ["autogroup:admin"]
},
"grants": [
  { "src": ["autogroup:member"], "dst": ["tag:homecloud"], "ip": ["tcp:443"] }
],
"tests": [
  { "src": "<you>", "proto": "tcp", "accept": ["tag:homecloud:443"], "deny": ["tag:homecloud:8790"] }
]
```

No other rule may reach `tag:homecloud`. The default policy's allow-all rule (a grant from `*`
to `*`, or in older tailnets an ACL to `*:*`) does: make its destination `autogroup:member` (in
ACL syntax `autogroup:member:*`), the devices of your tailnet's users, which a tagged node never
is. Devices you tagged before then need rules of their own. The NAS's SMB share
belongs to the NAS itself, not to this node, so the iPhone push is not affected.

## The viewer

Optional: [Immich](https://immich.app) over the archive's `Photos/`, to browse
the library from the iPhone's Immich app or a browser, like iCloud Photos but without a copy on
the phone. homecloud stays the archive. Immich reads `Photos/` and nothing else, it cannot write
there (`:ro`), and `Photos/Hidden` is covered by an empty file system, so Immich never sees it.
Use it to browse only: don't upload, edit or trash in it. Immich keeps its own previews and
database under `HOMECLOUD_DATA/immich` (on a local drive, not a network share), needs about 4 GB
of RAM, and downloads its search models (1.7 GB) on first use. Then:
1. Set `IMMICH_DB_PASSWORD` in `.env`, using letters and digits only.
2. Grant your devices `tcp:8443` of `tag:homecloud` as well, and add `tag:homecloud:8443` to the
   test's `accept`.
3. Start it with `docker compose -f compose.yaml -f compose.viewer.yaml up -d`.
4. Open `https://<TS_HOSTNAME>.<tailnet>.ts.net:8443` and create the admin account.
5. In Administration, External libraries, add a library with the import path
   `/mnt/archive/Photos`.
6. Connect the agent to Immich, so new photos show within minutes and edits sit over their
   originals. Immich scans the folder only nightly and shows an edit and its original as two
   items, and only homecloud knows which edit belongs to which original. After each sync that
   brought new or changed files, the agent asks Immich to scan, then stacks each edit over its
   original.
   - In Immich, under Account settings, API keys, create a key as the administrator who owns the
     library, with `asset.read`, `stack.read`, `stack.create`, `library.read` and
     `library.update`. Immich allows library scans to administrators only.
   - Run `docker compose exec homecloud homecloud viewer key --set` and paste the key.
   - Add `[viewer]` to `config.toml` with `url = "http://immich-server:2283"` and
     `photos_path = "/mnt/archive/Photos"`.
   - `homecloud doctor` then checks the key and that a library imports that path.

Point the Immich iPhone app at the same address, and leave its backup off. The version check is off
in `deploy/immich.json`, so the web UI cannot turn it on; every other setting can be changed there.

## iPhone backups on a NAS

Apple's Devices app keeps backing up to the PC, and the PC sends
each finished backup to the NAS. Create a shared folder in UGOS (say `homecloud-iphone`, the
NAS folder `HOMECLOUD_IPHONE_INCOMING` names) that the NAS user owning the homecloud folders can
write; on the PC, save that user's credentials once (`cmdkey /add:<nas> /user:<user> /pass`,
typed by you). Give the PC the NAS's push key: run `docker compose exec homecloud homecloud
iphone push-key` on the NAS, then `homecloud iphone push-key --set` on the PC and paste it (it
is a secret: anything holding it can push backups to the NAS). Then run
`homecloud iphone install-push --from C:\Users\<you>\Apple\MobileSync\Backup --to \\<nas>\homecloud-iphone --every 1h`.
Each push is signed with that key and sends only the files that differ from the newest copy on
the NAS, with the backup's SHA-256 manifest; the NAS takes in only signed pushes, checks every
file against the manifest and the copy's own plists (the right iPhone, encrypted, finished, not
dated in the future) before keeping it. Nothing breaks while the PC is off. On Windows the
scheduled push opens no window (Windows 11 24H2 or later) and writes what it does to
`%LOCALAPPDATA%\homecloud\logs\iphone-push.log`; Task Scheduler shows whether its last run
failed.
