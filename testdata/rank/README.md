# Ranking parity data

Generated from cli_debrid @ 9ea74d34 by `tools/golden`:

- `config.json`: Scraping settings and the live Versions (no secrets).
- `presets.json`: cli_debrid's optional default Versions.
- `corpus/`: per movie, the raw Torrentio response, cli_debrid's parse of it
  (`scraper/torrentio.py:parse_results`) and TMDB facts.
- `golden/`: per movie and Version, cli_debrid's own decisions: each
  release's PTT parse, size and bitrate; which releases were rejected and
  why; the ranked order with score breakdowns.

Regenerate (needs cli_debrid's Python deps):

    CLI_DEBRID=../cli_debrid TMDB_KEY=... python tools/golden/record_corpus.py testdata/rank/corpus
    CLI_DEBRID=../cli_debrid python tools/golden/golden.py testdata/rank

cli_debrid behaviour these files capture that looks like bugs (kept for
parity, to be fixed in cli_debrid): titles shorter than 5 characters
need similarity 1.0 but correct releases score 0.97, so Up, Her, RRR and
1917 never match; WALL·E's middle dot defeats title matching.
