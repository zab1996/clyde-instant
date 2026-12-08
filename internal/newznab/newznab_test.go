package newznab

import (
	"fmt"
	"testing"
)

func TestParse(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/">
<channel>
 <item>
  <title>Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-FLUX</title>
  <link>https://ix.example/getnzb/abc.nzb&amp;i=1&amp;r=KEY</link>
  <pubDate>Tue, 14 May 2024 10:00:00 +0000</pubDate>
  <enclosure url="https://ix.example/getnzb/abc.nzb&amp;i=1&amp;r=KEY" length="1000" type="application/x-nzb"/>
  <newznab:attr name="size" value="8589934592"/>
  <newznab:attr name="grabs" value="42"/>
 </item>
 <item><title></title><link>x</link></item>
</channel></rss>`)
	rs, _, err := parse("Geek", body)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].Size != 8589934592 || rs[0].Grabs != 42 || rs[0].Indexer != "Geek" || rs[0].PubDate.Year() != 2024 {
		t.Errorf("results = %+v", rs)
	}
	if _, _, err := parse("Geek", []byte(`<error code="100" description="Incorrect user credentials"/>`)); err == nil {
		t.Error("error document accepted")
	}
}

func TestSeasonAnswerIsComplete(t *testing.T) {
	item := `<item><title>Show.S01E0%d.1080p</title><enclosure url="http://x/%d" length="1"/></item>`
	page := func(n, total int) []byte {
		b := `<rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>`
		if total >= 0 {
			b += fmt.Sprintf(`<newznab:response offset="0" total="%d"/>`, total)
		}
		for i := range n {
			b += fmt.Sprintf(item, i, i)
		}
		return []byte(b + `</channel></rss>`)
	}
	for _, tc := range []struct {
		n, total int
		complete bool
	}{{3, 3, true}, {3, 250, false}, {3, -1, false}, {0, 0, true}} {
		rs, total, err := parse("Geek", page(tc.n, tc.total))
		if err != nil || len(rs) != tc.n {
			t.Fatal(rs, err)
		}
		if got := total >= 0 && total <= len(rs); got != tc.complete {
			t.Errorf("%d of %d: complete = %v", tc.n, tc.total, got)
		}
	}
}
