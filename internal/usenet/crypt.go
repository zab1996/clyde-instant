package usenet

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"unicode/utf16"
)

// Password-protected archives (7z, RAR5: AES-256; RAR 2.9/4: AES-128) keep
// stored members as one AES-CBC stream. Any offset can be read: block b decrypts with ciphertext block b-1
// (or the IV for block 0) as its chaining value. Ported from Clyde's
// built-in engine (internal/stream/decrypt.go, internal/archive/crypto.go).

// decrypted is the plaintext of an encrypted range.
type decrypted struct {
	src   io.ReaderAt // the ciphertext, padded to whole blocks
	block cipher.Block
	iv    []byte
	size  int64 // plaintext size of the member
	skip  int64 // where the member starts in the decrypted stream (7z folders)
	enc   int64 // ciphertext bytes in src
}

func newDecrypted(src io.ReaderAt, key, iv []byte, skip, size, enc int64) (*decrypted, error) {
	if (len(key) != 16 && len(key) != 32) || len(iv) != aes.BlockSize {
		return nil, fmt.Errorf("%w: unusual encryption (key %d, IV %d bytes)", ErrUnsupported, len(key), len(iv))
	}
	if size < 0 || skip < 0 || skip+size > enc {
		return nil, fmt.Errorf("usenet: encrypted member of %d bytes at %d does not fit %d bytes", size, skip, enc)
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &decrypted{src: src, block: b, iv: append([]byte(nil), iv...), size: size, skip: skip, enc: enc}, nil
}

func (d *decrypted) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("usenet: negative offset")
	}
	if off >= d.size {
		return 0, io.EOF
	}
	end := min(off+int64(len(p)), d.size)
	n0 := end - off
	off, end = off+d.skip, end+d.skip
	const bs = aes.BlockSize
	aStart := off - off%bs
	aEnd := min((end+bs-1)/bs*bs, d.enc)
	from := aStart
	if aStart > 0 {
		from = aStart - bs // the previous ciphertext block chains this one
	}
	buf := make([]byte, aEnd-from)
	got, err := d.src.ReadAt(buf, from)
	if got < len(buf) {
		if err == nil || err == io.EOF {
			err = fmt.Errorf("usenet: encrypted data ends at %d, need %d", from+int64(got), aEnd)
		}
		return 0, err
	}
	iv, ct := d.iv, buf
	if aStart > 0 {
		iv, ct = buf[:bs], buf[bs:]
	}
	if len(ct)%bs != 0 {
		return 0, fmt.Errorf("usenet: encrypted data is not whole AES blocks (%d bytes)", len(ct))
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(d.block, iv).CryptBlocks(plain, ct)
	n := copy(p, plain[off-aStart:off-aStart+n0])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func roundBlock(n int64) int64 { return (n + aes.BlockSize - 1) / aes.BlockSize * aes.BlockSize }

// 7z derives its AES key with SHA-256 over salt + UTF-16LE password +
// counter, iterations times. That is slow on purpose, so keys are kept.
var keys = struct {
	mu sync.Mutex
	m  map[string][]byte
}{m: map[string][]byte{}}

func sevenZipKey(password string, salt []byte, iterations int) []byte {
	ck := fmt.Sprintf("%s\x00%x\x00%d", password, salt, iterations)
	keys.mu.Lock()
	if k, ok := keys.m[ck]; ok {
		keys.mu.Unlock()
		return k
	}
	keys.mu.Unlock()
	buf := append([]byte(nil), salt...)
	for _, r := range utf16.Encode([]rune(password)) {
		buf = binary.LittleEndian.AppendUint16(buf, r)
	}
	key := make([]byte, sha256.Size)
	if iterations <= 0 {
		copy(key, buf)
	} else {
		h := sha256.New()
		var ctr [8]byte
		for i := range iterations {
			binary.LittleEndian.PutUint64(ctr[:], uint64(i))
			h.Write(buf)
			h.Write(ctr[:])
		}
		key = h.Sum(nil)
	}
	keys.mu.Lock()
	if len(keys.m) >= 64 {
		clear(keys.m)
	}
	keys.m[ck] = key
	keys.mu.Unlock()
	return key
}
