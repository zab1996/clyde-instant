package usenet

// PAR2 file descriptions name obfuscated uploads: each pairs a file's real
// name with the MD5 of its first 16 KiB and its length. Packet layout as in
// decypharr's pkg/usenet/parser/par2.go (MIT, Copyright (c) 2025 Mukhtar
// Akere; see NOTICE.md), by way of Clyde's built-in engine.

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
)

const (
	par2Magic    = "PAR2\x00PKT"
	par2FileDesc = "PAR 2.0\x00FileDesc"
	par2Header   = 64 // magic 8, length 8, packet MD5 16, set id 16, type 16
	hashLen      = 16 * 1024
)

type par2Desc struct {
	id      [16]byte
	hash16k [16]byte
	length  uint64
	name    string
}

// parsePAR2 returns the unique file descriptions anywhere in data (PAR2
// repeats them in every volume; junk between packets is skipped).
func parsePAR2(data []byte) []par2Desc {
	var out []par2Desc
	seen := map[[16]byte]bool{}
	for off := 0; off+par2Header <= len(data); {
		i := bytes.Index(data[off:], []byte(par2Magic))
		if i < 0 {
			break
		}
		off += i
		if off+par2Header > len(data) {
			break
		}
		n := binary.LittleEndian.Uint64(data[off+8 : off+16])
		if n < par2Header || n%4 != 0 || n > uint64(len(data)-off) {
			off++ // not a real packet header, or cut short
			continue
		}
		pkt := data[off : off+int(n)]
		if string(pkt[48:64]) == par2FileDesc && len(pkt) >= par2Header+56 {
			body := pkt[par2Header:]
			var d par2Desc
			copy(d.id[:], body[0:16])
			copy(d.hash16k[:], body[32:48])
			d.length = binary.LittleEndian.Uint64(body[48:56])
			name := body[56:]
			if z := bytes.IndexByte(name, 0); z >= 0 {
				name = name[:z]
			}
			if len(name) > 0 && !seen[d.id] {
				seen[d.id] = true
				d.name = string(name)
				out = append(out, d)
			}
		}
		off += int(n)
	}
	return out
}

// matchPAR2 names posted files by their first bytes and size: index -> name.
// A hash that several differently named descriptions share is skipped.
func matchPAR2(descs []par2Desc, heads [][]byte, sizes []int64) map[int]string {
	byHash := map[[16]byte][]par2Desc{}
	for _, d := range descs {
		byHash[d.hash16k] = append(byHash[d.hash16k], d)
	}
	out := map[int]string{}
	for i, head := range heads {
		if len(head) < hashLen && int64(len(head)) < sizes[i] {
			continue // not enough of the file to hash
		}
		if len(head) > hashLen {
			head = head[:hashLen]
		}
		var name string
		ambiguous := false
		for _, d := range byHash[md5.Sum(head)] {
			if sizes[i] > 0 && d.length != uint64(sizes[i]) {
				continue
			}
			if name != "" && d.name != name {
				ambiguous = true
			}
			name = d.name
		}
		if name != "" && !ambiguous {
			out[i] = name
		}
	}
	return out
}
