package usenet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/javi11/rardecode/v2"

	"github.com/zab1996/clyde-instant/internal/epmatch"
)

// ErrUnsupported marks a release Clyde Instant cannot stream yet (compressed
// or encrypted archives, 7z, no video). It is not damaged, just skipped.
var ErrUnsupported = errors.New("usenet: release format not supported")

var videoExts = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".ts": true,
	".m2ts": true, ".mov": true, ".wmv": true, ".webm": true, ".mpg": true}

var (
	rarPart = regexp.MustCompile(`(?i)^(.*)\.part(\d+)\.rar$`)
	rarOld  = regexp.MustCompile(`(?i)^(.*)\.(rar|r(\d{2,3}))$`)
)

func isVideo(name string) bool { return videoExts[strings.ToLower(path.Ext(name))] }

func isRAR(name string) bool { return rarPart.MatchString(name) || rarOld.MatchString(name) }

// looksUseful reports whether a subject-derived name says what the file is.
func looksUseful(name string) bool {
	return isVideo(name) || isRAR(name) || strings.HasSuffix(strings.ToLower(name), ".par2")
}

// Media is the playable file found in a release.
type Media struct {
	Name string
	Size int64
	io.ReaderAt
	// Check reads sample articles across the media; nil error means it plays.
	Check func(ctx context.Context) error
}

// Target is the episode wanted inside a pack; zero for a movie.
type Target struct{ Season, Episode, Absolute int }

func (t Target) is(name string) bool {
	return epmatch.Is(name, t.Season, t.Episode) || (t.Absolute > 0 && epmatch.IsAbsolute(name, t.Absolute))
}

func (t Target) episode() bool { return t.Season > 0 }

// Open finds the main video in an NZB: the largest video file, or the
// largest video inside the largest stored RAR set. For an episode, only
// files and RAR sets named for that episode count when the post has several.
func Open(ctx context.Context, src fetcher, nzb *NZB, t Target) (*Media, error) {
	files := nzb.Files
	if !anyUseful(files) {
		// Obfuscated subjects: the yEnc header of each file's first
		// article carries the real name.
		var err error
		if files, err = realNames(ctx, src, files); err != nil {
			return nil, err
		}
	}
	var videos, rars []File
	for _, f := range files {
		switch {
		case isVideo(f.Name):
			videos = append(videos, f)
		case isRAR(f.Name):
			rars = append(rars, f)
		}
	}
	if t.episode() {
		videos = onlyEpisode(videos, t)
	}
	sort.Slice(videos, func(i, j int) bool { return videos[i].Bytes() > videos[j].Bytes() })
	var rarBytes int64
	set := biggestRARSet(rars, t)
	for _, f := range set {
		rarBytes += f.Bytes()
	}
	// A loose video beats an archive unless the archive is clearly the
	// release (samples are often posted loose next to it).
	if len(videos) > 0 && videos[0].Bytes()*2 > rarBytes {
		v := videos[0]
		sf, err := OpenSegFile(ctx, src, v.Name, v.Segments)
		if err != nil {
			return nil, err
		}
		return &Media{Name: sf.Name, Size: sf.Size(), ReaderAt: sf,
			Check: func(ctx context.Context) error { return sf.Check(ctx, 6) }}, nil
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("%w: no video or RAR set", ErrUnsupported)
	}
	return openRAR(ctx, src, set, nzb.Password, t)
}

// onlyEpisode keeps the files named for the episode when there are several
// files; a lone file is the episode by definition (the search asked for it).
func onlyEpisode(files []File, t Target) []File {
	if len(files) <= 1 {
		return files
	}
	var out []File
	for _, f := range files {
		if t.is(f.Name) {
			out = append(out, f)
		}
	}
	return out
}

func anyUseful(files []File) bool {
	for _, f := range files {
		if isVideo(f.Name) || isRAR(f.Name) {
			return true
		}
	}
	return false
}

// realNames replaces each file's name with its yEnc name, fetching the
// first article of every file (they are needed to open them anyway).
func realNames(ctx context.Context, src fetcher, files []File) ([]File, error) {
	out := make([]File, len(files))
	copy(out, files)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	errs := make([]error, len(out))
	for i := range out {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			a, err := src.Fetch(ctx, out[i].Segments[0].ID, true)
			if err != nil {
				errs[i] = err
				return
			}
			if a.Name != "" {
				out[i].Name = path.Base(a.Name)
			}
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if errors.Is(err, ErrMissing) {
			return nil, err
		}
	}
	return out, nil
}

// rarVolume orders volumes: name.part01.rar, part02... or name.rar, .r00, .r01...
func rarVolume(name string) (base string, n int, ok bool) {
	if m := rarPart.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[2])
		return strings.ToLower(m[1]), n, true
	}
	if m := rarOld.FindStringSubmatch(name); m != nil {
		if strings.EqualFold(m[2], "rar") {
			return strings.ToLower(m[1]), -1, true
		}
		n, _ := strconv.Atoi(m[3])
		return strings.ToLower(m[1]), n, true
	}
	return "", 0, false
}

func biggestRARSet(rars []File, t Target) []File {
	sets := map[string][]File{}
	for _, f := range rars {
		if base, _, ok := rarVolume(f.Name); ok {
			sets[base] = append(sets[base], f)
		}
	}
	if t.episode() && len(sets) > 1 {
		// A pack posted as one RAR set per episode.
		for base := range sets {
			if !t.is(base) {
				delete(sets, base)
			}
		}
	}
	var best []File
	var bestBytes int64
	for _, set := range sets {
		var n int64
		for _, f := range set {
			n += f.Bytes()
		}
		if best == nil || n > bestBytes || (n == bestBytes && len(set) > len(best)) {
			best, bestBytes = set, n
		}
	}
	sort.Slice(best, func(i, j int) bool {
		_, a, _ := rarVolume(best[i].Name)
		_, b, _ := rarVolume(best[j].Name)
		return a < b
	})
	return best
}

func openRAR(ctx context.Context, src fetcher, set []File, password string, t Target) (*Media, error) {
	vols := make([]*SegFile, len(set))
	errs := make([]error, len(set))
	var wg sync.WaitGroup
	for i, f := range set {
		wg.Add(1)
		go func(i int, f File) {
			defer wg.Done()
			vols[i], errs[i] = OpenSegFile(ctx, src, f.Name, f.Segments)
		}(i, f)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	fsys := volumeFS{}
	for i, v := range vols {
		fsys[path.Base(set[i].Name)] = v
	}
	opts := []rardecode.Option{rardecode.FileSystem(fsys), rardecode.SkipCheck}
	if password != "" {
		opts = append(opts, rardecode.Password(password))
	}
	infos, err := rardecode.ListArchiveInfo(path.Base(set[0].Name), opts...)
	if err != nil {
		return nil, fmt.Errorf("rar: %w", err)
	}
	var pick *rardecode.ArchiveFileInfo
	var vids []int
	for i := range infos {
		if isVideo(infos[i].Name) {
			vids = append(vids, i)
		}
	}
	if t.episode() && len(vids) > 1 {
		// One archive holding a whole season.
		var named []int
		for _, i := range vids {
			if t.is(infos[i].Name) {
				named = append(named, i)
			}
		}
		vids = named
	}
	for _, i := range vids {
		if pick == nil || infos[i].TotalUnpackedSize > pick.TotalUnpackedSize {
			pick = &infos[i]
		}
	}
	switch {
	case pick == nil:
		return nil, fmt.Errorf("%w: no video inside the archive", ErrUnsupported)
	case pick.AnyEncrypted:
		return nil, fmt.Errorf("%w: encrypted archive", ErrUnsupported)
	case !pick.AllStored:
		return nil, fmt.Errorf("%w: compressed archive (%s)", ErrUnsupported, pick.CompressionMethod)
	}
	mr := &multiReader{}
	var used []*SegFile
	for _, p := range pick.Parts {
		v, ok := fsys[path.Base(p.Path)]
		if !ok {
			return nil, fmt.Errorf("rar: volume %s not in the NZB", p.Path)
		}
		mr.add(v, p.DataOffset, p.PackedSize)
		used = append(used, v)
	}
	if mr.size != pick.TotalUnpackedSize {
		return nil, fmt.Errorf("rar: parts add up to %d bytes, file is %d", mr.size, pick.TotalUnpackedSize)
	}
	return &Media{Name: path.Base(pick.Name), Size: mr.size, ReaderAt: mr, Check: func(ctx context.Context) error {
		// The first, a middle and the last volume, a few articles each.
		for _, i := range []int{0, len(used) / 2, len(used) - 1} {
			if err := used[i].Check(ctx, 2); err != nil {
				return err
			}
		}
		return nil
	}}, nil
}

// multiReader joins byte ranges of several volumes into one file.
type multiReader struct {
	parts []part
	size  int64
}

type part struct {
	r        io.ReaderAt
	off, len int64 // range inside r
	at       int64 // where it starts in the joined file
}

func (m *multiReader) add(r io.ReaderAt, off, n int64) {
	m.parts = append(m.parts, part{r: r, off: off, len: n, at: m.size})
	m.size += n
}

func (m *multiReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= m.size {
		return 0, io.EOF
	}
	i := sort.Search(len(m.parts), func(i int) bool { return m.parts[i].at+m.parts[i].len > off })
	n := 0
	for ; i < len(m.parts) && n < len(p); i++ {
		pt := m.parts[i]
		in := off + int64(n) - pt.at
		want := min(int64(len(p)-n), pt.len-in)
		got, err := pt.r.ReadAt(p[n:n+int(want)], pt.off+in)
		n += got
		if err != nil && !(errors.Is(err, io.EOF) && int64(got) == want) {
			return n, err
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// volumeFS lets rardecode open volumes by name; reads go to Usenet, so
// listing the archive only fetches the articles holding headers.
type volumeFS map[string]*SegFile

func (v volumeFS) Open(name string) (fs.File, error) {
	sf, ok := v[path.Base(name)]
	if !ok {
		// Volume names can differ in case from what rardecode derives.
		for k, f := range v {
			if strings.EqualFold(k, path.Base(name)) {
				sf, ok = f, true
				break
			}
		}
	}
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &volFile{sf: sf, r: io.NewSectionReader(sf, 0, sf.Size())}, nil
}

type volFile struct {
	sf *SegFile
	r  *io.SectionReader
}

func (f *volFile) Read(p []byte) (int, error)                { return f.r.Read(p) }
func (f *volFile) ReadAt(p []byte, off int64) (int, error)   { return f.r.ReadAt(p, off) }
func (f *volFile) Seek(off int64, whence int) (int64, error) { return f.r.Seek(off, whence) }
func (f *volFile) Close() error                              { return nil }
func (f *volFile) Stat() (fs.FileInfo, error)                { return volInfo{f.sf}, nil }

type volInfo struct{ sf *SegFile }

func (i volInfo) Name() string       { return path.Base(i.sf.Name) }
func (i volInfo) Size() int64        { return i.sf.Size() }
func (i volInfo) Mode() fs.FileMode  { return 0o444 }
func (i volInfo) ModTime() time.Time { return time.Time{} }
func (i volInfo) IsDir() bool        { return false }
func (i volInfo) Sys() any           { return nil }
