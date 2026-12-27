# Decisions

## 2026-10-28: scope
- New standalone Go server that speaks the Plex Media Server protocol to the
  official Plex apps. Resolve on Play, stream byte ranges, one container plus a
  4-step setup wizard.
- Keep cli_debrid's selection behaviour: Versions, filter/rank, manual assign,
  not-wanted/blacklist, content sources, scraper stats, notifications,
  Report-Issue replacement.
- No code from Ether (GPL-3.0). It may be used as a reference for features only.
- cli_debrid code and some CSS may be reused (decided 2026-10-28 by the repo
  owner, a main cli_debrid contributor). cli_debrid has no license file, so
  ported files carry a header naming cli_debrid (godver3/cli_debrid) as their
  origin. Parity is enforced with golden tests either way.

## 2026-10-28: usenet engine = AltMount (MIT)
Source: AltMount's rerun of Viren070's nzb-streaming-benchmarks harness
(kipsilabs/altmount `bench/nzb-streaming-benchmarks/RESULTS.md`, 2026-09-09,
single provider, consumer Wi-Fi; differences under ~20% are noise).

| App | Click→byte | Served /11 | Seq MB/s | p05 MB/s | Full seek |
|---|---:|---:|---:|---:|---:|
| AltMount | 613 ms | 10 | 77.0 | 52.0 | 278 ms |
| Decypharr v2.5 | 2.56 s | 7 | 76.0 | 52.5 | 292 ms |
| StremThru newz | 1.48 s | 10 | 36.9 | 14.9 | 546 ms |

Caveat: the report was produced by AltMount's authors. We re-run the same
harness against Clyde Instant's own endpoint once streaming lands, as a regression gate.

Reuse plan: import `github.com/javi11/nntppool/v5` as a module; vendor
AltMount `internal/{usenet,pool,holes}` (clean: only touch its config) into
`third_party/altmount` with its LICENSE. The archive importer and
`nzbfilesystem` depend on AltMount's database and metadata and need adapting.

## 2026-10-28: register with plex.tv as "Plex Media Server" (spare account only)
Plex Web 4.162.1 converts plex.tv resources to servers and marks any whose
`product` is not exactly "Plex Media Server" as `serverClass: SECONDARY`
("mobile server"); `onResourceAdd` then skips it. Registered as "Clyde Instant", the
server was listed by plex.tv but never contacted by Plex Web.

Decision (repo owner): send product "Plex Media Server" (`-plex-product`
default), the same trade-off Ether makes. This likely conflicts with Plex's
terms of service; the realistic risk is action against the plex.tv account
used. For now Clyde Instant is only claimed with a spare account, not the owner's
main account. Revisit before any wider use.

## 2026-10-28: Ether as a protocol reference
The repo owner OK'd studying how Ether talks to plex.tv and mirroring that
behaviour. Ether is GPL-3.0, so Clyde Instant takes protocol facts only
(endpoints, field names, encodings), never code. Facts used so far:
- claim/exchange: the reply's `<authentication-token>` element (what the
  official PMS image reads). It equals the `<user authenticationToken>`
  attribute; reading the element is just the safer match.
- A freshly claimed token is NOT a server token yet (403, code 1080 on
  /api/v2/server/access_tokens; resources list the server without an
  accessToken, so Plex apps say "Not authorized"). It becomes one after
  `POST servers.plex.tv/servers.xml?auth_token=` with a
  `<MediaContainer><Server name port machineIdentifier version/>` body, even
  though plex.tv answers 422. Found by bisecting PMS's startup calls with
  throwaway devices (2026-10-28): servers.xml alone flips it; user, features,
  unclaimed, media/providers, waiting, an empty body, CSR and pubsub do not.
- plex.direct CSR: multipart part `file`, no filename,
  `application/x-pem-file`, PEM CSR using plex.tv's raw subject; rate-limited.

## 2026-10-28: Phase 1 (PMS protocol spike) passed
The official Plex apps browse and play Clyde Instant's test title:
- Plex for Windows: direct play, byte-range reads of /library/parts.
- Plex Web (Firefox): asks protocol=hls; served as a keyframe-exact VOD
  playlist of ffmpeg -c copy TS segments, seeking works.
Required beyond the obvious endpoints: product "Plex Media Server",
servers.xml registration (server token), transcoderVideo=true.
Known gaps: pubsub presence (shows offline), plex.direct TLS (needed for
remote and some TV apps), websocket notifications, HLS quality menu ignored.

## 2026-10-28: debrid layer from mediastorm
godver3/mediastorm (Go, same author as cli_debrid, no license file; the repo
owner contributes to it and proposed reusing it) already resolves releases
on demand through debrid. Ported into internal/debrid with origin headers:
the Provider interface, Real-Debrid and TorBox clients (rate limiting,
retries) and their tests. Only its API-usage counter and two helpers were
replaced. AltMount is usenet-only, so debrid needs this separate client.
Selection (Versions/filter/rank) is still ported from cli_debrid; mediastorm
has a different ranking model.

## 2026-10-28: lab PMS removed
The throwaway PMS used to record fixtures (testdata/pms/sessions) has been
stopped, deleted and removed from the spare plex.tv account. Re-recording
needs a new lab server (cmd/pmsrecord -har works on a browser HAR).

## 2026-10-28: renamed Mirage → Clyde Instant
Repo owner's call. Module path, binaries, web UI path (/instant/), env
vars and the default server name all changed. Entries above were written
when the project was called Mirage; the name was replaced in them, except
in the recorded Plex fixtures (testdata), which are kept byte-for-byte.

## 2026-10-28: settings store, setup wizard, direct play only
- config.json (0600) in the data folder replaces command-line flags and
  secrets.json. First run seeds it from the flags and secrets.json; after
  that the flags are ignored with a warning. Name, listen address,
  published URLs, folders and keys apply without a restart.
- Unclaimed servers start in setup mode: the first Plex account to sign in
  to the web UI becomes the owner (claim token minted with that account via
  plex.tv/api/claim/token.json). Anyone who can reach the web UI before
  setup could claim it; same trade-off as PMS's own first-run setup.
- "Direct play only" advertises transcoderVideo=0 and refuses remux
  sessions. Plex apps then play the original whatever their quality
  setting; browsers (which cannot play MKV) get Plex's cannot-convert
  message. Clyde Instant never re-encodes in either mode.

## 2026-12-26: direct stream under Direct play only; subtitles as PMS and Ether
- Direct play only no longer refuses an app's direct stream (owner's call
  after scumball: a server that cannot convert, a phone app that plays only
  a direct stream). Video and sound are copied; anything that would need
  re-encoding is still refused. An app allowed to direct play does, as
  before; quality choices are not followed.
- Track codecs are given by PMS's names (srt, pgs, vobsub, vtt, dca, pcm):
  apps decide from them what they draw themselves.
- The file's own text tracks: a subtitle in the language is downloaded
  (seconds) before the track is read out of the file (all of it); slow
  answers are kept open with blank lines (Ether #191). Apple and Android HLS
  players get the picked text subtitle as a WebVTT rendition (Ether #618).
- Plex's subtitle search (GET/PUT /library/metadata/{id}/subtitles).

## Open
- Debrid client: StremThru `store/` vs decypharr providers (Phase 0 trial).
- go-ptt parity with parsett 1.7.0 (golden tests).
- Plex fixtures: record from a throwaway official PMS container
  (`../clyde-instant-lab`, host port 32490) claimed with a spare Plex account.
  Waiting on the account.
