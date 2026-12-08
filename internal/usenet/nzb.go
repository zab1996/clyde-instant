// Package usenet streams releases straight from Usenet: it parses NZBs,
// fetches articles through a connection pool (main providers first, backfill
// accounts only for articles every main provider is missing) and exposes
// the main video, plain or inside a stored RAR set, as a seekable file.
package usenet

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

// NZB is a parsed .nzb: the files of a post, each a list of articles.
type NZB struct {
	Files    []File
	Password string // from <meta type="password">, for encrypted archives
}

type File struct {
	Subject  string
	Name     string // from the subject; may be obfuscated
	Segments []Segment
}

type Segment struct {
	Number int
	Bytes  int64 // encoded article size, as the NZB states it
	ID     string
}

// Bytes is the encoded size of the file's articles (a little more than
// the decoded size).
func (f File) Bytes() int64 {
	var n int64
	for _, s := range f.Segments {
		n += s.Bytes
	}
	return n
}

type xmlNZB struct {
	Head struct {
		Meta []struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"meta"`
	} `xml:"head"`
	Files []struct {
		Subject  string `xml:"subject,attr"`
		Segments []struct {
			Number int    `xml:"number,attr"`
			Bytes  int64  `xml:"bytes,attr"`
			ID     string `xml:",chardata"`
		} `xml:"segments>segment"`
	} `xml:"file"`
}

// ParseNZB reads an NZB document. Segments are put in number order with
// duplicates dropped; files without segments are skipped.
func ParseNZB(r io.Reader) (*NZB, error) {
	var x xmlNZB
	dec := xml.NewDecoder(r)
	dec.Strict = false
	dec.CharsetReader = charsetReader
	if err := dec.Decode(&x); err != nil {
		return nil, fmt.Errorf("nzb: %w", err)
	}
	out := &NZB{}
	for _, m := range x.Head.Meta {
		if strings.EqualFold(m.Type, "password") {
			out.Password = strings.TrimSpace(m.Value)
		}
	}
	for _, xf := range x.Files {
		f := File{Subject: xf.Subject, Name: nameFromSubject(xf.Subject)}
		seen := map[int]bool{}
		for _, s := range xf.Segments {
			id := strings.Trim(strings.TrimSpace(s.ID), "<>")
			if id == "" || seen[s.Number] {
				continue
			}
			seen[s.Number] = true
			f.Segments = append(f.Segments, Segment{Number: s.Number, Bytes: s.Bytes, ID: id})
		}
		if len(f.Segments) == 0 {
			continue
		}
		sort.Slice(f.Segments, func(i, j int) bool { return f.Segments[i].Number < f.Segments[j].Number })
		out.Files = append(out.Files, f)
	}
	if len(out.Files) == 0 {
		return nil, errors.New("nzb: no files")
	}
	return out, nil
}

var quotedName = regexp.MustCompile(`"([^"]+)"`)

// nameFromSubject finds the file name in a post subject: the quoted part
// (`[01/40] - "name.part01.rar" yEnc (1/200)`), else the word that looks
// like a file name.
func nameFromSubject(subject string) string {
	if m := quotedName.FindStringSubmatch(subject); m != nil {
		return path.Base(strings.TrimSpace(m[1]))
	}
	for _, w := range strings.Fields(subject) {
		w = strings.Trim(w, "[]()-")
		if ext := path.Ext(w); len(ext) >= 2 && len(ext) <= 5 && !strings.Contains(w, "/") {
			return w
		}
	}
	return strings.TrimSpace(subject)
}

// charsetReader reads the single-byte encodings some indexers declare
// (ISO-8859-1, Windows-1252, ASCII) as UTF-8. Release names are ASCII in
// practice, so Windows-1252's few extra characters are read as Latin-1.
func charsetReader(label string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "iso-8859-1", "iso8859-1", "latin1", "l1", "windows-1252", "cp1252", "us-ascii", "ascii":
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		out := make([]rune, len(b))
		for i, c := range b {
			out[i] = rune(c)
		}
		return strings.NewReader(string(out)), nil
	}
	return nil, fmt.Errorf("nzb: unsupported encoding %q", label)
}
