// Command clyde-instant-resolve resolves one movie end to end (Torrentio, the
// cli_debrid ranking port, debrid cache) and prints what it would play. It
// adds the chosen torrent to the debrid account, as playing would.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

func main() {
	dataDir := flag.String("data", "data", "data folder of the server: its keys (config.json) and Versions are used")
	version := flag.String("version", "1080p", "Version name")
	tmdbID := flag.Int("tmdb", 0, "TMDB movie id")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	var cfg config.Config
	mustJSON(filepath.Join(*dataDir, "config.json"), &cfg)
	var versions map[string]rank.Version
	mustJSON(filepath.Join(*dataDir, "versions.json"), &versions)
	v, ok := versions[*version]
	if !ok {
		fail("unknown version %q", *version)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m, err := tmdb.New(cfg.Keys["tmdb"]).Movie(ctx, *tmdbID)
	if err != nil {
		fail("tmdb: %v", err)
	}
	var providers []debrid.Provider
	if k := cfg.Keys["torbox"]; k != "" {
		providers = append(providers, debrid.NewTorboxClient(k))
	}
	if k := cfg.Keys["realdebrid"]; k != "" {
		providers = append(providers, debrid.NewRealDebridClient(k))
	}
	r := resolve.New(scrape.NewTorrentio(), providers, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	start := time.Now()
	res, err := r.Resolve(ctx, resolve.Movie{IMDbID: m.IMDbID, Title: m.Title, Year: m.Year(), Runtime: m.Runtime,
		Genres: m.GenreNames(), OriginalLanguage: m.OriginalLanguage}, *version, v)
	if recs := r.Records(); len(recs) > 0 {
		counts := map[string]int{}
		example := map[string]string{}
		for _, rj := range recs[0].Rejected {
			k := rj.Reason
			if i := strings.IndexAny(k, "(:"); i > 0 {
				k = strings.TrimSpace(k[:i])
			}
			counts[k]++
			if example[k] == "" {
				example[k] = rj.Title + "  —  " + rj.Reason
			}
		}
		fmt.Printf("%d found, %d kept; rejected:\n", recs[0].Scraped, len(recs[0].Ranked))
		for k, n := range counts {
			fmt.Printf("  %4d  %s\n        e.g. %s\n", n, k, example[k])
		}
	}
	if err != nil {
		fail("resolve %s (%d): %v", m.Title, m.Year(), err)
	}
	fmt.Printf("%s (%d) [%s] in %s\n  release:  %s\n  provider: %s\n  file:     %s (%s)\n  score:    %.2f\n",
		m.Title, m.Year(), *version, time.Since(start).Round(time.Millisecond), res.Release, res.Provider,
		res.Filename, strconv.FormatFloat(float64(res.Size)/(1<<30), 'f', 2, 64)+" GB", res.Score)
}

func mustJSON(path string, v any) {
	if err := fsutil.ReadJSON(path, v); err != nil {
		fail("%s: %v", path, err)
	}
}

func fail(f string, a ...any) {
	fmt.Fprintf(os.Stderr, f+"\n", a...)
	os.Exit(1)
}
