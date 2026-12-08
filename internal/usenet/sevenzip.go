package usenet

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/javi11/sevenzip"

	"github.com/zab1996/clyde-instant/internal/epmatch"
)

// 7z sets: name.7z, or a plain byte split name.7z.001, .002, ... Members
// stored without compression stream like a RAR set's; password-protected
// ones are decrypted as they are read. Follows Clyde's built-in engine
// (internal/archive/sevenzip.go).

var sevenZipName = regexp.MustCompile(`(?i)^(.*)\.7z(?:\.(\d{3}))?$`)

var sevenZipSig = []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}

func is7z(name string) bool { return sevenZipName.MatchString(name) }

// sevenZipVolume is a volume's set and place in it (a lone .7z is 0).
func sevenZipVolume(name string) (base string, n int, ok bool) {
	m := sevenZipName.FindStringSubmatch(name)
	if m == nil {
		return "", 0, false
	}
	if m[2] != "" {
		n, _ = strconv.Atoi(m[2])
	}
	return strings.ToLower(m[1]), n, true
}

// biggest7zSet is the largest 7z set, in volume order; for an episode in a
// pack posted as one set per episode, the episode's.
func biggest7zSet(files []File, t Target) []File {
	sets := map[string][]File{}
	for _, f := range files {
		if base, _, ok := sevenZipVolume(f.Name); ok {
			sets[base] = append(sets[base], f)
		}
	}
	if t.episode() && len(sets) > 1 {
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
		if best == nil || n > bestBytes {
			best, bestBytes = set, n
		}
	}
	sort.Slice(best, func(i, j int) bool {
		_, a, _ := sevenZipVolume(best[i].Name)
		_, b, _ := sevenZipVolume(best[j].Name)
		return a < b
	})
	return best
}

func open7z(ctx context.Context, src fetcher, set []File, password string, t Target) (*Media, error) {
	vols, err := openVolumes(ctx, src, set)
	if err != nil {
		return nil, err
	}
	cat := &multiReader{}
	for _, v := range vols {
		cat.add(v, 0, v.Size())
	}
	r, err := sevenzip.NewReaderWithPassword(&ctxReader{ctx: ctx, r: cat}, cat.size, password)
	if err != nil {
		if headersEncrypted(cat) {
			if password == "" {
				return nil, fmt.Errorf("%w: 7z with encrypted headers and no password in the NZB", ErrUnsupported)
			}
			return nil, fmt.Errorf("%w: the NZB's password does not open the 7z", ErrUnsupported)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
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
	var vids []int
	for i, fi := range infos {
		if !strings.HasSuffix(fi.Name, "/") && epmatch.IsVideo(fi.Name) && !strings.Contains(strings.ToLower(fi.Name), "sample") {
			vids = append(vids, i)
		}
	}
	if t.episode() && len(vids) > 1 {
		var named []int
		for _, i := range vids {
			if t.is(infos[i].Name) {
				named = append(named, i)
			}
		}
		vids = named
	}
	pick := -1
	for _, i := range vids {
		if pick < 0 || infos[i].Size > infos[pick].Size {
			pick = i
		}
	}
	if pick < 0 {
		return nil, fmt.Errorf("%w: no video inside the 7z", ErrUnsupported)
	}
	fi := infos[pick]
	size := int64(fi.Size)
	var media io.ReaderAt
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
		d, err := newDecrypted(io.NewSectionReader(cat, start, n), sevenZipKey(password, fi.AESSalt, fi.KDFIterations), fi.AESIV, skip, size, n)
		if err != nil {
			return nil, err
		}
		media = d
	default:
		if fi.Offset < 0 || fi.Offset+size > cat.size {
			return nil, fmt.Errorf("7z: %s lies past the end of its volumes", fi.Name)
		}
		media = io.NewSectionReader(cat, fi.Offset, size)
	}
	return &Media{Name: path.Base(fi.Name), Size: size, ReaderAt: media, Check: sampleVolumes(vols)}, nil
}

// headersEncrypted reports whether a 7z's header is itself encrypted (7z
// -mhe): its encoded header then names the AES coder.
func headersEncrypted(r io.ReaderAt) bool {
	var sh [32]byte
	if _, err := r.ReadAt(sh[:], 0); err != nil && err != io.EOF {
		return false
	}
	off := int64(32) + int64(binary.LittleEndian.Uint64(sh[12:20]))
	n := binary.LittleEndian.Uint64(sh[20:28])
	if n == 0 || n > 1<<20 {
		return false
	}
	h := make([]byte, n)
	if _, err := r.ReadAt(h, off); err != nil && err != io.EOF {
		return false
	}
	// kEncodedHeader (0x17) with the AES coder id 06 F1 07 01.
	return h[0] == 0x17 && bytes.Contains(h, []byte{0x06, 0xf1, 0x07, 0x01})
}

// ctxReader stops a listing whose play was given up.
type ctxReader struct {
	ctx context.Context
	r   io.ReaderAt
}

func (c *ctxReader) ReadAt(p []byte, off int64) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.ReadAt(p, off)
}
