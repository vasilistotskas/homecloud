# syntax=docker/dockerfile:1
#
# homecloud for a NAS or any Linux host: the agent, the CLI, kei, FFmpeg,
# restic and rclone in one image, for linux/amd64 and linux/arm64. Build with
#   docker buildx build --platform linux/amd64,linux/arm64 -t homecloud .
# Every build input is pinned: base images by digest, Node.js and the web
# app's packages by the checksums in ui/pnpm-lock.yaml, kei by its release
# checksums, restic and rclone by their signed releases' checksums, FFmpeg by
# its signed release tarball's checksum, smartmontools by
# its Debian package version. Base images are named in full in each FROM, so
# Dependabot can keep their digests current (.github/dependabot.yml).
# Deployment: deploy/compose.yaml and the README.

# The web app, embedded in the agent. Built once, on the build machine, with
# pnpm's own image at the version ui/package.json's packageManager names (bump
# both together, with pnpm self-update; Dependabot leaves this image alone),
# which installs the Node.js that ui/package.json's devEngines.runtime pins.
FROM --platform=$BUILDPLATFORM ghcr.io/pnpm/pnpm:12.26.0@sha256:a786cedd8eb12b4952d107fc1fd803b1f5dbd09bbe6b3ff324bdbabcb582e842 AS ui
WORKDIR /src/ui
COPY ui/package.json ui/pnpm-lock.yaml ui/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY ui/ ./
RUN pnpm build

# homecloud and homecloud-agent: pure Go, cross-compiled for the target.
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS go
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/ui/dist ui/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-X main.version=${VERSION}" -o /out/ ./cmd/homecloud ./cmd/homecloud-agent

# kei, the iCloud Photos downloader: its release binary, checked against the
# release's published SHA-256 (kei v0.26.0 SHA256SUMS.txt).
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS kei
ARG TARGETARCH
ARG KEI_VERSION=0.26.0
ARG KEI_SHA256_AMD64=64375e0a8f924b9b20aee0dcafc5bc941df1cb8ead4b814a1d514065ad221cb4
ARG KEI_SHA256_ARM64=53ecd1261bc2cc6e900758d326a158d5e4985e5a5e890c54100c373cf830a937
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) asset=kei-linux-x86_64.tar.gz;  sum=$KEI_SHA256_AMD64 ;; \
      arm64) asset=kei-linux-aarch64.tar.gz; sum=$KEI_SHA256_ARM64 ;; \
      *) echo "unsupported architecture $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/kei.tar.gz "https://github.com/rhoopr/kei/releases/download/v${KEI_VERSION}/${asset}"; \
    echo "${sum}  /tmp/kei.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/kei.tar.gz -C /usr/local/bin kei

# restic and rclone, for the off-site copy ([offsite]): their release binaries,
# checked against the SHA-256 in each release's SHA256SUMS, whose signatures
# were verified once (restic: CF8F18F2844575973F79D4E191A6868BD3F7A907,
# rclone: FBF737ECE9F8AB18604BD2AC93935E02FF3B54FA). restic 0.20.0's binaries
# are built with Go 1.27.4.
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS offsite
ARG TARGETARCH
ARG RESTIC_VERSION=0.20.0
ARG RESTIC_SHA256_AMD64=0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7
ARG RESTIC_SHA256_ARM64=1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef
ARG RCLONE_VERSION=1.76.0
ARG RCLONE_SHA256_AMD64=b00f00b3266c3764413afe599d3ec316f6f43b3e0ea8a0bc1d186d2133e46df7
ARG RCLONE_SHA256_ARM64=ee169016675e23a69d77240565133ff7dbc9b33d16fa8f7053d4af39f1eaeb78
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl bzip2 unzip && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) restic_sum=$RESTIC_SHA256_AMD64; rclone_sum=$RCLONE_SHA256_AMD64 ;; \
      arm64) restic_sum=$RESTIC_SHA256_ARM64; rclone_sum=$RCLONE_SHA256_ARM64 ;; \
      *) echo "unsupported architecture $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/restic.bz2 \
      "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_${TARGETARCH}.bz2"; \
    echo "${restic_sum}  /tmp/restic.bz2" | sha256sum -c -; \
    bunzip2 -c /tmp/restic.bz2 > /usr/local/bin/restic; \
    curl -fsSL -o /tmp/rclone.zip \
      "https://github.com/rclone/rclone/releases/download/v${RCLONE_VERSION}/rclone-v${RCLONE_VERSION}-linux-${TARGETARCH}.zip"; \
    echo "${rclone_sum}  /tmp/rclone.zip" | sha256sum -c -; \
    unzip -j -o /tmp/rclone.zip "rclone-v${RCLONE_VERSION}-linux-${TARGETARCH}/rclone" -d /usr/local/bin; \
    chmod 0755 /usr/local/bin/restic /usr/local/bin/rclone

# FFmpeg from its release tarball (signed with FFmpeg's release key
# FCF986EA15E6E293A5644F10B4322F04D67658D8; the checksum below is of the
# verified tarball), compiled for the target with libwebp (thumbnails),
# libjxl (JPEG XL previews in DNG 1.7 files) and zlib (PNG); autodetection is
# off so nothing else slips in. Only ffmpeg and ffprobe are built, without
# network support.
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS ffmpeg
ARG BUILDARCH
ARG TARGETARCH
ARG FFMPEG_VERSION=9.1
ARG FFMPEG_SHA256=1a4d394ae63d190a526cd052eb4415c156b5c5e2df37efab41a7de0b8fde2433
# The native C compiler (FFmpeg's build tools run on the build machine) and,
# for another architecture, Debian's cross compiler for the target.
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) cross=gcc-x86-64-linux-gnu ;; \
      arm64) cross=gcc-aarch64-linux-gnu ;; \
      *) echo "unsupported architecture $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    if [ "$TARGETARCH" = "$BUILDARCH" ]; then cross=""; else dpkg --add-architecture "$TARGETARCH"; fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl xz-utils make pkg-config nasm gcc libc6-dev \
      $cross "libwebp-dev:$TARGETARCH" "libjxl-dev:$TARGETARCH" "zlib1g-dev:$TARGETARCH"; \
    rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    curl -fsSL -o /tmp/ffmpeg.tar.xz "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz"; \
    echo "${FFMPEG_SHA256}  /tmp/ffmpeg.tar.xz" | sha256sum -c -; \
    mkdir /src; tar -xJf /tmp/ffmpeg.tar.xz -C /src --strip-components=1
WORKDIR /src
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) arch=x86_64;  triple=x86_64-linux-gnu ;; \
      arm64) arch=aarch64; triple=aarch64-linux-gnu ;; \
    esac; \
    cross=""; \
    if [ "$TARGETARCH" != "$BUILDARCH" ]; then \
      cross="--enable-cross-compile --arch=$arch --target-os=linux --cross-prefix=${triple}-"; \
    fi; \
    PKG_CONFIG_LIBDIR="/usr/lib/${triple}/pkgconfig:/usr/share/pkgconfig" ./configure \
      --prefix=/opt/ffmpeg $cross \
      --pkg-config=pkg-config \
      --enable-libwebp --enable-libjxl --enable-zlib \
      --disable-ffplay --disable-doc --disable-network --disable-debug --disable-autodetect; \
    make -j"$(nproc)"; \
    make install

# The runtime: Debian 13 (kei needs glibc 2.39 or newer).
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
# smartctl reads the archive drives' health (drive_health.source = "smartctl")
# in the smartctl sidecar, a container of its own (`homecloud smartctl serve`,
# deploy/compose.yaml); the agent's container has neither the drives nor any
# capability. smartmontools 7.5 comes from Debian's official backports
# (trixie has 7.4). Docker gives a non-root container user no capabilities of
# its own, so smartctl carries the ones it needs as file capabilities:
# CAP_SYS_RAWIO (ATA) and CAP_SYS_ADMIN (NVMe) to send SMART commands,
# CAP_DAC_OVERRIDE to open the drives' nodes. Nothing else in the image is
# setuid or setgid: those bits are stripped before smartctl gets its
# capabilities.
ARG SMARTMONTOOLS_VERSION=7.5-2~bpo13+1
RUN printf 'Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie-backports\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
        > /etc/apt/sources.list.d/backports.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata libdbus-1-3 libwebp7 libwebpmux3 libsharpyuv0 libjxl0.11 zlib1g libcap2-bin \
    && apt-get install -y --no-install-recommends -t trixie-backports "smartmontools=${SMARTMONTOOLS_VERSION}" \
    && find / -xdev -type f -perm /6000 -exec chmod a-s {} + \
    && setcap cap_dac_override,cap_sys_rawio,cap_sys_admin+ep /usr/sbin/smartctl \
    && apt-get purge -y libcap2-bin \
    && apt-get autoremove -y \
    && rm -rf /var/lib/apt/lists/*
COPY --from=go /out/ /opt/homecloud/bin/
COPY --from=kei /usr/local/bin/kei /opt/kei/kei
COPY --from=offsite /usr/local/bin/restic /opt/restic/restic
COPY --from=offsite /usr/local/bin/rclone /opt/rclone/rclone
COPY --from=ffmpeg /opt/ffmpeg/bin/ffmpeg /opt/ffmpeg/bin/ffprobe /opt/ffmpeg/bin/
# Mount points: the archive (storage.root), the configuration, the agent's
# and kei's state (iCloud sessions; keep it private), and ledger snapshots
# (backup.dir, on another drive than the archive).
ENV PATH=/opt/homecloud/bin:$PATH \
    HOMECLOUD_CONFIG=/config/config.toml \
    XDG_STATE_HOME=/state \
    KEI_DATA_DIR=/state/kei \
    HOME=/state/home \
    XDG_RUNTIME_DIR=/tmp/homecloud-run
# Never root by default: compose runs it as the NAS user that owns the
# folders (user: PUID:PGID), and `docker run` takes --user UID:GID.
USER 65532:65532
ENTRYPOINT ["homecloud-agent"]
