package compat

import (
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestClassOf(t *testing.T) {
	for _, tc := range []struct {
		product, platform string
		want              Class
	}{
		{"Plex Web", "Firefox", Browser}, {"Plex Web", "Chrome", Browser}, {"Plex for Windows", "Windows", Native},
		{"Plex HTPC", "Linux", Native}, {"Plex for Android (TV)", "Android", Native}, {"", "Safari", Browser},
	} {
		if got := ClassOf(tc.product, tc.platform); got != tc.want {
			t.Errorf("%s/%s = %q, want %q", tc.product, tc.platform, got, tc.want)
		}
	}
}

func TestNameAllows(t *testing.T) {
	for _, tc := range []struct {
		title string
		ok    bool
	}{
		{"The.Odyssey.2026.1080p.WEBRip.x264.AAC5.1-[YTS.MX]", true},
		{"Movie.2026.1080p.WEB-DL.DDP5.1.Atmos.H.264-FLUX", false},
		{"Movie.2026.2160p.WEB-DL.x265.10bit.HDR-GRP", false},
		{"Movie.2026.1080p.BluRay.DD5.1.x264-GRP", false},
		{"Spider.Man.Brand.New.Day.2026.1080p.BluRay.DD.5.1.x264-MegaPeer", false},
		{"Movie.2026.1080p.BluRay.DTS-HD.MA.5.1.x264-GRP", false},
		{"Movie.2026.1080p.WEB-DL.AAC2.0.H.264-GRP", true},
	} {
		if ok, why, _ := NameAllows(Browser, tc.title, "", false); ok != tc.ok {
			t.Errorf("%s: ok=%v (%s), want %v", tc.title, ok, why, tc.ok)
		}
	}
	if ok, _, _ := NameAllows(Native, "Movie.2160p.x265.TrueHD.Atmos", "", false); !ok {
		t.Error("native apps take anything")
	}
	_, _, yts := NameAllows(Browser, "Movie.2026.1080p.WEBRip.x264.AAC-[YTS.MX]", "", false)
	_, _, plain := NameAllows(Browser, "Movie.2026.1080p.WEB-DL.H.264-GRP", "", false)
	if yts <= plain {
		t.Error("YTS/AAC names should be tried first")
	}
}

func TestPlayable(t *testing.T) {
	ok := &catalog.MediaInfo{Container: "mp4", Streams: []catalog.Stream{{Type: 1, Codec: "h264", BitDepth: 8}, {Type: 2, Codec: "aac"}}}
	if p, why := Playable(Browser, ok, ok.Audio(), false); !p {
		t.Fatalf("mp4/h264/aac refused: %s", why)
	}
	mkv := &catalog.MediaInfo{Container: "mkv", Streams: ok.Streams}
	if p, _ := Playable(Browser, mkv, mkv.Audio(), false); !p {
		t.Error("an mkv with h264/aac plays in a browser once repackaged")
	}
	eac3 := &catalog.MediaInfo{Container: "mkv", Streams: []catalog.Stream{{Type: 1, Codec: "h264", BitDepth: 8}, {Type: 2, Codec: "eac3"}}}
	if p, _ := Playable(Browser, eac3, eac3.Audio(), false); p {
		t.Error("eac3 audio cannot play in a browser")
	}
	if p, _ := Playable(Native, eac3, eac3.Audio(), false); !p {
		t.Error("native apps play anything")
	}
}

func TestMP4FilesGoFirst(t *testing.T) {
	ok, _, mkv := NameAllows(Browser, "Spider-Man Brand New Day (2026) - 1080p - AAC - 12.7GB - HD", "Spider-Man.2026.1080p.AAC.mkv", false)
	if !ok {
		t.Error("an AAC mkv plays in a browser once repackaged")
	}
	ok, _, mp4 := NameAllows(Browser, "Movie 2026 1080p WEBRip AAC", "Movie.2026.1080p.WEBRip.x264.AAC.mp4", false)
	if !ok || mp4 <= mkv {
		t.Errorf("an mp4 file should go first: %v vs %v", mp4, mkv)
	}
}

// With the sound converted, only the video decides and nothing is preferred
// for its audio.
func TestConvertedAudio(t *testing.T) {
	if ok, why, bonus := NameAllows(Browser, "Movie.2026.1080p.BluRay.DTS-HD.MA.5.1.x264-GRP", "", true); !ok || bonus != 0 {
		t.Errorf("DTS refused (%s) or given a bonus (%v)", why, bonus)
	}
	if ok, _, _ := NameAllows(Browser, "Movie.2026.1080p.WEB-DL.DDP5.1.H.265-GRP", "", true); ok {
		t.Error("HEVC still cannot play")
	}
	mi := &catalog.MediaInfo{Streams: []catalog.Stream{{Type: 1, Codec: "h264", BitDepth: 8}, {Type: 2, Codec: "eac3"}}}
	if ok, _ := Playable(Browser, mi, mi.Audio(), true); !ok {
		t.Error("H.264 with Dolby sound should play")
	}
	mi.Streams[0].Codec = "hevc"
	if ok, _ := Playable(Browser, mi, mi.Audio(), true); ok {
		t.Error("HEVC still cannot play")
	}
}
