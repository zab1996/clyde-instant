package rank

import "testing"

func TestEpisodePick(t *testing.T) {
	titles := map[string]float64{
		"Breaking.Bad.S02E03.1080p.BluRay.x264-ROVERS":        2.1,
		"Breaking.Bad.S02.1080p.BluRay.x264-ROVERS":           25,
		"Breaking Bad Complete Series 1080p BluRay x264":      150,
		"Breaking.Bad.S02E04.1080p.BluRay.x264-ROVERS":        2.1,
		"Breaking.Bad.S01.1080p.BluRay.x264-ROVERS":           18,
		"Breaking.Bad.S02E02-E03.1080p.WEB-DL.DD5.1.H264-FGT": 4,
	}
	var cands []*Candidate
	for title, gb := range titles {
		cands = append(cands, &Candidate{Release: &Release{Title: title, Source: "test"}, RawSizeGB: gb, ScraperType: "Torrentio"})
	}
	q := FilterQuery{Title: "Breaking Bad", Year: 2008, Runtime: 47,
		Episode: &EpisodeTarget{Season: 2, Episode: 3, SeasonCounts: map[int]int{1: 7, 2: 13, 3: 13, 4: 13, 5: 16}}}
	v := Version{"max_resolution": "1080p", "resolution_wanted": "<="}
	got := Pick(cands, q, v, Settings{FilterTrash: true, ExactTitlePasses: true}, "", "")
	kept := map[string]*Candidate{}
	for _, c := range got {
		kept[c.Title] = c
	}
	for _, want := range []string{"Breaking.Bad.S02E03.1080p.BluRay.x264-ROVERS", "Breaking.Bad.S02.1080p.BluRay.x264-ROVERS",
		"Breaking Bad Complete Series 1080p BluRay x264", "Breaking.Bad.S02E02-E03.1080p.WEB-DL.DD5.1.H264-FGT"} {
		if kept[want] == nil {
			t.Errorf("dropped %s", want)
		}
	}
	for _, c := range cands {
		if (c.Title == "Breaking.Bad.S02E04.1080p.BluRay.x264-ROVERS" || c.Title == "Breaking.Bad.S01.1080p.BluRay.x264-ROVERS") && c.Reason == "" {
			t.Errorf("kept wrong episode/season %s", c.Title)
		}
	}
	if len(got) == 0 || got[0].Title != "Breaking.Bad.S02E03.1080p.BluRay.x264-ROVERS" {
		t.Errorf("best = %v", got)
	}
	if p := kept["Breaking.Bad.S02.1080p.BluRay.x264-ROVERS"]; p != nil && (!p.Pack || p.NumItems != 13 || p.SizeGB != 1.92) {
		t.Errorf("season pack: pack=%v items=%d size=%v", p.Pack, p.NumItems, p.SizeGB)
	}

	// Torrentio pointing inside a pack reports the episode file's size.
	c := &Candidate{Release: &Release{Title: "Breaking.Bad.S02.1080p.BluRay.x264-ROVERS", Source: "test"}, RawSizeGB: 1.9,
		ScraperType: "Torrentio", SizePerFile: true}
	Pick([]*Candidate{c}, q, v, Settings{FilterTrash: true, ExactTitlePasses: true}, "", "")
	if c.Reason != "" || c.SizeGB != 1.9 {
		t.Errorf("per-file pack size: %v (%s)", c.SizeGB, c.Reason)
	}
}

func TestAnimeEpisodePick(t *testing.T) {
	mk := func(title, file string, gb float64, perFile bool) *Candidate {
		return &Candidate{Release: &Release{Title: title, Source: "test"}, RawSizeGB: gb, ScraperType: "Torrentio",
			File: file, SizePerFile: perFile}
	}
	cands := []*Candidate{
		mk("[AEOG] Dragon Ball (Complete) (1080p) (Dual Audio)", "[AEOG][1080p] Dragon Ball - 001 [BD HEVC 10bit Dual Audio AC3][4E20879E].mkv", 1.33, true),
		mk("[Group] Dragon Ball - 001 [1080p]", "", 1.2, false),
		mk("Dragon Ball (1986) (SERIE COMPLETA) [BDRemux 1080p AVC Multiaudio DTS-HD MA 2.0 Subs][HDO]", "", 5.83, true),
		mk("[F-R] Dragon Ball 001-153 (BD 1080p)", "", 180, false),
		mk("[Group] Dragon Ball - 002 [1080p]", "", 1.2, false),
	}
	q := FilterQuery{Title: "Dragon Ball", Year: 1986, Runtime: 24,
		Episode: &EpisodeTarget{Season: 1, Episode: 1, SeasonCounts: map[int]int{1: 153}, Anime: true, Absolute: 1}}
	v := Version{"max_resolution": "1080p", "resolution_wanted": "<="}
	got := Pick(cands, q, v, Settings{FilterTrash: true, ExactTitlePasses: true}, "", "")
	kept := map[string]bool{}
	for _, c := range got {
		kept[c.Title] = true
	}
	for _, c := range cands[:4] {
		if !kept[c.Title] {
			t.Errorf("dropped %s: %s", c.Title, c.Reason)
		}
	}
	if kept[cands[4].Title] {
		t.Error("kept episode 002")
	}
	if !cands[0].FileMatch || cands[0].Pack {
		t.Errorf("file inside pack not matched: match=%v pack=%v", cands[0].FileMatch, cands[0].Pack)
	}
}
