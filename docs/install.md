# Install

On a NAS or another Linux host, use the container instead: [nas.md](nas.md).

## Requirements

- Windows 11 amd64, or Linux (amd64/arm64) with glibc ≥ 2.39 (Ubuntu 24.04, Debian 13) and
  Linux ≥ 5.8
- Go 1.27.5; Node.js 26 with pnpm (both pinned in `ui/package.json`)
- [kei](https://github.com/rhoopr/kei) 0.26.0 and FFmpeg 9.1 (`ffprobe` and `ffmpeg`), pinned
  in the config and checked by `homecloud doctor`. FFmpeg needs libwebp (thumbnails) and libjxl
  (JPEG XL previews in DNG 1.7 files); on Windows the Gyan `full_build` has both
- The desktop app additionally needs Rust (pinned in `desktop/src-tauri/rust-toolchain.toml`)
  and, on Linux, the [Tauri prerequisites](https://v2.tauri.app/start/prerequisites/)

## Build and install

```powershell
# The agent embeds the web app (ui/), so build that first.
pnpm --dir ui install --frozen-lockfile
pnpm --dir ui build

$dest = "$env:LOCALAPPDATA\Programs\homecloud"
go build -trimpath -o "$dest\homecloud.exe" ./cmd/homecloud
go build -trimpath -ldflags=-H=windowsgui -o "$dest\homecloud-agent.exe" ./cmd/homecloud-agent
& "$dest\homecloud.exe" doctor
& "$dest\homecloud.exe" install     # logon task with --config <this config>, started now
```

On Linux build both commands without `-ldflags`; `homecloud install` writes a systemd `--user`
unit (`loginctl enable-linger` keeps it running on a headless host).

## Desktop app

The desktop app (Tauri 2, `desktop/`) shows the same web app in a native window and talks to
the running agent with the token from its discovery file; the agent stays installed and running
on its own. The app and the agent are built from the same commit: install both together.

To use homecloud on a NAS instead, open **Settings → Connection → Connect to another device**,
enter its Tailscale address and a pairing code from `homecloud pair` there: the app
pairs once and keeps its own device token in the system credential store (Windows Credential
Manager, Secret Service on Linux). **Settings → Paired devices** lists and revokes paired
devices and signs browsers out; **Disconnect** revokes this computer there and returns to this PC's agent.

```powershell
pnpm --dir ui build                              # the installer packages ui/dist as it is
pnpm --dir desktop install --frozen-lockfile
pnpm --dir desktop tauri build --bundles nsis   # per-user installer, no admin rights
# Installs to %LOCALAPPDATA%\homecloud Desktop (apart from the agent's state in %LOCALAPPDATA%\homecloud).
& "desktop\src-tauri\target\release\bundle\nsis\homecloud Desktop_0.1.0_x64-setup.exe"
```

The installer's images are drawn in `desktop/installer/*.svg` from `desktop/app-icon.svg`, which
the app icons are generated from. NSIS needs them as 24-bit BMPs:
- `sidebar.svg` is 164×314, for the Welcome and Finish pages;
- `header.svg` is 150×57, for every other page of the installer and uninstaller.

After changing an SVG, render it at its own size and save the BMP next to it. For example:
1. Render it with headless Chrome:
   `chrome --headless --window-size=164,314 --screenshot=sidebar.png sidebar.svg`
2. Save that as a 24-bit BMP, e.g. with Pillow:
   `Image.open("sidebar.png").convert("RGB").save("sidebar.bmp")`.
