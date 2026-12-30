package lang

import "testing"

func TestTagAndName(t *testing.T) {
	for code, want := range map[string][2]string{"eng": {"en", "English"}, "fre": {"fr", "French"}, "fra": {"fr", "French"},
		"pt-BR": {"pt", "Portuguese"}, "nob": {"no", "Norwegian"}, "kan": {"kn", "Kannada"}, "fil": {"fil", "Filipino"},
		"mon": {"mn", "Mongolian"}, "": {"", ""}, "und": {"", ""}, "qqqq": {"", ""}} {
		if tag, name := Tag(code), Name(code); tag != want[0] || name != want[1] {
			t.Errorf("%q: %q %q, want %v", code, tag, name, want)
		}
	}
}

func TestInTitle(t *testing.T) {
	for title, want := range map[string]string{
		"English": "eng", "English SDH": "eng", "ENG": "eng", "Español (Latinoamérica)": "spa", "Français [Forced]": "fre",
		"Brazilian Portuguese": "por", "Русский": "rus", "العربية": "ara", "日本語": "jpn", "हिन्दी": "hin",
		"": "", "SDH": "", "Signs & Songs": "", "Commentary by Director": "", "English / French": "", "Stereo": "", "Forced": "",
	} {
		l, ok := InTitle(title)
		if l.Code2 != want || ok != (want != "") {
			t.Errorf("%q: %q, want %q", title, l.Code2, want)
		}
	}
}
