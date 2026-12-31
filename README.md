# Clyde Instant

[![Latest release](https://img.shields.io/github/v/release/zab1996/clyde-instant)](https://github.com/zab1996/clyde-instant/releases/latest)
[![Discord](https://img.shields.io/badge/Discord-join-5865F2?logo=discord&logoColor=white)](https://discord.gg/ynqnXGJ4hU)

**A self-hosted, on-demand streaming server for Plex.** Every movie and TV
show on TMDB appears in your Plex apps as if it were already in your library.
Nothing is downloaded ahead of time and no library is stored: when someone
presses **Play**, Clyde Instant searches your torrent scrapers and Usenet
indexers, picks the best release for your quality profile, and streams it
instantly from **Real-Debrid**, **TorBox** or your **Usenet** provider.

- Works with the official **Plex apps** (TVs, streaming boxes, phones,
  desktop) and **Plex Web**, at home and away, and with friends you share it
  with.
- One small Docker container; no Plex Media Server, \*arr apps or download
  client needed.
- Quality profiles (**Versions**) per person, with resolution limits, filters
  and scoring. They are the same as [Clyde](https://github.com/godver3/clyde)'s,
  so Clyde users can import theirs.

> **Status: early (0.1).** It plays movies and TV in Plex apps and Plex Web
> every day, but expect rough edges. Download a backup (Settings → Backup)
> before updating.

**[Install](#install-with-docker-recommended)** · [Releases](https://github.com/zab1996/clyde-instant/releases) · [Discord](https://discord.gg/ynqnXGJ4hU) (the mediastorm/Clyde server: help, ideas, bug reports)

![Clyde Instant's Home page: what is playing, from which source, and each service's use today](docs/screenshots/home.png)

<details>
<summary><b>More screenshots</b></summary>

**Versions:** quality profiles with resolution, size, bitrate and language limits.

![Editing a Version](docs/screenshots/version-edit.png)

**Users:** a Version and library rows per person, including a different Version away from home.

![The Users page](docs/screenshots/users.png)

**Playback:** direct play only, or convert like Plex on the processor or a graphics card.

![Playback settings](docs/screenshots/playback.png)

</details>

Not affiliated with Plex, Inc.

The idea comes from [Ether](https://github.com/braedonsaunders/ether), which
does the same and much more (Jellyfin, Emby and other apps, Live TV, a full
transcoder, plugins). If you want a more feature-rich server, check it out.
Clyde Instant aims to stay small and simple: Plex apps, quality Versions,
debrid and Usenet.

## What it does

- **Whole catalogue in Plex.** Movies and shows from TMDB, with Plex-style
  home rows, your Plex watchlist as *My List*, and pins for *Recently Added*.
- **Instant play.** On Play it searches your scrapers and indexers, ranks the
  releases with your Version (resolution, required and unwanted words,
  preferred terms, size; the same filters and scoring as Clyde), and plays
  the best one that is ready: cached on Real-Debrid/TorBox, or on Usenet.
- **Only what can play:** films show from the day before their digital release,
  episodes from their air time (with a TVDB key; otherwise from their air date).
- **New Episodes:** a TV row per person with the latest episode of each show
  they watch, weekly episodes and new seasons alike.
- **Plex webhooks:** the addresses under your plex.tv account (Account →
  Webhooks, needs Plex Pass) are called for play, pause, resume, stop and
  watched, as by a Plex server, so trackers such as Scrob work with nothing to
  set up here. They are called for everyone's plays, with the viewer's name.
- **Next episode ready:** its release is picked during the last ten minutes of
  the one playing. A slow scraper is not waited for once there is enough to
  choose from, unless your Version prefers it.
- **Scrapers:** Torrentio, Zilean, Jackett, Nyaa, and any Stremio stream
  add-on (Comet, MediaFusion, AIOStreams, ...).
- **Usenet:** streamed directly from your providers (balanced by speed or in
  priority order), searched on your Newznab indexers. Plain videos, RAR and
  7z sets (password-protected ones too, with the NZB's password, and an
  archive inside an archive), and obfuscated posts (names recovered from
  yEnc headers or the PAR2 index). Compressed archives can't be streamed
  and are skipped. A few articles gone from every provider play as a brief
  glitch instead of stopping the film; more than that moves the play to
  another copy of the same release (another indexer's, or a debrid torrent).
- **Fallback Versions:** when a Version has nothing playable, its fallback is
  used, as in Clyde.
- **Per person:** each person (you, your Plex Home and friends you share
  the server with) can have their own
  Version and library rows. Two people can watch one title with different
  Versions; it is searched once. Each person (or everyone) can also get a
  different Version away from home, e.g. 4K at home and 1080p remote. Rows
  can be copied from one person to others.
- **Your rows:** choose, order and add the rows of the Movies and TV Shows
  libraries (genre, streaming service, language, country, years, TMDB and
  public MDBList lists), and which of them are on Plex's Home too.
  The two libraries can be renamed under Settings → Server.
- **Posters with ratings and tags (optional):** paste a poster address from
  [btttr.cc](https://btttr.cc/configure) (or a similar service) under
  Settings → Metadata; titles it does not have keep their TMDB poster.
- **Subtitles:** downloaded on Play from OpenSubtitles (login only, no API key),
  SubDL, SubSource, Gestdown and TVsubtitles, matched to the release that plays.
  They show in Plex apps and in Plex Web.
- **Another release, or converted like Plex:** apps that cannot play a file,
  or ask for a lower quality, get a release that fits played untouched, or
  when none does, the file converted to H.264 (processor or graphics card).
  With **Direct play only** on, video is never re-encoded: browsers get a
  release they can decode instead.
- **Polite to your accounts:** searches only happen when a title is opened or
  played, answers are reused, every service is rate limited, and indexers are
  paused at their daily limit.

## What you need

- A **Plex account** (the server is added to it as a separate server).
- A free **TMDB API key**: themoviedb.org → Settings → API.
- At least one source:
  - a **debrid account** (Real-Debrid and/or TorBox), and/or
  - a **Usenet provider** plus a **Newznab indexer**.
- Optional: a TVDB key (episodes show at their exact air time), an OpenSubtitles login, SubDL or
  SubSource keys. Gestdown and TVsubtitles need nothing and are on from the start.

## Install with Docker (recommended)

The image is published to the GitHub Container Registry as
`ghcr.io/zab1996/clyde-instant`. `latest` is rebuilt on every change to `main`; to stay on a release, use its
number instead (for example `ghcr.io/zab1996/clyde-instant:0.1.1`). It runs on x86-64 and on ARM
(arm64: Oracle Ampere, Raspberry Pi 4/5 with a 64-bit OS); Docker picks the right one. Create a `docker-compose.yml`:

```yaml
services:
  clyde-instant:
    image: ghcr.io/zab1996/clyde-instant:latest
    container_name: clyde-instant
    network_mode: host
    environment:
      - TZ=America/Toronto
      - CLYDE_INSTANT_IMAGE_CACHE_MB=256   # posters kept on disk (0: none)
      - CLYDE_INSTANT_IMAGE_CACHE_DAYS=30  # a poster unused this long is removed
    volumes:
      - ./clyde-instant-data:/data
      # Usenet cache on a hard drive (see "Where to keep the Usenet cache"):
      # - /mnt/hdd/clyde-instant-cache:/cache
    # ...or in memory instead:
    # tmpfs:
    #   - /cache:size=4g
    restart: unless-stopped
```

```sh
docker compose up -d
```

Open **http://&lt;this-machine&gt;:32450/instant/** and continue with
[First start](#first-start).

<details>
<summary><b>Why host networking (and how to use bridge networking instead)</b></summary>

With `network_mode: host`, Clyde Instant publishes this machine's real LAN
address to Plex, and scrapers running on the same machine (Zilean, Comet,
Jackett) are reachable at `127.0.0.1`.

If you prefer bridge networking, publish the port and tell Clyde Instant the
address Plex apps should use (first start only; later change it under
Settings → Server):

```yaml
    ports:
      - "32450:32450"
    command: ["-publish", "http://192.168.1.10:32450"]
```

Use your machine's LAN address, and reach other containers by their address
rather than `127.0.0.1`.

</details>

<details>
<summary><b>Where to keep the Usenet cache</b></summary>

The Usenet cache writes everything that streams, all the time. On an SSD
that is a lot of wear for little gain, so put it on a **hard drive** or in
**memory**, not on an SSD:

- **Hard drive:** mount a folder of it at `/cache` (the commented line in the
  compose file above).
- **Memory:** use the `tmpfs` lines instead. It is emptied on restart, which
  costs nothing: the cache only helps rewinds and repeat plays within a few
  hours.

Then set **Settings → Storage → Cache folder** to `/cache` and **Cache size**
below what that place holds (for memory, below the `size=`). By default the
cache is `/data/cache`, inside the data folder. The **Repackaging folder**
(pieces written while a browser plays or a video is converted) is short-lived
and can go in the same place.

</details>

### Updating

```sh
docker compose pull && docker compose up -d
```

The top bar says **Update: v…** when a newer release is out, and **Release
notes** shows what changed in each version (GitHub is asked every six hours;
set `CLYDE_INSTANT_UPDATE_CHECK=0` to turn both off).

Your settings, Versions and sign-ins are kept in `./clyde-instant-data`.

## Run without Docker

Linux builds for x86-64 (`clyde-instant-linux-amd64`) and ARM
(`clyde-instant-linux-arm64`) are attached to each release. `ffmpeg` (with `ffprobe`)
must be installed.

```sh
chmod +x clyde-instant-linux-amd64
./clyde-instant-linux-amd64 -data ./data -catalog ./data/catalog.json
```

To build from source (Go 1.26+, a C compiler):

```sh
go build -o clyde-instant ./cmd/clyde-instant
```

The code is described in [docs/architecture.md](docs/architecture.md); run
`make check` before sending a change.

## First start

1. Open `http://<this-machine>:32450/instant/` and **Sign in with Plex**. The
   account you sign in with becomes the owner, and *Clyde Instant* appears as
   a server in every Plex app signed in to it.
2. The setup wizard walks through:
   1. **Your Plex server:** its name and the addresses Plex apps use.
   2. **Connect your services:** debrid keys, Usenet providers, indexers.
   3. **Metadata:** TMDB key (required), TVDB key (optional: episode air times).
   4. **Versions:** keep the defaults (1080p, falling back to 720p, and 4k) or
      import yours from Clyde (below).
   5. **Subtitles** (optional), then **Review & start**.
3. Open any Plex app, pick **Clyde Instant**, and play something.

<details>
<summary><b>Import your Versions from Clyde</b></summary>

In Clyde: **Settings → Version Settings → Export**. In Clyde Instant:
**Versions → Import from Clyde**, choose the file (Clyde's whole
`config.json` works too; only its Versions are read), and import. Your
scraper priorities come along when the scrapers have Clyde's names
(`Zilean_1`, `Comet_1`, ...) at that moment; you can rename them afterwards.
Priorities can also be set by hand under **Versions → Edit → Scraper
priorities**. Without any, no scraper or indexer is preferred.

</details>

<details>
<summary><b>Watch from outside your home (remote access)</b></summary>

Like Plex's Remote Access:

1. On your router, forward a port (any free one, e.g. `20232`) to this
   machine's listen port (`32450`).
2. Enter that port under **Settings → Server → Remote access port**.

Clyde Instant then publishes your public address (as plex.tv sees it, kept up
to date when it changes) with that port, and gets this server's own
`*.plex.direct` certificate from plex.tv, as a Plex server does, so Plex apps
connect securely, at home and away. Secure and plain connections share the
port. Watching away from home in Plex's apps needs Plex Pass (or Remote Watch
Pass) on the server owner's account, as with any Plex server. Clyde Instant
reads the owner's Plex Pass from plex.tv and tells the apps, so friends are not
asked to buy a Remote Watch Pass.

To use a domain of your own instead (behind a reverse proxy), add it under
**Addresses Plex apps connect to**.

</details>

## Using it

- **Home:** what is playing, which release, and each service's API use today.
- **Library:** trending and popular titles; ★ pins a movie to Plex's *Recently
  Added*, ⊘ hides a title everywhere, ▶ *Test play* finds a release now and
  shows why it was picked.
- **Versions:** your Versions as cards, each saying who plays with it.
- **Users:** each person's Version and library rows.
- **Activity:** every title opened or played: releases found, how they were
  ranked, which account served it, and why a browser got a different release.
  ☆ next to a release **pins** it to that title: it is played first from then
  on, by every Version that keeps it (the next one plays if it stops working).
- **Logs:** the live log, with filters and download. It keeps the detail
  (debug) for the last 20,000 lines: the page shows the latest 5,000, Download
  and Share logs all of them; `docker logs` shows the main events only.
  The lines are also written to `logs/clyde-instant.log` in the data folder
  (up to 8 MB, then moved to `.log.1`), so a restart or an update keeps them.
  Each play gets one line saying the player, what it asked for, the file and
  what the server did and why; conversions also log the ffmpeg command and
  warn when they can't keep up; every release considered is listed with its
  score or the reason it was turned down; Usenet providers report their
  connections, errors and missing articles every 5 minutes. **Share logs**
  uploads it with a settings and system summary (processor, memory, disks,
  ffmpeg, graphics cards) to paste.c-net.org for a public link; keys, logins
  and outside addresses are hidden first.
- **Settings:** sources, scrapers, metadata, subtitles, storage, request
  limits, playback.

<details>
<summary><b>Share with friends</b></summary>

Share the server in Plex as you would any Plex server (Plex Web → Settings →
Manage Library Access, or *Share* on the server). Friends see it in their Plex
apps and appear on the **Users** page, where they can get their own Version
and rows. Age limits you set on the share (*Restrictions*: allowed or blocked
ratings, or a highest rating) apply here too, using TMDB's US ratings; a title
without a rating is hidden from a friend who has an allowed list or a
highest rating. Label limits are ignored.

</details>

<details>
<summary><b>Choose your library rows</b></summary>

**Users → Library rows** sets the rows Plex shows in each library. Drag a
row by its handle to move it, switch it off, rename it, or add one: a genre, a
streaming service in your country, a range of years, a mix of those, or a
public TMDB list. *Everyone* applies to all viewers; pick a person (you or a
Plex Home member) to give them different rows, or a Version of their own.

</details>

<details>
<summary><b>Set up subtitles</b></summary>

Under **Settings → Subtitles**, pick your languages and providers. OpenSubtitles
needs only your login. Its API often refuses an opensubtitles.com login; if
**Test OpenSubtitles** says so, enter your opensubtitles.org login in the second
pair of fields (as in Clyde). opensubtitles.org only gives subtitles to apps for
VIP accounts: the test downloads one subtitle and says so if yours gets the
"become VIP" notice instead. SubSource and SubDL take a free API key.

</details>

<details>
<summary><b>Set the time zone</b></summary>

Where "today" is, for films and episodes: **Settings → Server → Time zone**.
Empty uses the machine's (`TZ` in Docker). When the machine says UTC, the web
page fills it in from your computer the first time you open it.

</details>

<details>
<summary><b>Stay under indexer limits</b></summary>

Indexers that report their daily limit are paused when it is reached. Most
report nothing, or only what was used: set **Daily limit** on the indexer
(Settings → Indexers) to stay under it.

</details>

<details>
<summary><b>Direct play only, or convert like Plex (transcoding)</b></summary>

**Settings → Playback → Direct play only** decides whether video is ever
re-encoded. It is off in a fresh setup.

**Off** (like a normal Plex server):

- A Plex app that can play the file plays it as it is.
- An app that cannot play the video (HEVC on an older TV, 10-bit, ...), or
  whose quality setting asks for less than the original (a remote quality
  limit, or 720p picked in the player), first gets **another release that
  fits**, played untouched: the best one in your Version within that bitrate
  and size, in a codec the app decodes (an idea from Ether). Activity shows
  it as *swapped in for a player*. Nobody else watching the title is
  affected.
- Only when no release fits is the video converted to H.264 as it streams:
  at most 1080p and the bitrate asked for, with HDR turned into SDR.
- Sound an app cannot play is converted to AAC.
- Browsers get the same: the normal release, converted where needed.
- Plex's desktop apps (Plex for Mac, Windows, Linux, HTPC) decide for
  themselves and always ask for direct play; lowering the quality in the app
  is what makes them convert. They get the conversion as one Matroska stream,
  as from Plex. A Mac or PC that cannot decode a file smoothly (older Macs and
  10-bit HEVC, for one) plays well with the quality set to 1080p.
- Converting takes a lot of processor time. **Convert video with** picks the
  processor (x264), an NVIDIA card (NVENC) or Intel Quick Sync/AMD graphics (VAAPI);
  **Test encoder** converts a 4K HDR clip and says whether it works, how fast,
  and what ran on the card. With a card, H.264/HEVC files are decoded, scaled
  and turned from HDR to SDR on it too; a file it cannot decode is done on the
  processor. A 4K source needs roughly a 6-core processor per viewer, a
  graphics card much less. NVIDIA prepares its filters once (about 5 s) the
  first time; they are kept in `data/cache/cuda`.

**On**:

- Plex apps play the original file, whatever their quality setting.
- Browsers (Plex Web) get the best release they can decode: H.264 with
  AAC/MP3/Opus audio. MP4 files play as they are; other files are repackaged
  into MP4 as they stream (copied, never re-encoded). The Activity page says
  why a browser got a different release than the Plex apps.
- **Convert sound for browsers** (off by default) lets a browser have releases
  with Dolby or DTS sound: the sound becomes AAC as it streams, the video is
  copied. Plex apps are not affected.
- Image subtitles (PGS, VobSub) are hidden; a downloaded SRT replaces them.

</details>

<details>
<summary><b>Use a graphics card in Docker (NVIDIA, Intel Quick Sync, AMD)</b></summary>

NVIDIA: install the NVIDIA Container Toolkit on the machine. With Docker 25 or
newer, check that `docker info` lists `nvidia.com/gpu=all` under CDI devices
(if not: `sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`), then add
to the service. Only this container is recreated; Docker is not restarted.

```yaml
    devices:
      - nvidia.com/gpu=all
    environment:
      - NVIDIA_DRIVER_CAPABILITIES=compute,video,utility
```

Older Docker: run `sudo nvidia-ctk runtime configure --runtime=docker` and
restart Docker (this restarts every container), then use `runtime: nvidia`
and `NVIDIA_VISIBLE_DEVICES=all` with the same capabilities line.

Intel (Quick Sync) or AMD: choose **Intel/AMD graphics (VAAPI)**; the image
ships the drivers (Intel iHD + i965, AMD Mesa; the ARM image has Mesa only). Pass the device:

```yaml
    devices:
      - /dev/dri:/dev/dri
```

If the container does not run as root, also add `group_add: ["<gid>"]` with
the group id of `/dev/dri/renderD128` (`stat -c %g /dev/dri/renderD128`).

</details>

## Data folder

Everything lives in `/data` (Docker) or the `-data` folder:

| File | What |
|---|---|
| `config.json` | settings, keys, providers, scrapers (owner-only permissions) |
| `versions.json`, `settings.json` | Versions and everyone's Version |
| `state.json` | the server's Plex identity and owner |
| `subtitles/` | downloaded subtitles |
| `tmdb/` | title details from TMDB, refreshed every few days |
| `images/` | posters and backgrounds: up to `CLYDE_INSTANT_IMAGE_CACHE_MB` (256), each removed after `CLYDE_INSTANT_IMAGE_CACHE_DAYS` (30) unused |
| `cache/` | Usenet article cache (size under Settings → Storage; each piece is deleted after 6 hours) |
| `transcode/` | pieces repackaged or converted for a player that is playing, a few minutes of each film |
| `budget.json` | today's API use per service |
| `pins.json` | releases pinned to titles |

Keep it private: it holds your keys.

**Settings → Backup** downloads the files that matter (settings and keys,
Versions, everyone's Version and rows, the Plex registration, watch history,
pins) as one zip, and restores one: Clyde Instant restarts with it, keeping
what it replaced in a `before-restore-…` folder. Docker starts it again by
itself; without Docker, start it again.

## Troubleshooting

- **"This server is not powerful enough to convert video"** in Plex: the app
  wanted a conversion while Direct play only is on. Turn it off, or in Plex
  apps set quality to *Original*; in a browser, see the Activity page for why
  no release fit.
- **A converted stream stutters:** the encoder is slower than real time.
  **Test encoder** shows its speed; use a graphics card, or set the player's
  quality to *Original* where it can play the file.
- **Nothing found for a title:** Activity shows what each scraper returned
  and why releases were rejected by your Version.
- **Something else:** the **Logs** page, or `docker logs clyde-instant`.
