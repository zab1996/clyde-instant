package subtitles

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// The site's markup, trimmed to what the provider reads.
const (
	tvsSearch = `<ul><li><div><a href="/tvshow-133.html">Breaking Bad (2008-2013)</a></div></li>
<li><div><a href="/tvshow-900.html">Breaking In (2011-2012)</a></div></li></ul>`
	tvsSeason = `<table id="table5"><tr align="middle"><td>1x01</td> <td align=left><a href="episode-8080.html"><b>Pilot</b></a></td></tr>
<tr align="middle"><td>1x02</td> <td align=left style="padding: 0 4px;"><a href="episode-8081.html"><b>Cat's in the Bag</b></a></td></tr></table>`
	tvsEpisode = `<a href="/subtitle-51295.html"><div title="Download English subtitles" class="subtitlen" >
 <div style="float:right"><span style="color:black"><span style="color:red">7</span>/<span style="color:green">29</span></span></div>
 <h5 style="width:600px;"><img src="images/flags/en.gif" alt="" border=0>Breaking Bad 1x02 (DVDRip.ORPHEUS)</h5>
 <p title="rip"> DVDRip</p></div></a>
<a href="/subtitle-60001.html"><div class="subtitlen" ><h5><img src="images/flags/fr.gif">Breaking Bad 1x02 (HDTV.LOL)</h5></div></a>`
	tvsDownload = `<script type="text/javascript">var s1= 'fil'
var s2= 'es/B'
var s3= 're'
var s4= 'aking Bad_1x02_DVDRip.ORPHEUS.en.zip'
document.location = s1+s2+s3+s4;</script>`
)

func TestTVsubtitles(t *testing.T) {
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	f, _ := zw.Create("Breaking Bad - 1x02.en.srt")
	f.Write([]byte(srt))
	zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search2.php":
			r.ParseForm()
			if r.Form.Get("qs") != "Breaking Bad" {
				t.Errorf("search for %q", r.Form.Get("qs"))
			}
			w.Write([]byte(tvsSearch))
		case "/tvshow-133-1.html":
			w.Write([]byte(tvsSeason))
		case "/episode-8081.html":
			w.Write([]byte(tvsEpisode))
		case "/download-51295.html":
			w.Write([]byte(tvsDownload))
		case "/files/Breaking Bad_1x02_DVDRip.ORPHEUS.en.zip":
			w.Write(zipped.Bytes())
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := &TVsubtitles{Base: srv.URL}
	en, _ := lang.Find("en")
	cs, err := p.Search(context.Background(), Query{Title: "Breaking Bad", Year: 2008, Season: 1, Episode: 2}, en)
	if err != nil || len(cs) != 1 {
		t.Fatalf("got %+v, %v (want the English one only)", cs, err)
	}
	if cs[0].Release != "DVDRip.ORPHEUS" || cs[0].Downloads != 29 {
		t.Fatalf("parsed %+v", cs[0])
	}
	raw, err := cs[0].fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out, err := normalize(raw, "en", 1, 2)
	if err != nil || !strings.Contains(string(out), "Café") {
		t.Fatalf("normalize: %q %v", out, err)
	}
	// Movies and unknown shows ask nothing.
	if cs, _ := p.Search(context.Background(), Query{Title: "Breaking Bad", Year: 2008}, en); cs != nil {
		t.Error("movies are not on TVsubtitles")
	}
}
