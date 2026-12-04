// Package embed computes text embeddings locally with a Model2Vec static
// model (e.g. minishlab/potion-multilingual-128M): tokenize, average the
// token vectors, L2-normalize. Pure Go, no network, no external runtime —
// mail text never leaves the process.
package embed

// Copied from github.com/drselump14/mailsync/internal/embed; keep in sync.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

// Model is a loaded Model2Vec model. The embedding matrix is mmapped, so
// only rows actually used are read from disk.
type Model struct {
	Tok   *Tokenizer
	Dim   int
	rows  int
	data  []byte // float32 little-endian [rows][Dim]
	mmap  []byte
	unkID int
}

// MaxTokens caps the tokens averaged per text (Model2Vec default 512).
const MaxTokens = 512

// Load opens a model directory holding tokenizer.json and model.safetensors.
func Load(dir string) (*Model, error) {
	tok, err := LoadTokenizer(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		return nil, err
	}
	m := &Model{Tok: tok, unkID: tok.unkID}
	if err := m.mapTensors(filepath.Join(dir, "model.safetensors")); err != nil {
		return nil, err
	}
	if m.rows < len(tok.pieces) {
		m.Close()
		return nil, fmt.Errorf("model has %d rows, tokenizer %d pieces", m.rows, len(tok.pieces))
	}
	return m, nil
}

func (m *Model) mapTensors(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, int(fi.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("mmap %s: %w", path, err)
	}
	m.mmap = b
	fail := func(format string, a ...any) error {
		m.Close()
		return fmt.Errorf("%s: "+format, append([]any{path}, a...)...)
	}
	if len(b) < 8 {
		return fail("too short")
	}
	hl := binary.LittleEndian.Uint64(b)
	if hl > uint64(len(b)-8) || hl > 1<<24 {
		return fail("bad header length")
	}
	var hdr map[string]json.RawMessage
	if err := json.Unmarshal(b[8:8+hl], &hdr); err != nil {
		return fail("header: %v", err)
	}
	var t struct {
		Dtype   string  `json:"dtype"`
		Shape   []int   `json:"shape"`
		Offsets []int64 `json:"data_offsets"`
	}
	raw, ok := hdr["embeddings"]
	if !ok {
		return fail("no \"embeddings\" tensor")
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return fail("tensor info: %v", err)
	}
	if t.Dtype != "F32" || len(t.Shape) != 2 || len(t.Offsets) != 2 {
		return fail("want F32 2-D embeddings, got %s %v", t.Dtype, t.Shape)
	}
	start, end := int64(8+hl)+t.Offsets[0], int64(8+hl)+t.Offsets[1]
	if end > int64(len(b)) || end-start != int64(t.Shape[0])*int64(t.Shape[1])*4 {
		return fail("tensor data out of range")
	}
	m.rows, m.Dim, m.data = t.Shape[0], t.Shape[1], b[start:end]
	return nil
}

// Close unmaps the model.
func (m *Model) Close() error {
	if m.mmap == nil {
		return nil
	}
	err := syscall.Munmap(m.mmap)
	m.mmap, m.data = nil, nil
	return err
}

// Embed returns the unit-length embedding of text (all zeros when no
// known token is found).
func (m *Model) Embed(text string) []float32 {
	ids := m.Tok.Encode(text)
	sum := make([]float64, m.Dim)
	n := 0
	for _, id := range ids {
		if id == m.unkID || id < 0 || id >= m.rows {
			continue
		}
		if n == MaxTokens {
			break
		}
		row := m.data[id*m.Dim*4:]
		for j := range sum {
			sum[j] += float64(math.Float32frombits(binary.LittleEndian.Uint32(row[4*j:])))
		}
		n++
	}
	out := make([]float32, m.Dim)
	if n == 0 {
		return out
	}
	var norm float64
	for j := range sum {
		sum[j] /= float64(n)
		norm += sum[j] * sum[j]
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return out
	}
	for j := range sum {
		out[j] = float32(sum[j] / norm)
	}
	return out
}
