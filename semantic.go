package main

import (
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/drselump14/csess/internal/embed"
)

// Semantic search, fully local, like mailsync: a static Model2Vec model
// (potion-multilingual-128M) embeds each session's text into one 256-dim
// unit vector; a query is embedded the same way and compared by dot product.
// Nothing leaves the machine. Embeddings come from the embedd service (shared
// model plus your vocab file) when it runs, else from the model in-process.

// embedChars caps the text embedded per session (Model2Vec averages tokens,
// so more text only blurs the vector).
const embedChars = 2000

// maxCachedVecs bounds vecs.gob (~1 KB per vector).
const maxCachedVecs = 20000

// Semantic holds one vector per session.
type Semantic struct {
	embed   func(string) []float32 // query embedding (a fake in tests); nil result = skip
	close   func() error
	backend string // embedder version, e.g. "potion-…@ab12+cd34" (embedd) or "local:…"
	vecs    map[*Session][]float32
	fresh   int // sessions embedded by this load (not from the cache)
}

// defaultModelDir: $CSESS_MODEL, else mailsync's model if installed, else
// csess's own (filled by -fetch-model).
func defaultModelDir() string {
	if d := os.Getenv("CSESS_MODEL"); d != "" {
		return d
	}
	ms := filepath.Join(home, ".local", "state", "mailsync", "models", "potion-multilingual-128M")
	if embed.Installed(ms) {
		return ms
	}
	return ownModelDir()
}

func ownModelDir() string {
	return filepath.Join(home, ".local", "share", "csess", "models", "potion-multilingual-128M")
}

func defaultVecPath() string { return filepath.Join(filepath.Dir(defaultIndexPath()), "vecs.gob") }

// embedText is what a session means: title, claude-mem's summary and
// observation titles (dense, written after the fact), then the prompts.
func embedText(s *Session) string {
	var b strings.Builder
	b.WriteString(s.Title + "\n")
	if s.mem != nil {
		l := s.mem.Latest()
		for _, v := range []string{l.Request, l.Completed, l.Learned} {
			b.WriteString(v + "\n")
		}
		for _, o := range s.mem.Obs {
			b.WriteString(o.Title + "\n")
		}
	}
	for _, p := range s.Prompts {
		if b.Len() >= embedChars*4 { // bytes; clipped by runes below
			break
		}
		b.WriteString(p + "\n")
	}
	return clip(b.String(), embedChars)
}

func textKey(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:12])
}

// embedder turns texts into unit vectors. version changes whenever the same
// text would get a different vector (other model, edited vocab).
type embedder interface {
	version() string
	embedBatch(texts []string) ([][]float32, error)
	close() error
}

// localEmbedder runs the model in-process (no vocab): the fallback when the
// embedd service isn't running.
type localEmbedder struct {
	m   *embed.Model
	ver string
}

func (l *localEmbedder) version() string { return l.ver }
func (l *localEmbedder) close() error    { return l.m.Close() }
func (l *localEmbedder) embedBatch(ts []string) ([][]float32, error) {
	out := make([][]float32, len(ts))
	for i, t := range ts {
		out[i] = l.m.Embed(t)
	}
	return out, nil
}

// vecCache is vecs.gob: vectors by text hash, valid for one embedder version.
type vecCache struct {
	Version string
	Vecs    map[string][]float32
}

// pickEmbedder prefers the embedd service on sock ("" = never), else the
// model in modelDir. (nil, nil) when neither is available.
func pickEmbedder(sock, modelDir string) (embedder, error) {
	if sock != "" {
		if c, err := dialEmbedd(sock); err == nil {
			return c, nil
		}
	}
	if !embed.Installed(modelDir) {
		return nil, nil
	}
	m, err := embed.Load(modelDir)
	if err != nil {
		return nil, err
	}
	return &localEmbedder{m: m, ver: "local:" + filepath.Base(modelDir)}, nil
}

// LoadSemantic embeds ss with the embedd service on sock, or the in-process
// model in modelDir if the service isn't running, reusing vectors cached at
// cachePath ("" = no cache) for unchanged text and the same embedder version.
// With neither available it returns (nil, nil): semantic search is then off.
func LoadSemantic(sock, modelDir, cachePath string, ss []*Session) (*Semantic, error) {
	e, err := pickEmbedder(sock, modelDir)
	if e == nil || err != nil {
		return nil, err
	}
	cache := vecCache{}
	if cachePath != "" {
		if f, err := os.Open(cachePath); err == nil {
			gob.NewDecoder(f).Decode(&cache) // bad or old file: start over
			f.Close()
		}
	}
	changed := cache.Version != e.version()
	if changed {
		cache = vecCache{Version: e.version()}
	}
	if cache.Vecs == nil {
		cache.Vecs = map[string][]float32{}
	}

	sem := &Semantic{close: e.close, backend: e.version(), vecs: make(map[*Session][]float32, len(ss))}
	sem.embed = func(q string) []float32 {
		vs, err := e.embedBatch([]string{q})
		if err != nil || len(vs) != 1 {
			return nil
		}
		return vs[0]
	}
	used := make(map[string][]float32, len(ss))
	keys := make([]string, len(ss))
	var todo []int
	for i, s := range ss {
		keys[i] = textKey(embedText(s))
		if v, ok := cache.Vecs[keys[i]]; ok {
			used[keys[i]] = v
			sem.vecs[s] = v
		} else {
			todo = append(todo, i)
		}
	}
	sem.fresh = len(todo)
	for len(todo) > 0 {
		n := min(len(todo), 512)
		texts := make([]string, n)
		for j, i := range todo[:n] {
			texts[j] = embedText(ss[i])
		}
		vs, err := e.embedBatch(texts)
		if err != nil {
			e.close()
			return nil, err
		}
		for j, i := range todo[:n] {
			used[keys[i]] = vs[j]
			sem.vecs[ss[i]] = vs[j]
		}
		changed = true
		todo = todo[n:]
	}
	// keep vectors of sessions outside this run's -days/-profiles window
	for k, v := range cache.Vecs {
		if _, ok := used[k]; ok {
			continue
		}
		if len(used) < maxCachedVecs {
			used[k] = v
		} else {
			changed = true
		}
	}
	if cachePath != "" && changed {
		os.MkdirAll(filepath.Dir(cachePath), 0o755)
		tmp := cachePath + ".tmp"
		if f, err := os.Create(tmp); err == nil {
			err = gob.NewEncoder(f).Encode(vecCache{Version: e.version(), Vecs: used})
			if cerr := f.Close(); err == nil && cerr == nil {
				os.Rename(tmp, cachePath)
			} else {
				os.Remove(tmp)
			}
		}
	}
	return sem, nil
}

// Close unmaps the model.
func (sem *Semantic) Close() {
	if sem != nil && sem.close != nil {
		sem.close()
	}
}

// query embeds q; nil when no known token (nothing to compare).
func (sem *Semantic) query(q string) []float32 {
	v := sem.embed(q)
	if len(v) == 0 {
		return nil
	}
	for _, x := range v {
		if x != 0 {
			return v
		}
	}
	return nil
}

func dot(a, b []float32) float32 {
	var s float32
	for i := range min(len(a), len(b)) {
		s += a[i] * b[i]
	}
	return s
}

// fetchModelCmd downloads the default model into dir, with progress on stderr.
func fetchModelCmd(dir string) error {
	if embed.Installed(dir) {
		fmt.Fprintln(os.Stderr, "csess: model already installed in", shortPath(dir))
		return nil
	}
	last := ""
	err := embed.Fetch(context.Background(), dir, func(file string, done, total int64) {
		line := fmt.Sprintf("\rcsess: %s %d/%d MB", file, done>>20, total>>20)
		if line != last {
			fmt.Fprint(os.Stderr, line)
			last = line
		}
	})
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("fetch model: %w", err)
	}
	fmt.Fprintln(os.Stderr, "csess: model installed in", shortPath(dir))
	return nil
}

// label names the backend for the header: "embedd" or "local" (no vocab).
func (sem *Semantic) label() string {
	if strings.HasPrefix(sem.backend, "local:") {
		return "local"
	}
	return "embedd"
}
