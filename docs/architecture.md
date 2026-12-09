# How the code is organised

One Go program. Plex apps talk to it as if it were a Plex Media Server; the
owner uses the web UI at `/instant/`.

## What happens on Play

1. A Plex app opens a title (`internal/pms`). Titles come from TMDB through
   `internal/library`.
2. `internal/resolve` searches every scraper (`internal/scrape`) and indexer
   (`internal/newznab`) at once, and has `internal/rank` filter and score the
   releases with the active Version.
3. The best releases are tried in order: on the debrid accounts
   (`internal/debrid`) and on Usenet (`internal/usenet`) at the same time. The
   first copy that is ready wins. Torrents added for a try that is not used are
   removed again; ones already on the account are never touched.
4. The app reads the file through `pms` (range requests passed on). A client
   that cannot play it gets it from `internal/stream` (ffmpeg): copied into
   segments, or, with Direct play only off, another release that fits the
   client (`pms/swap.go`), else converted where `pms/transcode.go` decides
   the client needs it (codec, quality setting).

## Packages

| Package | What |
|---|---|
| `cmd/clyde-instant` | the server: wiring, owner and claim, listener |
| `cmd/clyde-instant-resolve` | resolves one film from the command line |
| `cmd/uipreview` | the web UI with sample data (`make preview`) |
| `cmd/pmsrecord` | records a real Plex server for the protocol tests |
| `internal/pms` | the Plex protocol |
| `internal/plextv` | plex.tv: claim, publishing, who a token belongs to |
| `internal/webui` | the web UI: one file per page or settings group |
| `internal/library`, `catalog`, `tmdb`, `mdblist` | titles, their details and current release; MDBList rows |
| `internal/sources` | Plex watchlists |
| `internal/resolve` | search, pick and open a release; the Activity records |
| `internal/rank` | Clyde's filters and scoring (a port, held to Clyde by golden tests) |
| `internal/scrape`, `newznab` | torrent scrapers, Usenet indexers |
| `internal/debrid`, `usenet` | Real-Debrid and TorBox; NZB streaming and its cache |
| `internal/epmatch`, `anime` | which file is which episode; Kitsu ids |
| `internal/compat`, `stream` | what a browser can play; repackaging and converting (ffmpeg) |
| `internal/subtitles`, `lang`, `markers` | subtitles (OpenSubtitles through its XML-RPC login), language names, skip intro/credits |
| `internal/watch` | resume points and watched state per viewer |
| `internal/config`, `check` | settings; the Test buttons |
| `internal/budget` | request limits per service |
| `internal/redact`, `logbuf` | keys out of errors and logs; the Logs page |
| `internal/fsutil`, `lru` | safe file writes; a small cache |

## Rules worth knowing

- Outbound API calls use the default HTTP transport, so `budget` can limit them.
  Only media streams go around it.
- Return HTTP client errors through `redact.Err`: addresses can hold keys.
- Write files in the data folder with `fsutil`, so a crash cannot leave half of
  one.
- A title's release never changes while somebody is watching it.
- A title plays as a separate view per Version and kind of client
  (`pms/views.go`): each has its own release, media info and subtitles, so
  people with different Versions do not change each other's file. The search
  behind them is shared.

Run `make check` before a commit. Why things are the way they are:
[decisions.md](decisions.md).
