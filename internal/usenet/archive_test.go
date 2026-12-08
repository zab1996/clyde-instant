package usenet

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zab1996/clyde-instant/internal/usenet/rartest"
)

const artSize = 20_000 // over 16 KiB, so a first article holds the PAR2 hash range

// posted is one file of a test post: its name in the NZB subject and in
// its yEnc header.
type posted struct {
	subject, yenc string
	data          []byte
}

// post puts files on a fake server and returns it with their NZB.
func post(files []posted, password string) (*fakeSource, *NZB) {
	src := &fakeSource{arts: map[string]*Article{}, missing: map[string]bool{}}
	nzb := &NZB{Password: password}
	for fi, f := range files {
		var segs []Segment
		for off, i := 0, 0; off < len(f.data) || i == 0; i++ {
			n := min(artSize, len(f.data)-off)
			id := fmt.Sprintf("f%d-%d@test", fi, i)
			src.arts[id] = &Article{Data: f.data[off : off+n], FileSize: int64(len(f.data)), Begin: int64(off), Name: f.yenc}
			segs = append(segs, Segment{Number: i + 1, Bytes: int64(n), ID: id})
			off += n
		}
		nzb.Files = append(nzb.Files, File{Subject: f.subject, Name: f.subject, Segments: segs})
	}
	return src, nzb
}

// readAll reads the media through ReadAt in uneven pieces.
func readAll(t *testing.T, m *Media) []byte {
	t.Helper()
	out := make([]byte, 0, m.Size)
	for off, step := int64(0), int64(7_777); off < m.Size; off += step {
		buf := make([]byte, min(step, m.Size-off))
		n, err := m.ReadAt(buf, off)
		if err != nil && !(errors.Is(err, io.EOF) && n == len(buf)) {
			t.Fatalf("read at %d: %v", off, err)
		}
		out = append(out, buf[:n]...)
	}
	return out
}

// sevenZip makes a 7z set with the 7z tool; args go before the names.
func sevenZip(t *testing.T, members map[string][]byte, args ...string) []posted {
	t.Helper()
	bin, err := exec.LookPath("7z")
	if err != nil {
		t.Skip("7z not installed")
	}
	dir := t.TempDir()
	var names []string
	for name, data := range members {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	cmd := exec.Command(bin, append(append([]string{"a", "-t7z", "set.7z"}, args...), names...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z: %v\n%s", err, out)
	}
	vols, _ := filepath.Glob(filepath.Join(dir, "set.7z*"))
	sort.Strings(vols)
	var out []posted
	for _, v := range vols {
		data, _ := os.ReadFile(v)
		out = append(out, posted{subject: filepath.Base(v), yenc: filepath.Base(v), data: data})
	}
	return out
}

func TestSevenZipSets(t *testing.T) {
	movie := randomData(300_003)
	members := map[string][]byte{"Movie.2026.1080p.mkv": movie, "movie.nfo": []byte("notes")}
	for _, tc := range []struct {
		what     string
		args     []string
		password string
		want     error // nil: plays
	}{
		{"stored, split", []string{"-mx=0", "-v64k"}, "", nil},
		{"stored, one volume", []string{"-mx=0"}, "", nil},
		{"encrypted, split", []string{"-mx=0", "-v64k", "-ppässword", "-mhe=off"}, "pässword", nil},
		{"encrypted headers, split", []string{"-mx=0", "-v64k", "-ppässword", "-mhe=on"}, "pässword", nil},
		{"encrypted, no password", []string{"-mx=0", "-v64k", "-ppässword", "-mhe=off"}, "", ErrUnsupported},
		{"encrypted headers, wrong password", []string{"-mx=0", "-ppässword", "-mhe=on"}, "nope", ErrUnsupported},
		{"compressed", []string{"-mx=5"}, "", ErrUnsupported},
	} {
		t.Run(tc.what, func(t *testing.T) {
			src, nzb := post(sevenZip(t, members, tc.args...), tc.password)
			m, err := Open(context.Background(), src, nzb, Target{})
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if m.Name != "Movie.2026.1080p.mkv" || m.Size != int64(len(movie)) {
				t.Fatalf("picked %s (%d)", m.Name, m.Size)
			}
			if !bytes.Equal(readAll(t, m), movie) {
				t.Error("streamed bytes differ from the original")
			}
			if err := m.Check(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestEncryptedRARStreams(t *testing.T) {
	movie := randomData(300_003)
	for _, tc := range []struct {
		name string
		v    int
		hdr  bool
	}{{"RAR5", rartest.RAR5, false}, {"RAR5 headers encrypted", rartest.RAR5, true}, {"RAR4", rartest.RAR4, false}} {
		t.Run(tc.name, func(t *testing.T) {
			vols := rartest.WriteOptions(tc.v, []rartest.Member{{Name: "Movie.2026.1080p.mkv", Data: movie}}, 64_000,
				rartest.Options{Password: "s3cr3t", EncryptHeaders: tc.hdr})
			if tc.v == rartest.RAR4 {
				extractsWith7z(t, vols, "s3cr3t", "Movie.2026.1080p.mkv", movie)
			}
			var files []posted
			for i, v := range vols {
				name := fmt.Sprintf("movie.part%02d.rar", i+1)
				files = append(files, posted{subject: name, yenc: name, data: v})
			}
			src, nzb := post(files, "s3cr3t")
			m, err := Open(context.Background(), src, nzb, Target{})
			if err != nil {
				t.Fatal(err)
			}
			if m.Size != int64(len(movie)) || !bytes.Equal(readAll(t, m), movie) {
				t.Error("streamed bytes differ from the original")
			}
			src, nzb = post(files, "")
			if _, err := Open(context.Background(), src, nzb, Target{}); !errors.Is(err, ErrUnsupported) {
				t.Errorf("without the password: %v", err)
			}
		})
	}
}

// par2Index builds a PAR2 index holding a file description per file.
func par2Index(files map[string][]byte) []byte {
	var out []byte
	i := 0
	for name, data := range files {
		head := data[:min(len(data), hashLen)]
		h := md5.Sum(head)
		body := make([]byte, 56)
		body[0] = byte(i + 1) // file id
		copy(body[32:48], h[:])
		binary.LittleEndian.PutUint64(body[48:56], uint64(len(data)))
		body = append(body, name...)
		for len(body)%4 != 0 {
			body = append(body, 0)
		}
		pkt := make([]byte, par2Header)
		copy(pkt, par2Magic)
		binary.LittleEndian.PutUint64(pkt[8:16], uint64(par2Header+len(body)))
		copy(pkt[48:64], par2FileDesc)
		out = append(out, append(pkt, body...)...)
		i++
	}
	return out
}

// Fully obfuscated: random names in the subject and in yEnc. The PAR2 index
// names them, so the split 7z opens in order.
func TestPAR2NamesObfuscatedPost(t *testing.T) {
	movie := randomData(200_001)
	vols := sevenZip(t, map[string][]byte{"Movie.2026.mkv": movie}, "-mx=0", "-v64k")
	byName := map[string][]byte{}
	var files []posted
	for i := len(vols) - 1; i >= 0; i-- { // posted out of order
		byName[vols[i].subject] = vols[i].data
		junk := fmt.Sprintf("x%08x", i*7919)
		files = append(files, posted{subject: junk, yenc: junk, data: vols[i].data})
	}
	files = append(files, posted{subject: "q1w2e3", yenc: "q1w2e3", data: par2Index(byName)})
	src, nzb := post(files, "")
	m, err := Open(context.Background(), src, nzb, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readAll(t, m), movie) {
		t.Error("streamed bytes differ from the original")
	}
}

// A post whose subjects already name a 7z set is opened without asking
// for every file's first article to learn names.
func TestNamedPostsAreNotRenamed(t *testing.T) {
	if !anyUseful([]File{{Name: "abc.7z.001"}, {Name: "abc.par2"}}) {
		t.Error("a named 7z set needs no lookup")
	}
	if anyUseful([]File{{Name: "a8f7d6e5c4b3"}, {Name: "abc.par2"}}) {
		t.Error("random names need a lookup")
	}
}

// A lone video with no name anywhere is known by its first bytes.
func TestUnnamedVideoByItsFirstBytes(t *testing.T) {
	mkv := append([]byte{0x1A, 0x45, 0xDF, 0xA3}, randomData(50_000)...)
	src, nzb := post([]posted{{subject: "zzz", yenc: "zzz", data: mkv}}, "")
	m, err := Open(context.Background(), src, nzb, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Size != int64(len(mkv)) {
		t.Errorf("size %d", m.Size)
	}
}

// extractsWith7z proves a written fixture is real: 7-Zip, an independent
// reader, must extract the member byte-exact with the password.
func extractsWith7z(t *testing.T, vols [][]byte, password, name string, want []byte) {
	t.Helper()
	bin, err := exec.LookPath("7z")
	if err != nil {
		t.Log("7z not installed: fixture not checked")
		return
	}
	dir := t.TempDir()
	for i, v := range vols {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("set.part%02d.rar", i+1)), v, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	cmd := exec.Command(bin, "x", "-y", "-p"+password, "-o"+out, filepath.Join(dir, "set.part01.rar"))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z cannot extract the fixture: %v\n%s", err, b)
	}
	got, err := os.ReadFile(filepath.Join(out, name))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("7z extracted something else (%v)", err)
	}
}

// Archives inside archives: the outer set holds the inner set's volumes.
func TestNestedArchives(t *testing.T) {
	movie := randomData(200_001)
	inner := rartest.Write(rartest.RAR5, []rartest.Member{{Name: "Movie.2026.mkv", Data: movie}}, 64_000)
	var innerMembers []rartest.Member
	innerFiles := map[string][]byte{}
	for i, v := range inner {
		name := fmt.Sprintf("inner.part%d.rar", i+1)
		innerMembers = append(innerMembers, rartest.Member{Name: name, Data: v})
		innerFiles[name] = v
	}
	rarVols := func(vols [][]byte, prefix string) []posted {
		var out []posted
		for i, v := range vols {
			name := fmt.Sprintf("%s.part%02d.rar", prefix, i+1)
			out = append(out, posted{subject: name, yenc: name, data: v})
		}
		return out
	}
	for _, tc := range []struct {
		what     string
		files    func(t *testing.T) []posted
		password string
	}{
		{"RAR in RAR", func(*testing.T) []posted {
			return rarVols(rartest.Write(rartest.RAR5, innerMembers, 90_000), "outer")
		}, ""},
		{"RAR in encrypted RAR", func(*testing.T) []posted {
			return rarVols(rartest.WriteOptions(rartest.RAR5, innerMembers, 90_000, rartest.Options{Password: "pw"}), "outer")
		}, "pw"},
		{"RAR in 7z", func(t *testing.T) []posted {
			return sevenZip(t, innerFiles, "-mx=0", "-v100k")
		}, ""},
	} {
		t.Run(tc.what, func(t *testing.T) {
			src, nzb := post(tc.files(t), tc.password)
			m, err := Open(context.Background(), src, nzb, Target{})
			if err != nil {
				t.Fatal(err)
			}
			if m.Name != "Movie.2026.mkv" || !bytes.Equal(readAll(t, m), movie) {
				t.Errorf("got %s, or bytes that differ", m.Name)
			}
		})
	}
}
