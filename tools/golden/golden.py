"""Generate golden ranking results: run cli_debrid's own movie pipeline
(dedupe, PTT parse, filter_results, rank_result_key, minimum score, final
sort) over every recorded corpus file for every Version, and write what it
decided. Clyde Instant's Go port must reproduce these files.

  CLI_DEBRID=<cli_debrid checkout> python golden.py <testdata/rank>

Reads <dir>/config.json (Scraping settings + the live Versions),
<dir>/presets.json and <dir>/corpus/*.json.gz; writes <dir>/golden/*.json.gz.
"""
import copy
import glob
import gzip
import json
import os
import shutil
import sys
import tempfile

# Fields of parsed_info the Go side relies on; written so parser parity can be
# checked separately from filter/rank parity.
PARSED_FIELDS = ["title", "year", "season", "episode", "resolution", "resolution_rank", "is_hdr", "languages", "dubbed",
                 "country", "trash", "season_episode_info", "documentary", "parenthesized_title",
                 "audio", "codec", "quality", "hdr", "bit_depth", "group", "edition", "extended"]


RANK_INPUTS = ["size", "bitrate", "scraper", "scraper_instance", "source", "scraper_priority",
               "media_country_code", "has_language_codes", "detected_language_codes",
               "language_code_mismatch_penalty", "language_code_missing_penalty",
               "language_code_unexpected_penalty", "is_anime", "genres"]


def setup(data_dir):
    sys.path.insert(0, os.environ["CLI_DEBRID"])
    tmp = tempfile.mkdtemp()
    shutil.copy(os.path.join(data_dir, "config.json"), os.path.join(tmp, "config.json"))
    for var in ("USER_CONFIG", "USER_LOGS", "USER_DB_CONTENT"):
        os.environ[var] = tmp
    os.environ["CLI_DEBRID_NO_BACKGROUND_WORKERS"] = "1"
    import database  # noqa: F401  imported first to avoid a debrid<->database import cycle


def corpus_size(n):
    """The scraper's size, before filter_results overwrote result['size']."""
    return n.get("_corpus_size")


def run(corpus, version_name, version_settings):
    from scraper.functions.deduplicate_results import deduplicate_results
    from scraper.functions.file_processing import batch_parse_torrent_info
    from scraper.functions.filter_results import filter_results
    from scraper.functions.rank_results import rank_result_key, _audio_languages
    from utilities.settings import get_setting

    q = corpus["query"]
    results = deduplicate_results(copy.deepcopy(corpus["results"]))
    parsed = batch_parse_torrent_info([r.get("title", "") for r in results], [r.get("size") for r in results])

    normalized, unparsable = [], []
    for r, p in zip(results, parsed):
        r["_corpus_size"] = r.get("size")
        if "parsing_error" in p or "invalid_parse" in p:
            unparsable.append(r.get("title", ""))
            continue
        n = dict(r)
        n["original_title"] = r.get("title", "")
        n["parsed_title"] = p.get("title", n["original_title"])
        n["resolution"] = p.get("resolution", "Unknown")
        n["parsed_info"] = p
        normalized.append(n)

    language = (version_settings.get("language_code") or "").split(",")
    langs = [l.strip().lower() for l in language if l.strip()]
    non_en = [l for l in langs if l != "en"]
    preferred_language = non_en[0] if non_en else (langs[0] if langs else None)

    kept, _ = filter_results(
        normalized, q["tmdb_id"], q["title"], q["year"], "movie", None, None, False,
        version_settings, q["runtime"], 1, {}, q["genres"], [],
        imdb_id=None, direct_api=None, preferred_language=preferred_language,
        translated_title=None, current_scrape_target_version=version_name)

    seen, passed = set(), []
    for r in kept:
        key = r.get("original_title", "")
        if key not in seen:
            seen.add(key)
            passed.append(r)
    original_language = q.get("original_language") if preferred_language else None
    for r in passed:
        r["media_country_code"] = r.get("media_country_code")

    def key(x):
        return rank_result_key(x, passed, q["title"], q["year"], None, None, False, "movie",
                               version_settings, preferred_language=preferred_language,
                               translated_title=None, original_language=original_language)

    order = get_setting("Scraping", "ultimate_sort_order")
    passed = sorted(passed, key=key)
    if order == "Size: large to small":
        passed = sorted(passed, key=lambda x: x.get("size", 0), reverse=True)
    elif order == "Size: small to large":
        passed = sorted(passed, key=lambda x: x.get("size", 0))
    min_score = get_setting("Scraping", "minimum_scrape_score", 0.0)
    if min_score != 0.0:
        passed = [r for r in passed if (r.get("score_breakdown", {}).get("total_score") or float("-inf")) >= min_score]

    kept_ids = {id(r) for r in kept}
    releases = [{
        "title": n["original_title"],
        "parsed": {k: n["parsed_info"].get(k) for k in PARSED_FIELDS if k in n["parsed_info"]},
        "size_gb": corpus_size(n),
        "source": n.get("source"),
        "scraper_type": n.get("scraper_type"),
        "protocol": n.get("protocol"),
        "additional_metadata": {k: v for k, v in (n.get("additional_metadata") or {}).items()
                                if k in ("filename", "bingeGroup")},
    } for n in normalized]
    return releases, {
        "version": version_name,
        "preferred_language": preferred_language,
        "unparsable": unparsable,
        # Rejected releases by index into "releases", with the reason.
        "rejected": {str(i): n.get("filter_reason") for i, n in enumerate(normalized) if id(n) not in kept_ids},
        "ranked": [{
            "title": r.get("original_title"),
            # Everything else rank_result_key reads from the result, as
            # filter_results left it.
            "inputs": {k: r.get(k) for k in RANK_INPUTS if k in r},
            # rank_result_key re-parses titles with subtitle tags; recorded so
            # the Go ranker can be checked before the Go parser is.
            "audio_languages": _audio_languages(r.get("original_title", ""), r.get("parsed_info", {}),
                                                [str(l).lower() for l in (r.get("parsed_info", {}).get("languages") or [])]),
            "additional_metadata": {k: v for k, v in (r.get("additional_metadata") or {}).items()
                                    if k in ("filename", "bingeGroup")},
            "total_score": r.get("score_breakdown", {}).get("total_score"),
            "breakdown": {k: v for k, v in r.get("score_breakdown", {}).items()
                          if isinstance(v, (int, float)) and not isinstance(v, bool)},
        } for r in passed],
    }


def query_language_codes(title):
    """filter_results' language-code detection for a title with no aliases:
    PTT's country of the title, mapped like filter_results maps it."""
    from scraper.functions.ptt_parser import parse_with_ptt
    country = parse_with_ptt(title).get("country")
    if not country:
        return []
    return [{"gb": "UK", "us": "US", "au": "AU", "ca": "CA", "nz": "NZ"}.get(country.lower(), country.upper())]


def main(data_dir):
    setup(data_dir)
    config = json.load(open(os.path.join(data_dir, "config.json")))
    versions = dict(config["Scraping"].get("versions", {}))
    for name, v in json.load(open(os.path.join(data_dir, "presets.json"))).items():
        versions[f"preset:{name}"] = v
    out_dir = os.path.join(data_dir, "golden")
    os.makedirs(out_dir, exist_ok=True)
    for path in sorted(glob.glob(os.path.join(data_dir, "corpus", "*.json.gz"))):
        corpus = json.load(gzip.open(path, "rt"))
        imdb = corpus["query"]["imdb_id"]
        releases, runs = None, []
        for n, v in versions.items():
            listed, decided = run(corpus, n, v)
            # Dedupe, parsing and sizes don't depend on the Version.
            releases = releases or listed
            runs.append(decided)
        doc = {"query": dict(corpus["query"], language_codes=query_language_codes(corpus["query"]["title"])),
               "releases": releases, "versions": runs}
        with gzip.open(os.path.join(out_dir, f"{imdb}.json.gz"), "wt") as f:
            json.dump(doc, f, indent=1, sort_keys=True, default=str)
        tops = {v["version"]: (v["ranked"][0]["title"][:50] if v["ranked"] else "-") for v in doc["versions"][:2]}
        print(f"{imdb} {corpus['query']['title']}: " + "; ".join(f"{k} -> {t}" for k, t in tops.items()))


if __name__ == "__main__":
    main(sys.argv[1])
