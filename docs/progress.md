# Progress notes (October 2026)

> Kept as history and no longer updated. For how the code works now, see
> [architecture.md](architecture.md).

Updated as work lands. Newest state at the top of each section.

## Running instance
- Run: `go build -o bin/clyde-instant ./cmd/clyde-instant && ./bin/clyde-instant -data data -debug`
- Web UI: http://localhost:32450/instant/
- Restart: `pkill -x clyde-instant` (never `pkill -f`: it matches its own shell).

## Done
- Status page "Now streaming" (client, direct play/HLS/DASH, release, account, progress, bytes).
- Rename Mirage → Clyde Instant (repo zab1996/clyde-instant, module, paths, UI).
- Settings store (config.json), Settings page, Test buttons, TVDB key slot.
- Setup wizard; unclaimed server starts in setup mode and claims on first Plex sign-in.
- Direct play only switch (transcoderVideo=0, remux refused).

## In progress: Usenet
- [x] `internal/usenet/nzb.go` NZB parser
- [x] `internal/usenet/pool.go` nntppool client from Settings providers (main by priority, backfill = nntppool Backup)
- [x] `internal/usenet/cache.go` in-memory article LRU + single-flight
- [x] `segfile.go` seekable ReaderAt over one NZB file (yEnc part offsets, readahead) — tested incl. uneven articles
- [x] `release.go` open NZB → main video: plain file, or stored RAR via rardecode.ListArchiveInfo over a virtual fs.FS; obfuscated names via yEnc; reject compressed/encrypted for now (RAR path untested: no rar tool here — verify live)
- [x] health check before accepting (BODY at start/middle/end, not STAT only) — Media.Check
- [x] `server.go` loopback-only HTTP server serving opened releases (so proxy/ffprobe/HLS work unchanged)
- [x] `internal/newznab` search client (t=movie&imdbid), results as scrape.Result with NZB URL
- [x] resolver: rank Usenet + Torrentio together, try in rank order, race same title across both
- [x] wire pool to config changes (rebuild on provider edits); article cache fixed 256 MB in memory
- [x] tests (NZB parse, segfile, newznab parse, resolver Usenet-only)
- [ ] LIVE TEST: owner adds provider + indexer in Settings, plays a movie; verify stored RAR path, speed, seek
- [ ] disk cache in Storage → Cache folder (setting exists, unused so far)

## "It just plays"
- [x] Skip Intro/Credits: named chapters + TheIntroDB (confidence >= 0.2, runtime within 5%), Marker elements
      on play queues and metadata (includeMarkers=1). Play queue creation now resolves. Movies on TheIntroDB
      are thin (mostly 0.1 single submissions); TV coverage is better.
- [x] failover, direct-play safe: on upstream failure re-resolve the SAME release (fresh link / other debrid
      account), accept only an identical size; retry the client's range once
- [ ] failover to a different release: only possible for HLS/DASH sessions (needs timestamp mapping) — later
- [ ] OpenSubtitles (needs key slot) + external subtitle streams; dialogue alignment later

## In progress: TV shows
Design: an episode is a playable catalog.Movie (Kind "episode" + show/season/episode fields), so parts,
decision, sessions, markers and failover work unchanged. Shows/seasons are browse-only Directory nodes.
ratingKeys: movie 10M+tmdb (unchanged); show 2e15+tmdb; season 3e15+tmdb*1e3+s; episode 4e15+tmdb*1e7+s*1e4+e.
- [x] tmdb: tv/{id} (+external_ids), tv/{id}/season/{n}, trending/popular tv, search tv
- [x] rank: episode gate in filterOne (exact SxxEyy or season pack holding it; per-episode size/bitrate);
      NOT the exact cli_debrid episode path yet (golden port = follow-up)
- [x] scrape: Torrentio series (imdb:S:E); newznab tvsearch (imdbid/tvdbid + season/ep)
- [x] debrid file pick: fileIdx when it parses to the episode, else SxxEyy name match
- [x] usenet: pick the episode's video in multi-file NZBs / RAR packs
- [x] resolve: Movie gains Season/Episode; cache key includes them
- [x] library: shows in rows/search, seasons + episodes built from TMDB on demand
- [x] pms: TV section (id 2), show/season Directory nodes, /children, /allLeaves, episode Video nodes
      (grandparent*/parent* attrs), hubs, search; TheIntroDB season/episode params for markers
- [ ] Plex watchlist: shows into My List (watchlist source still returns movies only)
- [x] LIVE: Breaking Bad search/seasons/episodes browse; S01E02 resolved 1.3 s on TorBox, TheIntroDB intro marker, range reads OK
- [x] anime: Kitsu id (Torrentio kitsu:ID:abs), Nyaa RSS search, absolute numbers in gate + file pick, Newznab text search, 'complete' in other languages, file-level match (Torrentio's pointed file is the episode)
- [ ] follow-up: exact cli_debrid episode filter/rank port with golden data

## Watch state (Continue Watching)
- [x] data/watch.json: resume points (>= 60 s), watched at 90 % or at the credits when earlier, from /:/timeline, /:/scrobble, /:/unscrobble,
      /:/progress, removeFromContinueWatching; viewOffset/viewCount/lastViewedAt on items, viewedLeafCount on shows
- [x] Continue Watching hub (+ /hubs/home/onDeck, /library/onDeck): in progress, then next episode per show
- [x] show page: includeChildren (seasons inline) + includeOnDeck; /related answers empty
- [x] per-user state (owner + Plex Home members; friends via plex.tv sharing not yet)

## In progress (2026-10-29 batch)
- [x] Usenet disk cache: articles on disk in Storage → Cache folder, size-capped, LRU by last use, live reconfig
- [x] Web UI Library page lists shows (trending, popular, search)
- [x] Per-user watch history keyed by plex.tv account; Plex Home members allowed in (each own history)
- [x] OpenSubtitles login in Settings (API key + username/password) with Test; subtitle fetching next

## Next

## Open questions for the owner
- Making the repo public is blocked on: home IP in testdata/pms/sessions/har-firefox-play.jsonl
  history (needs history scrub); internal/rank (cli_debrid) and internal/debrid (mediastorm) are
  ported from godver3 repos with no license; "Plex Media Server" product registration.
