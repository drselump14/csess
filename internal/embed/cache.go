package embed

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io/fs"
	"math"
	"os"
	"unsafe"
)

// Binary tokenizer cache: header, normalizer JSON, then the vocab as one
// string blob + offsets, scores and the sorted order. Invalidated when
// tokenizer.json's size or mtime changes.
const cacheMagic = "MSTOK001"

func writeCache(path string, src fs.FileInfo, t *Tokenizer) error {
	var b bytes.Buffer
	w := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString(cacheMagic)
	w(src.Size())
	w(src.ModTime().UnixNano())
	w(int64(t.unkID))
	w(t.minScore)
	w(int64(len(t.metaRepl)))
	b.WriteString(t.metaRepl)
	w(t.prepend)
	w(int64(len(t.normRaw)))
	b.Write(t.normRaw)
	n := len(t.pieces)
	w(int64(n))
	off := uint32(0)
	for _, p := range t.pieces {
		off += uint32(len(p))
		w(off)
	}
	for _, p := range t.pieces {
		b.WriteString(p)
	}
	w(t.scores)
	w(t.sorted)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readCache(path string, src fs.FileInfo) (*Tokenizer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	bad := fmt.Errorf("%s: bad cache", path)
	r := bytes.NewReader(data)
	magic := make([]byte, len(cacheMagic))
	if _, err := r.Read(magic); err != nil || string(magic) != cacheMagic {
		return nil, bad
	}
	var size, mtime, unk, l int64
	rd := func(v any) error { return binary.Read(r, binary.LittleEndian, v) }
	if rd(&size) != nil || rd(&mtime) != nil || size != src.Size() || mtime != src.ModTime().UnixNano() {
		return nil, bad
	}
	t := &Tokenizer{}
	str := func() (string, error) {
		if err := rd(&l); err != nil || l < 0 || l > int64(r.Len()) {
			return "", bad
		}
		s := make([]byte, l)
		r.Read(s)
		return string(s), nil
	}
	if rd(&unk) != nil || rd(&t.minScore) != nil {
		return nil, bad
	}
	t.unkID = int(unk)
	if t.metaRepl, err = str(); err != nil {
		return nil, err
	}
	if rd(&t.prepend) != nil {
		return nil, bad
	}
	norm, err := str()
	if err != nil {
		return nil, err
	}
	if err := t.setNormalizer([]byte(norm)); err != nil {
		return nil, err
	}
	var n int64
	if rd(&n) != nil || n <= 0 || n*16 > int64(r.Len()) {
		return nil, bad
	}
	offs := make([]uint32, n)
	if rd(offs) != nil {
		return nil, bad
	}
	total := int64(offs[n-1])
	if total > int64(r.Len()) {
		return nil, bad
	}
	blobB := make([]byte, total)
	r.Read(blobB)
	blob := unsafe.String(unsafe.SliceData(blobB), len(blobB)) // never mutated
	t.pieces = make([]string, n)
	prev := uint32(0)
	for i, o := range offs {
		if o < prev || int64(o) > total {
			return nil, bad
		}
		t.pieces[i] = blob[prev:o]
		prev = o
	}
	t.scores = make([]float64, n)
	t.sorted = make([]int32, n)
	if rd(t.scores) != nil || rd(t.sorted) != nil || r.Len() != 0 {
		return nil, bad
	}
	for _, id := range t.sorted {
		if id < 0 || int64(id) >= n {
			return nil, bad
		}
	}
	if t.unkID < 0 || int64(t.unkID) >= n || math.IsNaN(t.minScore) {
		return nil, bad
	}
	return t, nil
}
