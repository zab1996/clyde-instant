"""Record a ranking corpus: raw Torrentio responses plus cli_debrid's own
parse of them, and TMDB facts the ranker uses, for a fixed list of movies.

Run with cli_debrid's dependencies on the path:
  CLI_DEBRID=<cli_debrid checkout> TMDB_KEY=<key> python record_corpus.py <out dir>

The output is test data for Clyde Instant's Go port; it holds no secrets.
"""
import gzip
import json
import os
import sys
import tempfile
import urllib.request

# A spread chosen to exercise the filters: short titles, remakes sharing a
# name, foreign originals, anime, punctuation, sequels, number titles, 4K/HDR.
MOVIES = [
    "tt0063350",  # Night of the Living Dead (1968); 1990 remake shares the name
    "tt1375666",  # Inception
    "tt6751668",  # Parasite (Korean original)
    "tt0245429",  # Spirited Away (Japanese anime film)
    "tt0211915",  # Amelie (French, accents)
    "tt0078748",  # Alien
    "tt0090605",  # Aliens
    "tt1049413",  # Up (two-letter title)
    "tt1798709",  # Her
    "tt0114369",  # Se7en
    "tt0910970",  # WALL-E (middle dot)
    "tt0133093",  # The Matrix
    "tt0499549",  # Avatar (2009), not The Way of Water
    "tt4633694",  # Spider-Man: Into the Spider-Verse
    "tt9603212",  # Mission: Impossible - Dead Reckoning Part One
    "tt8178634",  # RRR (Telugu)
    "tt6710474",  # Everything Everywhere All at Once
    "tt15398776", # Oppenheimer (4K/HDR/remux)
    "tt23289160", # Godzilla Minus One (Japanese)
    "tt8579674",  # 1917 (number title)
    "tt0077651",  # Halloween (1978)
    "tt1502407",  # Halloween (2018)
    "tt15239678", # Dune: Part Two
    "tt1856101",  # Blade Runner 2049
]


def tmdb(path, key):
    sep = "&" if "?" in path else "?"
    with urllib.request.urlopen(f"https://api.themoviedb.org/3{path}{sep}api_key={key}", timeout=20) as r:
        return json.load(r)


def main(out_dir):
    sys.path.insert(0, os.environ["CLI_DEBRID"])
    os.environ.setdefault("USER_CONFIG", tempfile.mkdtemp())
    os.environ.setdefault("USER_LOGS", tempfile.mkdtemp())
    os.environ.setdefault("USER_DB_CONTENT", tempfile.mkdtemp())
    os.environ.setdefault("CLI_DEBRID_NO_BACKGROUND_WORKERS", "1")
    import database  # noqa: F401  imported first to avoid a debrid<->database import cycle
    from scraper import torrentio

    key = os.environ["TMDB_KEY"]
    os.makedirs(out_dir, exist_ok=True)
    for imdb in MOVIES:
        found = tmdb(f"/find/{imdb}?external_source=imdb_id", key)["movie_results"]
        if not found:
            print(f"{imdb}: not on TMDB, skipped")
            continue
        m = tmdb(f"/movie/{found[0]['id']}", key)
        url = torrentio.construct_url(imdb, "movie")
        # torrentio.fetch_data needs the web app's request tracker; fetch the
        # same URL with the same User-Agent instead.
        req = urllib.request.Request(url, headers={"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"})
        with urllib.request.urlopen(req, timeout=30) as r:
            raw = json.load(r)
        streams = raw.get("streams", [])
        results = torrentio.parse_results(streams, "Torrentio")
        doc = {
            "query": {
                "imdb_id": imdb,
                "tmdb_id": str(m["id"]),
                "title": m["title"],
                "year": int((m.get("release_date") or "0000")[:4] or 0) or None,
                "runtime": m.get("runtime") or 100,
                "genres": [g["name"] for g in m.get("genres", [])],
                "original_language": m.get("original_language"),
                "media_country_code": (m.get("origin_country") or [None])[0],
            },
            "torrentio_url": url,
            "torrentio_raw": raw,
            "results": results,
        }
        path = os.path.join(out_dir, f"{imdb}.json.gz")
        with gzip.open(path, "wt") as f:
            json.dump(doc, f, indent=1, sort_keys=True, default=str)
        print(f"{imdb}: {m['title']} ({doc['query']['year']}): {len(results)} results")


if __name__ == "__main__":
    main(sys.argv[1])
