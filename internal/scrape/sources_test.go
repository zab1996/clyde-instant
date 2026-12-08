package scrape

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStremioCometStreams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CONFIG/stream/series/tt0903747:1:2.json" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte(`{"streams":[
		 {"name":"[RD+] Comet 1080p","description":"📄 Breaking.Bad.S01.1080p.BluRay.x264-ROVERS\n💾 2.1 GB 👤 50 🔎 Comet|TorrentGalaxy","url":"http://comet/playback/0123456789ABCDEF0123456789ABCDEF01234567/3/x/","behaviorHints":{"filename":"Breaking.Bad.S01E02.mkv","bingeGroup":"comet|x|0123456789abcdef0123456789abcdef01234567"}},
		 {"name":"dupe","description":"📄 same","infoHash":"0123456789abcdef0123456789abcdef01234567","fileIdx":3},
		 {"name":"notice","description":"Comet is updating","url":"https://comet.feels.legal"}]}`))
	}))
	defer srv.Close()
	s := &Stremio{Instance: "Comet_1", Base: srv.URL + "/CONFIG/manifest.json", Type: "Comet"}
	rs, err := s.Search(context.Background(), Query{IMDbID: "tt0903747", Title: "Breaking Bad", Season: 1, Episode: 2})
	if err != nil || len(rs) != 1 {
		t.Fatalf("got %+v, %v (want one result: dupe and notice dropped)", rs, err)
	}
	r := rs[0]
	if r.InfoHash != "0123456789abcdef0123456789abcdef01234567" || r.FileIdx == nil || *r.FileIdx != 3 ||
		r.Title != "Breaking.Bad.S01.1080p.BluRay.x264-ROVERS" || r.SizeGB != 2.1 || r.Seeders != 50 || r.Source != "Comet_1 - TorrentGalaxy" {
		t.Fatalf("parsed %+v", r)
	}
}

func TestZileanAndJackett(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/dmm/filtered":
			if r.URL.Query().Get("Query") != "The Matrix" || r.URL.Query().Get("Year") != "1999" {
				t.Errorf("zilean query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`[{"raw_title":"The.Matrix.1999.1080p.BluRay.x264","size":"8589934592","info_hash":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}]`))
		case strings.HasPrefix(r.URL.Path, "/api/v2.0/indexers/all/results"):
			w.Write([]byte(`{"Results":[{"Title":"The Matrix 1999 2160p","Size":21474836480,"Seeders":9,"Tracker":"1337x","MagnetUri":"magnet:?xt=urn:btih:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB&dn=x"},
			  {"Title":"link only","Size":1,"Link":"http://jackett/dl/1.torrent"}]}`))
		}
	}))
	defer srv.Close()
	q := Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999}
	z, err := (&Zilean{Instance: "Zilean_1", URL: srv.URL}).Search(context.Background(), q)
	if err != nil || len(z) != 1 || z[0].SizeGB != 8 || z[0].InfoHash != strings.Repeat("a", 40) {
		t.Fatalf("zilean %+v %v", z, err)
	}
	j, err := (&Jackett{Instance: "Jackett_1", URL: srv.URL, APIKey: "k"}).Search(context.Background(), q)
	if err != nil || len(j) != 2 || j[0].InfoHash != strings.Repeat("b", 40) || j[0].SizeGB != 20 || j[0].Source != "Jackett_1 - 1337x" {
		t.Fatalf("jackett %+v %v", j, err)
	}
	if j[1].InfoHash != "" || j[1].TorrentURL != "http://jackett/dl/1.torrent" {
		t.Fatalf("a link-only result keeps its .torrent link for later: %+v", j[1])
	}
}

func TestFromConfigTorrentioURL(t *testing.T) {
	src := FromConfig("torrentio", "Torrentio_1", "https://torrentio.strem.fun/sort=qualitysize|realdebrid=KEY/manifest.json", "").(TorrentioSource)
	if src.BaseURL != "https://torrentio.strem.fun" || src.Opts != "sort=qualitysize|realdebrid=KEY" || src.Name() != "Torrentio_1" {
		t.Fatalf("got %s / %s / %s", src.BaseURL, src.Opts, src.Name())
	}
}

func TestHashFromTorrentURL(t *testing.T) {
	info := "d6:lengthi1024e4:name8:file.mkv12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaae"
	torrent := "d8:announce14:http://tracker4:info" + info + "e"
	want := fmt.Sprintf("%x", sha1.Sum([]byte(info)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file.torrent":
			w.Write([]byte(torrent))
		case "/magnet":
			http.Redirect(w, r, "magnet:?xt=urn:btih:CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC&dn=x", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	if h, err := HashFromTorrentURL(context.Background(), srv.URL+"/file.torrent"); err != nil || h != want {
		t.Fatalf(".torrent: %s %v, want %s", h, err, want)
	}
	if h, err := HashFromTorrentURL(context.Background(), srv.URL+"/magnet"); err != nil || h != strings.Repeat("c", 40) {
		t.Fatalf("redirect to magnet: %s %v", h, err)
	}
	if _, err := HashFromTorrentURL(context.Background(), srv.URL+"/missing"); err == nil {
		t.Fatal("a 404 is an error")
	}
}
