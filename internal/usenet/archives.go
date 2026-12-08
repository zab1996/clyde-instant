package usenet

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/javi11/rardecode/v2"
	"github.com/javi11/sevenzip"

	"github.com/zab1996/clyde-instant/internal/epmatch"
)

// Archives are opened from volumes: the files of the post, or, for an
// archive inside an archive, the outer archive's members. Only stored
// members stream; password-protected ones are decrypted as they are read.

// volume is one volume of an archive set.
type volume struct {
	name string
	r    io.ReaderAt
	size int64
}

// maxDepth is how many archives may be nested: a RAR or 7z set inside the
// outer one, as some posters wrap their uploads.
const maxDepth = 1

type opener func(ctx context.Context, vols []volume, password string, t Target, depth int) (*Media, error)

// pickVideo is the index of the main video among names (the episode's, for
// an archive holding a season), or -1.
func pickVideo(names []string, sizes []int64, t Target) int {
	var vids []int
	for i, n := range names {
		if epmatch.IsVideo(n) && !strings.Contains(strings.ToLower(path.Base(n)), "sample") {
			vids = append(vids, i)
		}
	}
	if t.episode() && len(vids) > 1 {
		var named []int
		for _, i := range vids {
			if t.is(names[i]) {
				named = append(named, i)
			}
		}
		vids = named
	}
	pick := -1
	for _, i := range vids {
		if pick < 0 || sizes[i] > sizes[pick] {
			pick = i
		}
	}
	return pick
}

// openInner opens the biggest RAR or 7z set among an archive's members.
func openInner(ctx context.Context, members []volume, password string, t Target, depth int) (*Media, error) {
	if depth >= maxDepth {
		return nil, fmt.Errorf("%w: no video inside the archive", ErrUnsupported)
	}
	files := make([]File, len(members))
	byName := map[string]volume{}
	for i, m := range members {
		files[i] = File{Name: m.name, Segments: []Segment{{Bytes: m.size}}}
		byName[m.name] = m
	}
	var rars []File
	for _, f := range files {
		if isRAR(f.Name) {
			rars = append(rars, f)
		}
	}
	set, open := biggestRARSet(rars, t), opener(openRAR)
	var rarBytes, sevenBytes int64
	for _, f := range set {
		rarBytes += f.Bytes()
	}
	set7z := biggest7zSet(files, t)
	for _, f := range set7z {
		sevenBytes += f.Bytes()
	}
	if len(set) == 0 || rarBytes < sevenBytes {
		set, open = set7z, open7z
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("%w: no video inside the archive", ErrUnsupported)
	}
	vols := make([]volume, len(set))
	for i, f := range set {
		vols[i] = byName[f.Name]
	}
	return open(ctx, vols, password, t, depth+1)
}

// ---- RAR ----

func openRAR(ctx context.Context, vols []volume, password string, t Target, depth int) (*Media, error) {
	fsys := volumeFS{}
	for _, v := range vols {
		fsys[path.Base(v.name)] = v
	}
	opts := []rardecode.Option{rardecode.FileSystem(fsys), rardecode.SkipCheck}
	if len(vols) > 1 {
		// Every volume's headers at once, not one volume after another:
		// each read is a Usenet fetch.
		opts = append(opts, rardecode.ParallelRead(true), rardecode.MaxConcurrentVolumes(16))
	}
	if password != "" {
		opts = append(opts, rardecode.Password(password))
	}
	infos, err := rardecode.ListArchiveInfo(path.Base(vols[0].name), opts...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if password == "" && strings.Contains(strings.ToLower(err.Error()), "password") {
			return nil, fmt.Errorf("%w: encrypted RAR and no password in the NZB", ErrUnsupported)
		}
		return nil, fmt.Errorf("rar: %w", err)
	}
	names, sizes := make([]string, len(infos)), make([]int64, len(infos))
	for i, fi := range infos {
		names[i], sizes[i] = fi.Name, fi.TotalUnpackedSize
	}
	if i := pickVideo(names, sizes, t); i >= 0 {
		r, err := rarMember(infos[i], fsys, password)
		if err != nil {
			return nil, err
		}
		return &Media{Name: path.Base(infos[i].Name), Size: infos[i].TotalUnpackedSize, ReaderAt: r}, nil
	}
	// No video: maybe an archive inside.
	var members []volume
	for _, fi := range infos {
		if base := path.Base(fi.Name); isRAR(base) || is7z(base) {
			if r, err := rarMember(fi, fsys, password); err == nil {
				members = append(members, volume{name: base, r: r, size: fi.TotalUnpackedSize})
			}
		}
	}
	return openInner(ctx, members, password, t, depth)
}

// rarMember reads a stored member across its volumes, decrypting it when
// it is password-protected (one AES-CBC stream over every part, padded to
// whole blocks: AES-256 for RAR5, AES-128 for RAR 2.9/4).
func rarMember(fi rardecode.ArchiveFileInfo, fsys volumeFS, password string) (io.ReaderAt, error) {
	switch {
	case !fi.AllStored:
		return nil, fmt.Errorf("%w: compressed archive (%s)", ErrUnsupported, fi.CompressionMethod)
	case fi.AnyEncrypted && password == "":
		return nil, fmt.Errorf("%w: encrypted RAR and no password in the NZB", ErrUnsupported)
	case len(fi.Parts) == 0:
		return nil, fmt.Errorf("rar: %s has no data", fi.Name)
	}
	mr := &multiReader{}
	for _, p := range fi.Parts {
		v, ok := fsys.find(p.Path)
		if !ok {
			return nil, fmt.Errorf("rar: volume %s not in the post", p.Path)
		}
		mr.add(v.r, p.DataOffset, p.PackedSize)
	}
	if !fi.AnyEncrypted {
		if mr.size != fi.TotalUnpackedSize {
			return nil, fmt.Errorf("rar: parts add up to %d bytes, file is %d", mr.size, fi.TotalUnpackedSize)
		}
		return mr, nil
	}
	first := fi.Parts[0]
	if mr.size != roundBlock(fi.TotalUnpackedSize) {
		return nil, fmt.Errorf("rar: encrypted parts add up to %d bytes, want %d", mr.size, roundBlock(fi.TotalUnpackedSize))
	}
	return newDecrypted(mr, first.AesKey, first.AesIV, 0, fi.TotalUnpackedSize, mr.size)
}

// volumeFS lets rardecode open volumes by name; reads go to Usenet, so
// listing the archive only fetches the articles holding headers.
type volumeFS map[string]volume

func (v volumeFS) find(name string) (volume, bool) {
	if vol, ok := v[path.Base(name)]; ok {
		return vol, true
	}
	// Volume names can differ in case from what rardecode derives.
	for k, vol := range v {
		if strings.EqualFold(k, path.Base(name)) {
			return vol, true
		}
	}
	return volume{}, false
}

func (v volumeFS) Open(name string) (fs.File, error) {
	vol, ok := v.find(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &volFile{v: vol, r: io.NewSectionReader(vol.r, 0, vol.size)}, nil
}

type volFile struct {
	v volume
	r *io.SectionReader
}

func (f *volFile) Read(p []byte) (int, error)                { return f.r.Read(p) }
func (f *volFile) ReadAt(p []byte, off int64) (int, error)   { return f.r.ReadAt(p, off) }
func (f *volFile) Seek(off int64, whence int) (int64, error) { return f.r.Seek(off, whence) }
func (f *volFile) Close() error                              { return nil }
func (f *volFile) Stat() (fs.FileInfo, error)                { return volInfo{f.v}, nil }

type volInfo struct{ v volume }

func (i volInfo) Name() string       { return path.Base(i.v.name) }
func (i volInfo) Size() int64        { return i.v.size }
func (i volInfo) Mode() fs.FileMode  { return 0o444 }
func (i volInfo) ModTime() time.Time { return time.Time{} }
func (i volInfo) IsDir() bool        { return false }
func (i volInfo) Sys() any           { return nil }

// ---- 7z ----

// open7z opens a 7z set: a plain byte split of one archive, joined in order.
func open7z(ctx context.Context, vols []volume, password string, t Target, depth int) (*Media, error) {
	cat := &multiReader{}
	for _, v := range vols {
		cat.add(v.r, 0, v.size)
	}
	r, err := sevenzip.NewReaderWithPassword(&ctxReader{ctx: ctx, r: cat}, cat.size, password)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if headersEncrypted(cat) {
			if password == "" {
				return nil, fmt.Errorf("%w: 7z with encrypted headers and no password in the NZB", ErrUnsupported)
			}
			return nil, fmt.Errorf("%w: the NZB's password does not open the 7z", ErrUnsupported)
		}
		return nil, fmt.Errorf("7z: %w", err)
	}
	infos, err := r.ListFilesWithOffsets()
	if err != nil {
		return nil, fmt.Errorf("7z listing: %w", err)
	}
	// Where each folder's (encrypted) stream starts: its first file's offset.
	folderStart := map[int]int64{}
	for _, fi := range infos {
		if st, ok := folderStart[fi.FolderIndex]; !ok || fi.Offset < st {
			folderStart[fi.FolderIndex] = fi.Offset
		}
	}
	member := func(fi sevenzip.FileInfo) (io.ReaderAt, error) {
		size := int64(fi.Size)
		switch {
		case fi.Compressed:
			return nil, fmt.Errorf("%w: compressed 7z", ErrUnsupported)
		case fi.Encrypted && password == "":
			return nil, fmt.Errorf("%w: encrypted 7z and no password in the NZB", ErrUnsupported)
		case fi.Encrypted:
			start := folderStart[fi.FolderIndex]
			skip := fi.Offset - start
			n := roundBlock(skip + size)
			if start < 0 || start+n > cat.size || (fi.PackedSize > 0 && n > int64(fi.PackedSize)) {
				return nil, fmt.Errorf("7z: %s lies past the end of its volumes", fi.Name)
			}
			return newDecrypted(io.NewSectionReader(cat, start, n), sevenZipKey(password, fi.AESSalt, fi.KDFIterations), fi.AESIV, skip, size, n)
		case fi.Offset < 0 || fi.Offset+size > cat.size:
			return nil, fmt.Errorf("7z: %s lies past the end of its volumes", fi.Name)
		}
		return io.NewSectionReader(cat, fi.Offset, size), nil
	}
	var names []string
	var sizes []int64
	var files []sevenzip.FileInfo
	for _, fi := range infos {
		if !strings.HasSuffix(fi.Name, "/") {
			names, sizes, files = append(names, fi.Name), append(sizes, int64(fi.Size)), append(files, fi)
		}
	}
	if i := pickVideo(names, sizes, t); i >= 0 {
		rd, err := member(files[i])
		if err != nil {
			return nil, err
		}
		return &Media{Name: path.Base(files[i].Name), Size: sizes[i], ReaderAt: rd}, nil
	}
	var members []volume
	for i, fi := range files {
		if base := path.Base(fi.Name); isRAR(base) || is7z(base) {
			if rd, err := member(fi); err == nil {
				members = append(members, volume{name: base, r: rd, size: sizes[i]})
			}
		}
	}
	sort.Slice(members, func(a, b int) bool { return members[a].name < members[b].name })
	return openInner(ctx, members, password, t, depth)
}
