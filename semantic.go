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
const maxCachedVecs = 60000

// Semantic holds a session's vectors: [0] its summary (embedText), then one
// per exchange (turnText), so a topic a long session got to late is found.
type Semantic struct {
	embed      func(string) []float32 // query embedding (a fake in tests); nil result = skip
	embedAsync func(string) []float32 // non-nil for network embedders: called off the UI goroutine
	asyncQuery bool                   // true: query() is cache-only; UI triggers embedAsync via debounce
	close      func() error
	backend    string // embedder version, e.g. "potion-…@ab12+cd34" (embedd) or "local:…"
	vecs       map[*Session][][]float32
	fresh      int // texts embedded by this load (not from the cache)

	lastQ  string // query() cache: the UI asks for one query many times
	lastV  []float32
	qcache map[string][]float32
}

// best is s's closest vector to qv: its cosine and which (0 = the summary,
// i = exchange i). ok is false when s has no vectors.
func (sem *Semantic) best(s *Session, qv []float32) (cos float32, chunk int, ok bool) {
	for i, v := range sem.vecs[s] {
		if c := dot(qv, v); !ok || c > cos {
			cos, chunk, ok = c, i, true
		}
	}
	return cos, chunk, ok
}

type rowSim struct {
	topic int // -1: the whole session
	cos   float32
	turn  int // 0 = the summary vector
}

// rowsBest is, for each row of s (each topic, or the whole session when it
// has none), its closest vector to qv. The summary vector counts for the
// whole session only.
func (sem *Semantic) rowsBest(s *Session, qv []float32) []rowSim {
	vs := sem.vecs[s]
	if len(vs) == 0 {
		return nil
	}
	if len(s.topics) == 0 {
		cos, c, _ := sem.best(s, qv)
		return []rowSim{{-1, cos, c}}
	}
	out := make([]rowSim, 0, len(s.topics))
	for ti, t := range s.topics {
		x := rowSim{ti, -2, 0}
		for i := t.Start; i < t.End && i+1 < len(vs); i++ {
			if c := dot(qv, vs[i+1]); c > x.cos {
				x.cos, x.turn = c, i+1
			}
		}
		if x.turn > 0 {
			out = append(out, x)
		}
	}
	return out
}

// turnText is what exchange i means: the prompt, then Claude's reply.
func turnText(s *Session, i int) string {
	t := s.Prompts[i]
	if i < len(s.Replies) && s.Replies[i] != "" {
		t += "\n" + s.Replies[i]
	}
	return clip(t, embedChars)
}

// chunkTexts is every text embedded for s, in vecs order.
func chunkTexts(s *Session) []string {
	out := []string{embedText(s)}
	for i := range s.Prompts {
		out = append(out, turnText(s, i))
	}
	return out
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
	return LoadSemanticGemini("", sock, modelDir, cachePath, ss)
}

// LoadSemanticGemini is LoadSemantic, preferring Gemini API embeddings when
// geminiKey is non-empty and falling back to embedd/local otherwise.
func LoadSemanticGemini(geminiKey, sock, modelDir, cachePath string, ss []*Session) (*Semantic, error) {
	var e embedder
	var err error
	if geminiKey != "" {
		e = newGeminiEmbedder(geminiKey)
	} else {
		e, err = pickEmbedder(sock, modelDir)
	}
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

	sem := &Semantic{close: e.close, backend: e.version(), vecs: make(map[*Session][][]float32, len(ss)), qcache: map[string][]float32{}}
	fetchOne := func(q string) []float32 {
		vs, err := e.embedBatch([]string{q})
		if err != nil || len(vs) != 1 {
			return nil
		}
		return vs[0]
	}
	if strings.HasPrefix(e.version(), "gemini:") {
		sem.asyncQuery = true
		sem.embedAsync = fetchOne
		sem.embed = func(q string) []float32 {
			return sem.qcache[strings.TrimSpace(q)]
		}
	} else {
		sem.embed = fetchOne
	}
	used := map[string][]float32{}
	type ref struct {
		s, c int // session, chunk
		k    string
	}
	var todo []ref
	var todoText []string
	queued := map[string]bool{}
	for i, s := range ss {
		texts := chunkTexts(s)
		vs := make([][]float32, len(texts))
		for c, t := range texts {
			k := textKey(t)
			if v, ok := cache.Vecs[k]; ok {
				used[k] = v
				vs[c] = v
				continue
			}
			todo = append(todo, ref{i, c, k})
			if !queued[k] {
				queued[k] = true
				todoText = append(todoText, t)
			}
		}
		sem.vecs[s] = vs
	}
	sem.fresh = len(todoText)
	for start := 0; start < len(todoText); start += 512 {
		batch := todoText[start:min(len(todoText), start+512)]
		vs, err := e.embedBatch(batch)
		if err != nil {
			e.close()
			return nil, err
		}
		for j, t := range batch {
			used[textKey(t)] = vs[j]
		}
		changed = true
	}
	for _, r := range todo {
		sem.vecs[ss[r.s]][r.c] = used[r.k]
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

func (sem *Semantic) hasQuery(q string) bool {
	if sem == nil || sem.qcache == nil {
		return false
	}
	_, ok := sem.qcache[strings.TrimSpace(q)]
	return ok
}

func (sem *Semantic) setQuery(q string, v []float32) {
	if sem == nil {
		return
	}
	if sem.qcache == nil {
		sem.qcache = map[string][]float32{}
	}
	q = strings.TrimSpace(q)
	sem.qcache[q] = v
	if len(v) > 0 {
		sem.lastQ, sem.lastV = q, v
	}
}

// query embeds q; nil when no known token (nothing to compare). The last
// query is cached; call it from one goroutine (the UI's).
func (sem *Semantic) query(q string) []float32 {
	if q == sem.lastQ && sem.lastV != nil {
		return sem.lastV
	}
	v := sem.embed(q)
	if len(v) == 0 {
		return nil
	}
	for _, x := range v {
		if x != 0 {
			sem.lastQ, sem.lastV = q, v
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

// label names the backend for the header: "gemini", "embedd", or "local" (no vocab).
func (sem *Semantic) label() string {
	if strings.HasPrefix(sem.backend, "gemini:") {
		return "gemini"
	}
	if strings.HasPrefix(sem.backend, "local:") {
		return "local"
	}
	return "embedd"
}
