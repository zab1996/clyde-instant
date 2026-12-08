"""Unit vectors for the helpers rank_result_key/filter_results use:
normalize_title and fuzzywuzzy's ratio / token_sort_ratio / token_set_ratio,
computed by cli_debrid's own code over every corpus title.

  CLI_DEBRID=<cli_debrid checkout> python vectors.py <testdata/rank>
"""
import glob
import gzip
import json
import os
import sys

from golden import setup

EXTRA = [
    ("S.H.I.E.L.D. Agents", "Agents of SHIELD"), ("WALL·E", "Wall-E"), ("Amélie", "Amelie"),
    ("Pokémon²", "Pokemon 2"), ("Tom &amp; Jerry", "Tom & Jerry"), ("Marvel's", "Marvel&#039;s"),
    ("", "x"), ("same", "same"), ("Ünïcödé ñame", "unicode name"), ("a_b-c", "a b c"),
    ("Человек-паук", "Spider-Man"), ("千と千尋の神隠し", "Spirited Away"),
]


def main(data_dir):
    setup(data_dir)
    from fuzzywuzzy import fuzz
    from scraper.functions.similarity_checks import normalize_title

    pairs = list(EXTRA)
    for path in sorted(glob.glob(os.path.join(data_dir, "corpus", "*.json.gz"))):
        corpus = json.load(gzip.open(path, "rt"))
        q = corpus["query"]["title"]
        pairs += [(r.get("title", ""), q) for r in corpus["results"]]

    out = []
    for a, b in pairs:
        na, nb = normalize_title(a).lower(), normalize_title(b).lower()
        out.append({
            "a": a, "b": b, "norm_a": na, "norm_b": nb,
            "ratio": fuzz.ratio(a, b), "ratio_norm": fuzz.ratio(na, nb),
            "token_sort": fuzz.token_sort_ratio(a, b), "token_sort_norm": fuzz.token_sort_ratio(na, nb),
            "token_set": fuzz.token_set_ratio(a, b), "token_set_norm": fuzz.token_set_ratio(na, nb),
        })
    with gzip.open(os.path.join(data_dir, "vectors.json.gz"), "wt") as f:
        json.dump(out, f, ensure_ascii=False)
    print(f"{len(out)} vectors")


if __name__ == "__main__":
    sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
    main(sys.argv[1])
